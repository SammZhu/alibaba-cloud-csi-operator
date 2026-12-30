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

func namedList(items []interface{}) bool {
	for _, v := range items {
		m, ok := v.(map[string]interface{})
		if !ok {
			return false
		}
		if name, ok := m["name"].(string); !ok || name == "" {
			return false
		}
	}
	return len(items) > 0
}

// Tolerations have no name. Match the taint key and effect instead of
// carrying stale values between unrelated positions in a changing list.
func mergeTolerations(current interface{}, want []interface{}, previous interface{}) []interface{} {
	have, _ := current.([]interface{})
	old, _ := previous.([]interface{})
	type key struct{ taint, effect string }
	identity := func(v interface{}) key {
		m, _ := v.(map[string]interface{})
		taint, _ := m["key"].(string)
		effect, _ := m["effect"].(string)
		return key{taint, effect}
	}
	managed := map[key]bool{}
	for _, v := range old {
		managed[identity(v)] = true
	}
	out := make([]interface{}, 0, len(want))
	for _, v := range want {
		managed[identity(v)] = true
		out = append(out, v)
	}
	for _, v := range have {
		if !managed[identity(v)] {
			out = append(out, v)
		}
	}
	return out
}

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
				// A whole field may disappear through omitempty. Prune only
				// the keys that we wrote, retaining admission-injected peers.
				delete(out, k)
				switch prior := old[k].(type) {
				case map[string]interface{}:
					// EnvVar.valueFrom is a union. Keeping a defaulted
					// secretKeyRef would invalidate a replacement literal.
					if len(prior) > 0 && k != "valueFrom" {
						rest := mergeManifest(have[k], map[string]interface{}{}, prior).(map[string]interface{})
						if len(rest) > 0 {
							out[k] = rest
						}
					}
				case []interface{}:
					if k == "tolerations" {
						if rest := mergeTolerations(have[k], nil, prior); len(rest) > 0 {
							out[k] = rest
						}
					} else if namedList(prior) {
						rest := mergeManifest(have[k], []interface{}{}, prior).([]interface{})
						if len(rest) > 0 {
							out[k] = rest
						}
					}
				}
			}
		}
		for k, v := range want {
			if list, ok := v.([]interface{}); ok && k == "tolerations" {
				out[k] = mergeTolerations(have[k], list, old[k])
			} else {
				out[k] = mergeManifest(have[k], v, old[k])
			}
		}
		return out
	}
	if want, ok := desired.([]interface{}); ok {
		have, _ := current.([]interface{})
		old, _ := previous.([]interface{})
		if namedList(want) || (len(want) == 0 && namedList(old)) {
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
		if cr.Spec.Auth.OIDC != nil && cr.Spec.Auth.OIDC.Phase == "Active" {
			if err := checkMergedIdentity(desired, merged); err != nil {
				return err
			}
		}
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
		// Unmarshal reuses non-nil maps and slice elements. Start empty so
		// removed selectors and old EnvVar sources cannot leak into the patch.
		updated := reflect.New(reflect.TypeOf(obj).Elem()).Interface().(client.Object)
		if err := json.Unmarshal(data, updated); err != nil {
			return err
		}
		return r.Patch(ctx, updated, client.MergeFromWithOptions(existing, client.MergeFromWithOptimisticLock{}))
	})
}
