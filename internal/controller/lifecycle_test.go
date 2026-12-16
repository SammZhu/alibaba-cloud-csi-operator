package controller

import (
	"context"
	"strings"
	"testing"

	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	storage "k8s.io/api/storage/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func checkLifecycle(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestClassChanges(t *testing.T) {
	ctx := context.Background()
	s := newScheme(t)
	cr := defaultCR()
	cr.UID = "one"
	c := fake.NewClientBuilder().WithScheme(s).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
	spec := cr.Spec.Disk.StorageClasses[0]
	spec.VirtDefault = true
	checkLifecycle(t, r.ensureDiskStorageClass(ctx, cr, spec, true))
	read := func() *storage.StorageClass {
		sc := &storage.StorageClass{}
		checkLifecycle(t, c.Get(ctx, client.ObjectKey{Name: spec.Name}, sc))
		return sc
	}
	sc := read()
	sc.Annotations["keep"] = "yes"
	checkLifecycle(t, c.Update(ctx, sc))
	spec.AllowVolumeExpansion = false
	spec.VirtDefault = false
	checkLifecycle(t, r.ensureDiskStorageClass(ctx, cr, spec, false))
	sc = read()
	if *sc.AllowVolumeExpansion || len(sc.Annotations) != 1 || sc.Annotations["keep"] != "yes" {
		t.Fatal(sc)
	}
	checkLifecycle(t, r.ensureDiskStorageClass(ctx, cr, spec, false))
	if read().ResourceVersion != sc.ResourceVersion {
		t.Fatal("no-op write")
	}
	spec.Encrypted = true
	if err := r.ensureDiskStorageClass(ctx, cr, spec, false); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatal(err)
	}
	if read().ResourceVersion != sc.ResourceVersion {
		t.Fatal("mutated immutable class")
	}
	spec.Encrypted = false
	cr.UID = "two"
	if err := r.ensureDiskStorageClass(ctx, cr, spec, true); err == nil {
		t.Fatal("adopted foreign class")
	}
	cr.UID = "one"
	checkLifecycle(t, r.ensureDiskStorageClass(ctx, cr, spec, true))
	cr.Spec.Disk.StorageClasses = cr.Spec.Disk.StorageClasses[1:]
	checkLifecycle(t, r.lifecycle(ctx, cr))
	if read().Annotations[defaultClass] != "" {
		t.Fatal("retired default")
	}
	nas := api.NASStorageClassSpec{Name: "nas", VolumeAs: "subpath", Server: "old"}
	checkLifecycle(t, r.ensureNASStorageClass(ctx, cr, nas, false))
	nas.Server = "new"
	if err := r.ensureNASStorageClass(ctx, cr, nas, false); err == nil {
		t.Fatal("ignored NAS server drift")
	}
}

func TestProtection(t *testing.T) {
	ctx := context.Background()
	name := "alicloud-disk-efficiency"
	for _, blocker := range []client.Object{
		&core.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv"}, Spec: core.PersistentVolumeSpec{PersistentVolumeSource: core.PersistentVolumeSource{CSI: &core.CSIPersistentVolumeSource{Driver: diskDriverName}}}},
		&core.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pending", Namespace: "other"}, Spec: core.PersistentVolumeClaimSpec{StorageClassName: &name}},
		&core.Pod{ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "other"}, Spec: core.PodSpec{Volumes: []core.Volume{{Name: "inline", VolumeSource: core.VolumeSource{CSI: &core.CSIVolumeSource{Driver: diskDriverName}}}}}},
		&storage.VolumeAttachment{ObjectMeta: metav1.ObjectMeta{Name: "va"}, Spec: storage.VolumeAttachmentSpec{Attacher: diskDriverName}},
		&unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "snapshot.storage.k8s.io/v1", "kind": "VolumeSnapshotContent", "metadata": map[string]interface{}{"name": "snap"}, "spec": map[string]interface{}{"driver": diskDriverName}}},
		&unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "snapshot.storage.k8s.io/v1", "kind": "VolumeSnapshot", "metadata": map[string]interface{}{"name": "pending-snap", "namespace": "other"}, "spec": map[string]interface{}{"volumeSnapshotClassName": defaultDiskSnapClassName}}},
	} {
		t.Run(blocker.GetName(), func(t *testing.T) {
			s := newScheme(t)
			cr := defaultCR()
			cr.UID = "one"
			cr.Spec.Disk.Snapshot.Enabled = true
			cr.Spec.NAS.Enabled = true
			c := fake.NewClientBuilder().WithScheme(s).WithObjects(cr, blocker).WithStatusSubresource(cr).Build()
			r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
			key := client.ObjectKeyFromObject(cr)
			run := func() error { _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); return err }
			checkLifecycle(t, run())
			checkLifecycle(t, c.Get(ctx, key, cr))
			if !controllerutil.ContainsFinalizer(cr, protection) {
				t.Fatal("unprotected")
			}
			cr.Spec.Disk.Enabled = false
			checkLifecycle(t, c.Update(ctx, cr))
			if run() == nil {
				t.Fatal("unsafe disable")
			}
			checkLifecycle(t, c.Get(ctx, key, cr))
			if cr.Status.Conditions[1].Status != "True" {
				t.Fatal("no degraded status")
			}
			checkLifecycle(t, c.Delete(ctx, cr))
			if run() == nil {
				t.Fatal("unsafe uninstall")
			}
			checkLifecycle(t, c.Get(ctx, key, cr))
			for _, b := range []string{"disk", "nas"} {
				checkLifecycle(t, c.Get(ctx, client.ObjectKey{Name: "csi-" + b + "-controller", Namespace: operatorNamespace}, &apps.Deployment{}))
			}
			checkLifecycle(t, c.Delete(ctx, blocker))
			for range 4 {
				checkLifecycle(t, run())
			}
			if err := c.Get(ctx, key, cr); !errors.IsNotFound(err) {
				t.Fatalf("finalizer stuck %v", err)
			}
			if err := c.Get(ctx, client.ObjectKey{Name: name}, &storage.StorageClass{}); !errors.IsNotFound(err) {
				t.Fatalf("class retained %v", err)
			}
		})
	}
}

// A held child must never be mistaken for a completed DELETE. Reconstruct
// the reconciler on each pass to exercise recovery across manager restarts.
func TestDelayedRetirement(t *testing.T) {
	for _, uninstall := range []bool{false, true} {
		phase := "Draining"
		if uninstall {
			phase = "Uninstalling"
		}
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			s := newScheme(t)
			cr := defaultCR()
			cr.UID = "original"
			c := fake.NewClientBuilder().WithScheme(s).WithObjects(cr).WithStatusSubresource(cr).Build()
			key := client.ObjectKeyFromObject(cr)
			run := func() (ctrl.Result, error) {
				r := &AlibabaCloudCSIDriverReconciler{Client: c, APIReader: c, Scheme: s}
				return r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			}
			mustRun := func() ctrl.Result { t.Helper(); res, err := run(); checkLifecycle(t, err); return res }
			read := func() { t.Helper(); checkLifecycle(t, c.Get(ctx, key, cr)) }
			mustRun()
			hold := func(obj client.Object) {
				checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(obj), obj))
				obj.SetFinalizers([]string{"example.org/hold"})
				checkLifecycle(t, c.Update(ctx, obj))
			}
			release := func(obj client.Object) {
				checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(obj), obj))
				if obj.GetDeletionTimestamp().IsZero() {
					t.Fatal("delete never requested")
				}
				obj.SetFinalizers(nil)
				checkLifecycle(t, c.Update(ctx, obj))
			}
			deploy := &apps.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: "csi-disk-controller"}}
			driver := &storage.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: diskDriverName}}
			sa := &core.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: serviceAccountName}}
			hold(deploy)
			hold(driver)
			if uninstall {
				hold(sa)
			}
			read()
			if uninstall {
				checkLifecycle(t, c.Delete(ctx, cr))
			} else {
				cr.Spec.Disk.Enabled = false
				cr.Generation++
				checkLifecycle(t, c.Update(ctx, cr))
			}
			pending := func() {
				t.Helper()
				if mustRun().RequeueAfter <= 0 {
					t.Fatal("missing retry")
				}
				read()
				cond := cr.Status.Conditions
				if !controllerutil.ContainsFinalizer(cr, protection) || cr.Status.ObservedGeneration != cr.Generation ||
					cond[0].Status != "False" || cond[1].Status != "False" || cond[2].Status != "True" || cond[2].Reason != phase {
					t.Fatalf("premature success: %+v", cr.Status)
				}
			}
			pending()
			pending()
			// A PVC may arrive while the Deployment is stuck. The class must
			// still be resolvable and the next stage must not start.
			name := cr.Spec.Disk.StorageClasses[0].Name
			late := &core.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "late", Namespace: "default"}, Spec: core.PersistentVolumeClaimSpec{StorageClassName: &name}}
			checkLifecycle(t, c.Create(ctx, late))
			release(deploy)
			if _, err := run(); err == nil {
				t.Fatal("missed late claim")
			}
			read()
			if cr.Status.Conditions[0].Reason != "Blocked" || cr.Status.Conditions[1].Status != "True" {
				t.Fatal(cr.Status)
			}
			checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(driver), driver))
			if !driver.DeletionTimestamp.IsZero() {
				t.Fatal("driver removed despite late claim")
			}
			checkLifecycle(t, c.Delete(ctx, late))
			pending()
			pending()
			release(driver)
			if uninstall {
				pending()
				pending()
				release(sa)
				mustRun()
				if err := c.Get(ctx, key, cr); !errors.IsNotFound(err) {
					t.Fatalf("protected CR remains: %v", err)
				}
			} else {
				mustRun()
				read()
				if cr.Status.Conditions[0].Reason != "Disabled" || cr.Status.Conditions[2].Status != "False" {
					t.Fatal(cr.Status)
				}
				checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(sa), sa))
			}
		})
	}
}

// Phase 08 passes a non-secret Secret UID:resourceVersion alongside secretKeyRef.
// Verify all managed pod templates change on rotation and drop both on rollback.
func TestCredentialRevisionRollout(t *testing.T) {
	ctx := context.Background()
	scheme := newScheme(t)
	cr := defaultCR()
	cr.UID = "driver"
	cr.Spec.NAS.Enabled = true
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithStatusSubresource(cr).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, APIReader: c, Scheme: scheme}
	key := client.ObjectKeyFromObject(cr)
	previous := map[string]string{}
	for _, revision := range []string{"secret:1", "secret:2", "secret:2", ""} {
		checkLifecycle(t, c.Get(ctx, key, cr))
		cr.Spec.ExtraEnv = nil
		if revision != "" {
			cr.Spec.ExtraEnv = []api.EnvVarSpec{
				{Name: "CSI_CREDENTIALS_REVISION", Value: revision},
				{Name: "ALIBABA_CLOUD_ACCESS_KEY_ID", SecretKeyRef: &api.SecretKeySelector{Name: "custom-csi", Key: "access_key_id"}},
				{Name: "ALIBABA_CLOUD_ACCESS_KEY_SECRET", SecretKeyRef: &api.SecretKeySelector{Name: "custom-csi", Key: "access_key_secret"}},
			}
		}
		checkLifecycle(t, c.Update(ctx, cr))
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		checkLifecycle(t, err)
		for _, backend := range []string{"disk", "nas"} {
			d := &apps.Deployment{}
			ds := &apps.DaemonSet{}
			checkLifecycle(t, c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "csi-" + backend + "-controller"}, d))
			checkLifecycle(t, c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "csi-" + backend + "-node"}, ds))
			for obj, pod := range map[client.Object]core.PodSpec{d: d.Spec.Template.Spec, ds: ds.Spec.Template.Spec} {
				name := obj.GetName()
				if previous[name+"-revision"] == revision && previous[name] != obj.GetResourceVersion() {
					t.Fatalf("%s rewritten on unchanged revision", name)
				}
				previous[name+"-revision"] = revision
				previous[name] = obj.GetResourceVersion()
				found := false
				for _, container := range pod.Containers {
					if container.Name != "csi-plugin" {
						continue
					}
					found = true
					marker := ""
					refs := map[string]string{}
					for _, env := range container.Env {
						switch env.Name {
						case "CSI_CREDENTIALS_REVISION":
							marker = env.Value
						case "ALIBABA_CLOUD_ACCESS_KEY_ID", "ALIBABA_CLOUD_ACCESS_KEY_SECRET":
							if env.Value != "" || env.ValueFrom == nil || env.ValueFrom.SecretKeyRef == nil || env.ValueFrom.SecretKeyRef.Name != "custom-csi" {
								t.Fatalf("%s missing secret reference", name)
							}
							refs[env.Name] = env.ValueFrom.SecretKeyRef.Key
						}
					}
					if marker != revision || (revision == "" && len(refs) > 0) || (revision != "" && (refs["ALIBABA_CLOUD_ACCESS_KEY_ID"] != "access_key_id" || refs["ALIBABA_CLOUD_ACCESS_KEY_SECRET"] != "access_key_secret")) {
						t.Fatalf("%s revision %q, refs %v", name, marker, refs)
					}
				}
				if !found {
					t.Fatalf("%s lacks plugin", name)
				}
			}
		}
	}
}
