package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	csiv1alpha1 "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReconcileHealthAndDriftRecovery(t *testing.T) {
	ctx := context.Background()
	scheme := newScheme(t)
	cr := defaultCR()
	cr.UID = types.UID("csi-uid")
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithRESTMapper(openshiftRESTMapper()).WithStatusSubresource(cr, &appsv1.Deployment{}, &appsv1.DaemonSet{}).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: scheme}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cr)}
	reconcile := func() {
		t.Helper()
		if result, err := r.Reconcile(ctx, req); err != nil || result.RequeueAfter == 0 {
			t.Fatalf("result=%v err=%v", result, err)
		}
	}
	read := func() *csiv1alpha1.AlibabaCloudCSIDriver {
		t.Helper()
		out := &csiv1alpha1.AlibabaCloudCSIDriver{}
		if err := c.Get(ctx, req.NamespacedName, out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	reconcile()
	if read().Status.DiskDriverReady {
		t.Fatal("newly created workloads falsely ready")
	}
	d := &appsv1.Deployment{}
	ds := &appsv1.DaemonSet{}
	dk := client.ObjectKey{Namespace: operatorNamespace, Name: "csi-disk-controller"}
	dsk := client.ObjectKey{Namespace: operatorNamespace, Name: "csi-disk-node"}
	if err := c.Get(ctx, dk, d); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, dsk, ds); err != nil {
		t.Fatal(err)
	}
	count := *d.Spec.Replicas
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: count, UpdatedReplicas: count, AvailableReplicas: count}
	ds.Status = appsv1.DaemonSetStatus{ObservedGeneration: ds.Generation, DesiredNumberScheduled: 2, UpdatedNumberScheduled: 2, NumberReady: 2, NumberAvailable: 2}
	if err := c.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := c.Status().Update(ctx, ds); err != nil {
		t.Fatal(err)
	}
	reconcile()
	ready := read()
	if !ready.Status.DiskDriverReady {
		t.Fatal("healthy rollout not ready")
	}
	// Seed a historical transition and prove repeated observations preserve it.
	ready.Status.Conditions[0].LastTransitionTime = metav1.NewTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if err := c.Status().Update(ctx, ready); err != nil {
		t.Fatal(err)
	}
	before := ready.ResourceVersion
	if err := c.Get(ctx, dk, d); err != nil {
		t.Fatal(err)
	}
	depVersion := d.ResourceVersion
	reconcile()
	if read().ResourceVersion != before {
		t.Fatal("steady reconcile rewrites CR status")
	}
	if err := c.Get(ctx, dk, d); err != nil {
		t.Fatal(err)
	}
	if d.ResourceVersion != depVersion {
		t.Fatal("steady reconcile rewrites deployment")
	}
	wantImage := d.Spec.Template.Spec.Containers[0].Image
	d.Spec.Template.Spec.Containers[0].Image = "broken:image"
	d.Spec.Template.Spec.DNSPolicy = corev1.DNSClusterFirst // server/admission default not present in manifest
	d.Annotations["external.example/annotation"] = "preserve"
	if err := c.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	role := &rbacv1.ClusterRole{}
	if err := c.Get(ctx, client.ObjectKey{Name: "alibaba-cloud-csi-role"}, role); err != nil {
		t.Fatal(err)
	}
	role.Rules = nil
	if err := c.Update(ctx, role); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := c.Get(ctx, dk, d); err != nil {
		t.Fatal(err)
	}
	if d.Spec.Template.Spec.Containers[0].Image != wantImage || d.Annotations["external.example/annotation"] != "preserve" || d.Spec.Template.Spec.DNSPolicy != corev1.DNSClusterFirst {
		t.Fatalf("drift/default preservation failed: %+v", d)
	}
	depVersion = d.ResourceVersion
	reconcile()
	if err := c.Get(ctx, dk, d); err != nil {
		t.Fatal(err)
	}
	if depVersion != d.ResourceVersion {
		t.Fatal("defaulted workload causes reconcile loop")
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(role), role); err != nil {
		t.Fatal(err)
	}
	if len(role.Rules) == 0 {
		t.Fatal("RBAC drift not repaired")
	}
	if err := c.Delete(ctx, ds); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := c.Get(ctx, dsk, ds); err != nil {
		t.Fatal("deleted DaemonSet not recreated:", err)
	}
	if read().Status.DiskDriverReady {
		t.Fatal("recreated unready DaemonSet falsely ready")
	}

}

type failingStatusClient struct{ client.Client }
type failingStatusWriter struct{ client.SubResourceWriter }

func (f failingStatusClient) Status() client.SubResourceWriter {
	return failingStatusWriter{f.Client.Status()}
}
func (f failingStatusWriter) Patch(context.Context, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
	return errors.New("status unavailable")
}
func TestStatusFailureIsRetried(t *testing.T) {
	s := newScheme(t)
	cr := defaultCR()
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(cr).WithStatusSubresource(cr).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: failingStatusClient{c}, Scheme: s}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cr)}); err == nil || err.Error() != "status unavailable" {
		t.Fatalf("status error swallowed: %v", err)
	}
}

func TestManagedResourcesRejectOtherController(t *testing.T) {
	s := newScheme(t)
	cr := defaultCR()
	cr.UID = "ours"
	isController := true
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "csi-disk-controller", Namespace: operatorNamespace, OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Other", Name: "other", UID: "theirs", Controller: &isController}}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(d).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
	if err := r.ensureDiskControllerDeployment(context.Background(), cr, "plugin:v1"); err == nil {
		t.Fatal("stole another controller's deployment")
	}
}

type missingSnapshotClient struct{ client.Client }

func (c missingSnapshotClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if obj.GetObjectKind().GroupVersionKind().Group == "snapshot.storage.k8s.io" {
		return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "snapshot.storage.k8s.io", Kind: "VolumeSnapshotClass"}}
	}
	return c.Client.Create(ctx, obj, opts...)
}
func TestRequestedSnapshotMissingAPIIsDegraded(t *testing.T) {
	s := newScheme(t)
	cr := defaultCR()
	cr.Spec.Disk.Snapshot.Enabled = true
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(cr).WithStatusSubresource(cr).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: missingSnapshotClient{c}, Scheme: s}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cr)}); err == nil {
		t.Fatal("missing snapshot API silently accepted")
	}
	got := &csiv1alpha1.AlibabaCloudCSIDriver{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(cr), got); err != nil {
		t.Fatal(err)
	}
	for _, condition := range got.Status.Conditions {
		if condition.Type == csiv1alpha1.ConditionDegraded && condition.Status == "True" {
			return
		}
	}
	t.Fatal("missing snapshot API was not surfaced in status")
}

func TestAdoptingExistingWorkloadRecordsManagedFields(t *testing.T) {
	ctx := context.Background()
	s := newScheme(t)
	cr := defaultCR()
	cr.UID = "ours"
	c := fake.NewClientBuilder().WithScheme(s).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
	if err := r.ensureDiskControllerDeployment(ctx, cr, "plugin:v1"); err != nil {
		t.Fatal(err)
	}
	d := &appsv1.Deployment{}
	key := client.ObjectKey{Namespace: operatorNamespace, Name: "csi-disk-controller"}
	if err := c.Get(ctx, key, d); err != nil {
		t.Fatal(err)
	}
	// Simulate upgrading an older deployment which has unrelated annotations but
	// no managed-manifest record. Its unchanged spec must still acquire a record.
	d.Annotations = map[string]string{"external.example/keep": "yes"}
	if err := c.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureDiskControllerDeployment(ctx, cr, "plugin:v1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, d); err != nil {
		t.Fatal(err)
	}
	if d.Annotations[managedManifestAnnotation] == "" || d.Annotations["external.example/keep"] != "yes" {
		t.Fatalf("existing workload adoption lost field ownership: %v", d.Annotations)
	}
}
