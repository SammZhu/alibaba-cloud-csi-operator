package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	csiv1alpha1 "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const managedManifestAnnotation = "csi.alibabacloud.com/managed-manifest"

// mergeManifest owns fields present in the manifest and removes fields dropped
// from its previous version. Other fields (API defaults, injected metadata and
// admission defaults) survive. Named lists use element identity, not position.
func mergeManifest(current, desired, previous interface{}) interface{} {
	if want, ok := desired.(map[string]interface{}); ok {
		have, _ := current.(map[string]interface{})
		old, _ := previous.(map[string]interface{})
		out := map[string]interface{}{}
		for k, v := range have {
			out[k] = v
		}
		for k := range old {
			if _, exists := want[k]; !exists {
				delete(out, k)
			}
		}
		for k, v := range want {
			out[k] = mergeManifest(have[k], v, old[k])
		}
		return out
	}
	if want, ok := desired.([]interface{}); ok {
		have, _ := current.([]interface{})
		old, _ := previous.([]interface{})
		named := len(want) > 0
		for _, v := range want {
			m, ok := v.(map[string]interface{})
			if !ok || m["name"] == nil {
				named = false
				break
			}
		}
		if named {
			index := func(items []interface{}) map[string]interface{} {
				out := map[string]interface{}{}
				for _, v := range items {
					if m, ok := v.(map[string]interface{}); ok {
						if n, ok := m["name"].(string); ok {
							out[n] = v
						}
					}
				}
				return out
			}
			h, o := index(have), index(old)
			out := []interface{}{}
			seen := map[string]bool{}
			for _, v := range want {
				n := v.(map[string]interface{})["name"].(string)
				seen[n] = true
				out = append(out, mergeManifest(h[n], v, o[n]))
			}
			for _, v := range have {
				if m, ok := v.(map[string]interface{}); ok {
					n, _ := m["name"].(string)
					if !seen[n] && o[n] == nil {
						out = append(out, v)
					}
				}
			}
			return out
		}
		// Non-associative lists are replaced. Merge map elements at the same index
		// to retain server defaults such as toleration.operator.
		out := make([]interface{}, len(want))
		for i, v := range want {
			var h, o interface{}
			if len(have) == len(want) {
				h = have[i]
			}
			if len(old) == len(want) {
				o = old[i]
			}
			out[i] = mergeManifest(h, v, o)
		}
		return out
	}
	return desired
}

func objectMap(obj client.Object) (map[string]interface{}, error) {
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	out := map[string]interface{}{}
	err = json.Unmarshal(data, &out)
	return out, err
}

// Require the same controller identity for writes and retirement. A name,
// label or historical managed-manifest annotation cannot confer ownership.
func ownedByDriver(obj metav1.Object, cr *csiv1alpha1.AlibabaCloudCSIDriver) bool {
	ref := metav1.GetControllerOf(obj)
	return ref != nil && cr.UID != "" && ref.UID == cr.UID && ref.Name == cr.Name &&
		ref.Kind == "AlibabaCloudCSIDriver" && ref.APIVersion == csiv1alpha1.GroupVersion.String()
}

func (r *AlibabaCloudCSIDriverReconciler) createOrUpdate(ctx context.Context, cr *csiv1alpha1.AlibabaCloudCSIDriver, obj client.Object) error {
	if err := controllerutil.SetControllerReference(cr, obj, r.Scheme); err != nil {
		return err
	}
	desired, err := objectMap(obj)
	if err != nil {
		return err
	}
	delete(desired, "status")
	metadata := desired["metadata"].(map[string]interface{})
	delete(metadata, "creationTimestamp")
	delete(metadata, "resourceVersion")
	manifest, err := json.Marshal(desired)
	if err != nil {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		// A missing field in the live response must never inherit the
		// desired owner reference from the object used for creation.
		existing := reflect.New(reflect.TypeOf(obj).Elem()).Interface().(client.Object)
		if err := r.live().Get(ctx, client.ObjectKeyFromObject(obj), existing); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			fresh := obj.DeepCopyObject().(client.Object)
			a := fresh.GetAnnotations()
			if a == nil {
				a = map[string]string{}
			}
			a[managedManifestAnnotation] = string(manifest)
			fresh.SetAnnotations(a)
			return r.Create(ctx, fresh)
		}
		if !ownedByDriver(existing, cr) {
			return fmt.Errorf("%T %s is not controlled by this driver; verify ownership before migration", existing, client.ObjectKeyFromObject(existing))
		}
		previous := map[string]interface{}{}
		if raw := existing.GetAnnotations()[managedManifestAnnotation]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &previous); err != nil {
				return fmt.Errorf("invalid managed manifest on %s: %w", existing.GetName(), err)
			}
		}
		current, err := objectMap(existing)
		if err != nil {
			return err
		}
		merged := mergeManifest(current, desired, previous).(map[string]interface{})
		meta := merged["metadata"].(map[string]interface{})
		// The merge can preserve an unmanaged annotation map by reference.
		// Copy it before adding our record so the no-op comparison still sees
		// the unmodified current object, including upgrades.
		existingAnnotations, _ := meta["annotations"].(map[string]interface{})
		a := map[string]interface{}{}
		for k, v := range existingAnnotations {
			a[k] = v
		}
		a[managedManifestAnnotation] = string(manifest)
		meta["annotations"] = a
		if reflect.DeepEqual(current, merged) {
			return nil
		}
		data, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		updated := existing.DeepCopyObject().(client.Object)
		if err := json.Unmarshal(data, updated); err != nil {
			return err
		}
		return r.Patch(ctx, updated, client.MergeFromWithOptions(existing, client.MergeFromWithOptimisticLock{}))
	})
}
