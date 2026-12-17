//go:build integration

package controller

import (
	"context"
	"testing"

	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestAPIFieldRemoval(t *testing.T) {
	server := &envtest.Environment{}
	config, err := server.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { checkLifecycle(t, server.Stop()) })
	s := newScheme(t)
	c, err := client.New(config, client.Options{Scheme: s})
	checkLifecycle(t, err)
	r := &AlibabaCloudCSIDriverReconciler{Client: c, APIReader: c, Scheme: s}
	ctx := context.Background()
	cr := defaultCR()
	apply := func() *apps.Deployment {
		t.Helper()
		checkLifecycle(t, r.ensureDiskControllerDeployment(ctx, cr, "example.invalid/driver:test"))
		d := &apps.Deployment{}
		checkLifecycle(t, c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "csi-disk-controller"}, d))
		return d
	}
	cr.Spec.Controller.NodeSelector = map[string]string{"old": "yes"}
	cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "SWITCH", Value: "before"}}
	apply()
	cr.Spec.Controller.NodeSelector = map[string]string{"new": "yes"}
	cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "SWITCH", SecretKeyRef: &api.SecretKeySelector{Name: "test", Key: "key"}}}
	d := apply()
	if v := d.Spec.Template.Spec.NodeSelector; len(v) != 1 || v["new"] != "yes" {
		t.Fatal(v)
	}
	cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "SWITCH", Value: "after"}}
	cr.Spec.Controller.NodeSelector = map[string]string{}
	d = apply()
	if len(d.Spec.Template.Spec.NodeSelector) != 0 || apply().ResourceVersion != d.ResourceVersion {
		t.Fatal("selectors or updates did not settle")
	}
}
