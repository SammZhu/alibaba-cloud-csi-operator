package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	storage "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestForeignObjectsSurviveRetryAndUninstall(t *testing.T) {
	ctx := context.Background()
	for _, o := range []client.Object{
		&core.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: serviceAccountName, Namespace: operatorNamespace}},
		&rbac.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "alibaba-cloud-csi-role"}},
		&rbac.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "alibaba-cloud-csi-binding"}},
		&rbac.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "alibabacloud-csi-privileged"}},
		&storage.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: diskDriverName}},
		&apps.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "csi-disk-controller", Namespace: operatorNamespace}},
		&apps.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "csi-disk-node", Namespace: operatorNamespace}},
	} {
		t.Run(o.GetName(), func(t *testing.T) {
			cr := defaultCR()
			o.SetUID("external")
			o.SetAnnotations(map[string]string{managedManifestAnnotation: "{}", "keep": "yes"})
			s := newScheme(t)
			c := fake.NewClientBuilder().WithScheme(s).WithRESTMapper(openshiftRESTMapper()).WithObjects(cr, o).WithStatusSubresource(cr).Build()
			r := &AlibabaCloudCSIDriverReconciler{Client: c, APIReader: c, Scheme: s}
			key := client.ObjectKeyFromObject(cr)
			run := func() error { _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); return err }
			read := func() client.Object {
				obj := o.DeepCopyObject().(client.Object)
				checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(o), obj))
				return obj
			}
			original := read()
			for range 2 {
				if err := run(); err == nil || !strings.Contains(err.Error(), "not controlled by this driver") {
					t.Fatalf("expected ownership refusal, got %v", err)
				}
				if !reflect.DeepEqual(original, read()) {
					t.Fatal("modified foreign object")
				}
			}
			checkLifecycle(t, c.Get(ctx, key, cr))
			checkLifecycle(t, c.Delete(ctx, cr))
			for range 6 {
				checkLifecycle(t, run())
			}
			if err := c.Get(ctx, key, cr); !apierrors.IsNotFound(err) {
				t.Fatalf("uninstall incomplete: %v", err)
			}
			if !reflect.DeepEqual(original, read()) {
				t.Fatal("changed foreign object during retirement")
			}
		})
	}
}

func TestLegacyCRDRejectsSecondNameBeforeWrites(t *testing.T) {
	ctx := context.Background()
	s := newScheme(t)
	cr := defaultCR()
	cr.Name = "another"
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(cr).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
	key := client.ObjectKeyFromObject(cr)
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err == nil {
		t.Fatal("accepted arbitrary driver name")
	}
	checkLifecycle(t, c.Get(ctx, key, cr))
	if len(cr.Finalizers) > 0 {
		t.Fatal("attached finalizer to foreign CR")
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: serviceAccountName}, &core.ServiceAccount{}); !apierrors.IsNotFound(err) {
		t.Fatal("created shared RBAC")
	}
}
