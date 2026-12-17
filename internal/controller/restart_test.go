package controller

import (
	"context"
	"testing"

	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func TestRestartWithSnapshotAndCredentialRollback(t *testing.T) {
	for _, nas := range []bool{false, true} {
		name := "disk"
		if nas {
			name = "disk-nas"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			scheme := newScheme(t)
			cr := defaultCR()
			cr.Spec.NAS.Enabled = nas
			cr.Spec.Disk.Snapshot.Enabled = true
			cr.Spec.ImageTag = "" // older object with no explicit plugin override
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithStatusSubresource(cr).Build()
			key := client.ObjectKeyFromObject(cr)
			restart := func(blocked bool) {
				t.Helper()
				r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: scheme}
				_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
				if (err != nil) != blocked {
					t.Fatalf("blocked=%t, err=%v", blocked, err)
				}
				cr = &api.AlibabaCloudCSIDriver{}
				checkLifecycle(t, c.Get(ctx, key, cr))
				if !controllerutil.ContainsFinalizer(cr, protection) {
					t.Fatal("lost protection")
				}
			}
			restart(false)
			snap := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "snapshot.storage.k8s.io/v1", "kind": "VolumeSnapshot", "metadata": map[string]interface{}{"name": "pending", "namespace": "test"},
				"spec": map[string]interface{}{"volumeSnapshotClassName": defaultDiskSnapClassName}}}
			checkLifecycle(t, c.Create(ctx, snap))
			version := snap.GetResourceVersion()
			cr.Spec.Disk.Enabled = false
			checkLifecycle(t, c.Update(ctx, cr))
			restart(true)
			restart(true)
			found := false
			for _, cond := range cr.Status.Conditions {
				if cond.Type == "Available" && cond.Reason == "Blocked" {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected snapshot block: %+v", cr.Status)
			}
			cr.Spec.Disk.Enabled = true
			for _, revision := range []string{"old", "new", "old"} {
				cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "ACCESS_KEY_ID", SecretKeyRef: &api.SecretKeySelector{Name: "credentials-" + revision, Key: "id"}}}
				checkLifecycle(t, c.Update(ctx, cr))
				restart(false)
				for _, backend := range []string{"disk", "nas"} {
					if !nas && backend == "nas" {
						continue
					}
					d := &apps.Deployment{}
					ds := &apps.DaemonSet{}
					checkLifecycle(t, c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "csi-" + backend + "-controller"}, d))
					checkLifecycle(t, c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "csi-" + backend + "-node"}, ds))
					for _, pod := range []pluginSnapshot{pluginRefs(d.Spec.Template.Spec), pluginRefs(ds.Spec.Template.Spec)} {
						if pod.image != csiImage+":v1.35.3" || len(pod.refs) != 1 || pod.refs[0] != "credentials-"+revision {
							t.Fatalf("%s: %+v", backend, pod)
						}
					}
				}
			}
			checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(snap), snap))
			if snap.GetResourceVersion() != version || snap.GetDeletionTimestamp() != nil {
				t.Fatal("user snapshot changed during recovery")
			}
		})
	}
}

type pluginSnapshot struct {
	image string
	refs  []string
}

func pluginRefs(pod core.PodSpec) (out pluginSnapshot) {
	for _, c := range pod.Containers {
		if c.Name != "csi-plugin" {
			continue
		}
		out.image = c.Image
		for _, e := range c.Env {
			if e.Name == "ACCESS_KEY_ID" && e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
				out.refs = append(out.refs, e.ValueFrom.SecretKeyRef.Name)
			}
		}
	}
	return
}
