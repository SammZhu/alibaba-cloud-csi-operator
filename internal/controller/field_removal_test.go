package controller

import (
	"context"
	"testing"

	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSchedulingAndEnvRemoval(t *testing.T) {
	ctx := context.Background()
	s := newScheme(t)
	cr := defaultCR()
	c := fake.NewClientBuilder().WithScheme(s).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
	for backend, ensure := range map[string]func(context.Context, *api.AlibabaCloudCSIDriver, string) error{"disk": r.ensureDiskControllerDeployment, "nas": r.ensureNASControllerDeployment} {
		t.Run(backend, func(t *testing.T) {
			apply := func() *apps.Deployment {
				t.Helper()
				checkLifecycle(t, ensure(ctx, cr, "plugin:v1"))
				d := &apps.Deployment{}
				checkLifecycle(t, c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "csi-" + backend + "-controller"}, d))
				return d
			}
			cr.Spec.Controller.NodeSelector = map[string]string{"old": "yes"}
			cr.Spec.Controller.Tolerations = []api.TolerationSpec{{Key: "old", Operator: "Exists"}}
			cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "SWITCH", Value: "before"}, {Name: "DROP", Value: "old"}}
			d := apply()
			pod := &d.Spec.Template.Spec
			pod.NodeSelector["admission"] = "keep"
			pod.Tolerations = append(pod.Tolerations, core.Toleration{Key: "injected", Operator: "Exists"})
			pod.Containers[0].Env = append(pod.Containers[0].Env, core.EnvVar{Name: "EXTERNAL", Value: "keep"})
			checkLifecycle(t, c.Update(ctx, d))
			cr.Spec.Controller.NodeSelector = map[string]string{"new": "yes"}
			cr.Spec.Controller.Tolerations = nil
			cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "SWITCH", SecretKeyRef: &api.SecretKeySelector{Name: "custom", Key: "key"}}}
			for stage := 0; stage < 3; stage++ {
				got := apply()
				pod := got.Spec.Template.Spec
				if _, ok := pod.NodeSelector["old"]; ok || pod.NodeSelector["admission"] != "keep" {
					t.Fatal(pod.NodeSelector)
				}
				if stage == 0 && pod.NodeSelector["new"] != "yes" || stage > 0 && len(pod.NodeSelector) != 1 {
					t.Fatal(pod.NodeSelector)
				}
				if len(pod.Tolerations) != 2 || pod.Tolerations[0].Key != "node-role.kubernetes.io/master" || pod.Tolerations[1].Key != "injected" {
					t.Fatal(pod.Tolerations)
				}
				env := map[string]core.EnvVar{}
				for _, e := range pod.Containers[0].Env {
					env[e.Name] = e
				}
				if env["EXTERNAL"].Value != "keep" || env["DROP"].Name != "" {
					t.Fatal(env)
				}
				e := env["SWITCH"]
				if stage == 0 && (e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef.Name != "custom") ||
					stage == 1 && (e.Value != "after" || e.ValueFrom != nil) ||
					stage == 2 && e.Name != "" {
					t.Fatal(e)
				}
				if apply().ResourceVersion != got.ResourceVersion {
					t.Fatal("repeat update")
				}
				cr.Spec.Controller.NodeSelector = map[string]string{}
				cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "SWITCH", Value: "after"}}
				if stage == 1 {
					cr.Spec.ExtraEnv = nil
				}
			}
		})
	}
}

func TestLastManagedKeyRemoval(t *testing.T) {
	ctx := context.Background()
	s := newScheme(t)
	c := fake.NewClientBuilder().WithScheme(s).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: s}
	cr := defaultCR()
	d := &apps.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"}}
	d.Annotations = map[string]string{"managed": "old"}
	d.Spec.Template.Spec.Containers = []core.Container{{Name: "manager", Resources: core.ResourceRequirements{Limits: core.ResourceList{core.ResourceCPU: resource.MustParse("1")}}}}
	apply := func() *apps.Deployment {
		checkLifecycle(t, r.createOrUpdate(ctx, cr, d))
		got := &apps.Deployment{}
		checkLifecycle(t, c.Get(ctx, client.ObjectKeyFromObject(d), got))
		return got
	}
	live := apply()
	live.Annotations["external"] = "keep"
	live.Spec.Template.Spec.Containers[0].Resources.Limits[core.ResourceMemory] = resource.MustParse("64Mi")
	checkLifecycle(t, c.Update(ctx, live))
	d.Annotations = nil
	d.Spec.Template.Spec.Containers[0].Resources = core.ResourceRequirements{}
	got := apply()
	limits := got.Spec.Template.Spec.Containers[0].Resources.Limits
	if got.Annotations["managed"] != "" || got.Annotations["external"] != "keep" || len(limits) != 1 || limits.Memory().String() != "64Mi" || apply().ResourceVersion != got.ResourceVersion {
		t.Fatal(got.Annotations, limits)
	}
}
