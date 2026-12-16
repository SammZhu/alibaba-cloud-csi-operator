package controller

import (
	"context"
	"fmt"
	"reflect"

	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	storage "k8s.io/api/storage/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	protection      = "csi.alibabacloud.com/storage-protection"
	defaultClass    = "storageclass.kubernetes.io/is-default-class"
	virtClass       = "storageclass.kubevirt.io/is-default-virt-class"
	snapshotDefault = "snapshot.storage.kubernetes.io/is-default-class"
)

func (r *AlibabaCloudCSIDriverReconciler) live() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *AlibabaCloudCSIDriverReconciler) ensureClass(ctx context.Context, cr *api.AlibabaCloudCSIDriver, want *storage.StorageClass) error {
	sc := &storage.StorageClass{}
	err := r.live().Get(ctx, client.ObjectKeyFromObject(want), sc)
	if errors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(cr, want, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, want)
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(sc, cr) {
		return fmt.Errorf("class %s is not owned by this CR; choose a new name", sc.Name)
	}
	if sc.Provisioner != want.Provisioner || !reflect.DeepEqual(sc.Parameters, want.Parameters) || !reflect.DeepEqual(sc.ReclaimPolicy, want.ReclaimPolicy) || !reflect.DeepEqual(sc.VolumeBindingMode, want.VolumeBindingMode) {
		return fmt.Errorf("immutable StorageClass fields differ for %s; use a new name and migrate consumers", sc.Name)
	}
	old := sc.DeepCopy()
	sc.AllowVolumeExpansion = want.AllowVolumeExpansion
	setDefaults(sc, want.Annotations, defaultClass, virtClass, "storageclass.beta.kubernetes.io/is-default-class")
	return r.patchChanged(ctx, old, sc)
}

func setDefaults(o client.Object, want map[string]string, keys ...string) {
	a := o.GetAnnotations()
	for _, k := range keys {
		if v, ok := want[k]; ok {
			if a == nil {
				a = map[string]string{}
			}
			a[k] = v
		} else {
			delete(a, k)
		}
	}
	if len(a) > 0 || o.GetAnnotations() != nil {
		o.SetAnnotations(a)
	}
}

func (r *AlibabaCloudCSIDriverReconciler) patchChanged(ctx context.Context, old, obj client.Object) error {
	if reflect.DeepEqual(old, obj) {
		return nil
	}
	return r.Patch(ctx, obj, client.MergeFromWithOptions(old, client.MergeFromWithOptimisticLock{}))
}

func (r *AlibabaCloudCSIDriverReconciler) snapshots(ctx context.Context, kind string) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("snapshot.storage.k8s.io/v1")
	list.SetKind(kind + "List")
	err := r.live().List(ctx, list)
	if meta.IsNoMatchError(err) {
		return nil, nil
	}
	return list.Items, err
}

// Run all reads before deleting anything. Include externally managed classes
// when resolving claims (the platform creates NAS classes independently).
func (r *AlibabaCloudCSIDriverReconciler) drained(ctx context.Context, driver string, classes []storage.StorageClass, snaps []unstructured.Unstructured) error {
	var pv core.PersistentVolumeList
	if err := r.live().List(ctx, &pv); err != nil {
		return err
	}
	for _, v := range pv.Items {
		if v.Spec.CSI != nil && v.Spec.CSI.Driver == driver {
			return fmt.Errorf("%s in use by PV %s", driver, v.Name)
		}
	}
	names := map[string]bool{}
	for _, sc := range classes {
		if sc.Provisioner == driver {
			names[sc.Name] = true
		}
	}
	var pvc core.PersistentVolumeClaimList
	if err := r.live().List(ctx, &pvc); err != nil {
		return err
	}
	for _, v := range pvc.Items {
		if (v.Spec.StorageClassName != nil && names[*v.Spec.StorageClassName]) || names[v.Annotations["volume.beta.kubernetes.io/storage-class"]] || v.Annotations["volume.kubernetes.io/storage-provisioner"] == driver {
			return fmt.Errorf("%s in use by PVC %s/%s", driver, v.Namespace, v.Name)
		}
	}
	var pods core.PodList
	if err := r.live().List(ctx, &pods); err != nil {
		return err
	}
	for _, pod := range pods.Items {
		for _, vol := range pod.Spec.Volumes {
			if vol.CSI != nil && vol.CSI.Driver == driver {
				return fmt.Errorf("%s in use by inline volume in Pod %s/%s", driver, pod.Namespace, pod.Name)
			}
		}
	}
	var va storage.VolumeAttachmentList
	if err := r.live().List(ctx, &va); err != nil {
		return err
	}
	for _, v := range va.Items {
		if v.Spec.Attacher == driver {
			return fmt.Errorf("%s in use by VolumeAttachment %s", driver, v.Name)
		}
	}
	contents, err := r.snapshots(ctx, "VolumeSnapshotContent")
	if err != nil {
		return err
	}
	for _, v := range contents {
		d, _, _ := unstructured.NestedString(v.Object, "spec", "driver")
		if d == driver {
			return fmt.Errorf("%s in use by VolumeSnapshotContent %s", driver, v.GetName())
		}
	}
	vs, err := r.snapshots(ctx, "VolumeSnapshot")
	if err != nil {
		return err
	}
	for _, v := range vs {
		n, _, _ := unstructured.NestedString(v.Object, "spec", "volumeSnapshotClassName")
		for _, s := range snaps {
			if s.Object["driver"] == driver && s.GetName() == n {
				return fmt.Errorf("%s in use by VolumeSnapshot %s/%s", driver, v.GetNamespace(), v.GetName())
			}
		}
		if n == "" {
			if bound, _, _ := unstructured.NestedString(v.Object, "status", "boundVolumeSnapshotContentName"); bound == "" {
				return fmt.Errorf("cannot resolve pending VolumeSnapshot %s/%s", v.GetNamespace(), v.GetName())
			}
		}
	}
	return nil
}

func (r *AlibabaCloudCSIDriverReconciler) lifecycle(ctx context.Context, cr *api.AlibabaCloudCSIDriver) error {
	deleting := !cr.DeletionTimestamp.IsZero()
	active := map[string]bool{diskDriverName: cr.Spec.Disk.Enabled && !deleting, nasDriverName: cr.Spec.NAS.Enabled && !deleting}
	desired := map[string]bool{}
	for _, sc := range cr.Spec.Disk.StorageClasses {
		if active[diskDriverName] {
			desired[sc.Name] = true
		}
	}
	for _, sc := range cr.Spec.NAS.StorageClasses {
		if active[nasDriverName] {
			desired[sc.Name] = true
		}
	}
	var classes storage.StorageClassList
	if err := r.live().List(ctx, &classes); err != nil {
		return err
	}
	snaps, err := r.snapshots(ctx, "VolumeSnapshotClass")
	if err != nil {
		return err
	}
	var remove []client.Object
	for _, b := range []struct{ driver, name string }{{diskDriverName, "disk"}, {nasDriverName, "nas"}} {
		if active[b.driver] {
			continue
		}
		var owned []client.Object
		for i := range classes.Items {
			sc := &classes.Items[i]
			if sc.Provisioner == b.driver && metav1.IsControlledBy(sc, cr) {
				owned = append(owned, sc)
			}
		}
		for i := range snaps {
			s := &snaps[i]
			if s.Object["driver"] == b.driver && metav1.IsControlledBy(s, cr) {
				owned = append(owned, s)
			}
		}
		for _, obj := range []client.Object{
			&apps.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "csi-" + b.name + "-controller", Namespace: operatorNamespace}},
			&apps.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "csi-" + b.name + "-node", Namespace: operatorNamespace}},
			&storage.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: b.driver}},
		} {
			err := r.live().Get(ctx, client.ObjectKeyFromObject(obj), obj)
			if errors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if metav1.IsControlledBy(obj, cr) {
				owned = append(owned, obj)
			}
		}
		if len(owned) == 0 {
			continue
		}
		if err := r.drained(ctx, b.driver, classes.Items, snaps); err != nil {
			return err
		}
		remove = append(remove, owned...)
	}
	if len(remove) > 0 {
		current := &api.AlibabaCloudCSIDriver{}
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(cr), current); err != nil {
			return err
		}
		if current.ResourceVersion != cr.ResourceVersion {
			return fmt.Errorf("configuration changed during drain; retry")
		}
		for _, o := range remove {
			uid, rv := o.GetUID(), o.GetResourceVersion()
			if err := r.Delete(ctx, o, client.Preconditions{UID: &uid, ResourceVersion: &rv}); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
	}
	// Keep retired classes for existing consumers, but never keep stale defaults.
	for i := range classes.Items {
		sc := &classes.Items[i]
		if active[sc.Provisioner] && !desired[sc.Name] && metav1.IsControlledBy(sc, cr) {
			old := sc.DeepCopy()
			setDefaults(sc, nil, defaultClass, virtClass, "storageclass.beta.kubernetes.io/is-default-class")
			if err := r.patchChanged(ctx, old, sc); err != nil {
				return err
			}
		}
	}
	snapName := cr.Spec.Disk.Snapshot.ClassName
	if snapName == "" {
		snapName = defaultDiskSnapClassName
	}
	for i := range snaps {
		s := &snaps[i]
		if active[diskDriverName] && metav1.IsControlledBy(s, cr) && (!cr.Spec.Disk.Snapshot.Enabled || s.GetName() != snapName) {
			old := s.DeepCopy()
			setDefaults(s, nil, snapshotDefault)
			if err := r.patchChanged(ctx, old, s); err != nil {
				return err
			}
		}
	}
	return nil
}
