package controller

import (
	"context"
	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"strings"
	"testing"
)

func TestWorkloadIdentity(t *testing.T) {
	cr := defaultCR()
	cr.Spec.NAS.Enabled = true
	ctx := context.Background()
	scheme := newScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithStatusSubresource(cr).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: scheme}
	key := client.ObjectKeyFromObject(cr)
	id := &api.WorkloadIdentity{Phase: "Prepare", Account: "1234567890123456", ClusterID: "11111111-1111-1111-1111-111111111111", STSRegion: "cn-wulanchabu", VPC: true, PluginDigest: "sha256:" + strings.Repeat("a", 64)}
	for _, phase := range []string{"Prepare", "Active", "Active", "Prepare", "legacy"} {
		checkLifecycle(t, c.Get(ctx, key, cr))
		id.Phase = phase
		cr.Spec.Auth.OIDC = id
		if phase == "legacy" {
			cr.Spec.Auth.OIDC = nil
		}
		checkLifecycle(t, c.Update(ctx, cr))
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		checkLifecycle(t, err)
		for _, name := range allIdentityNames {
			k := client.ObjectKey{Namespace: operatorNamespace, Name: name}
			checkLifecycle(t, c.Get(ctx, k, &core.ServiceAccount{}))
			var pod core.PodSpec
			if strings.HasSuffix(name, "node") {
				ds := &apps.DaemonSet{}
				checkLifecycle(t, c.Get(ctx, k, ds))
				pod = ds.Spec.Template.Spec
			} else {
				d := &apps.Deployment{}
				checkLifecycle(t, c.Get(ctx, k, d))
				pod = d.Spec.Template.Spec
			}
			active := phase == "Active"
			if (active && pod.ServiceAccountName != name) || (!active && pod.ServiceAccountName != serviceAccountName) {
				t.Fatal("wrong SA")
			}
			for _, container := range pod.Containers {
				env := map[string]string{}
				for _, e := range container.Env {
					env[e.Name] = e.Value
				}
				expect := active && container.Name == "csi-plugin"
				mounted := false
				for _, m := range container.VolumeMounts {
					if m.Name == "csi-oidc" {
						mounted = m.ReadOnly
					}
				}
				if mounted != expect || (env["ALIBABA_CLOUD_OIDC_TOKEN_FILE"] != "") != expect {
					t.Fatal("projection mismatch")
				}
				if expect && strings.HasPrefix(name, "csi-disk-") && env["DISK_AD_CONTROLLER"] != "true" {
					t.Fatal("node-side attachment enabled")
				}
				if expect && (!strings.HasSuffix(env["ALIBABA_CLOUD_ROLE_ARN"], "-p2-"+name) || env["ALIBABA_CLOUD_ECS_METADATA_DISABLED"] != "true" || env["RAM_ROLE_TOKEN"] != "" || container.Image != csiImage+"@"+id.PluginDigest) {
					t.Fatal("credential drift")
				}
			}
		}
	}
	id.Phase = "Active"
	cr.Spec.Auth.OIDC = id
	if len(identitySubjects(cr, true)) != 3 || len(identitySubjects(cr, false)) != 5 {
		t.Fatal("incorrect subjects")
	}
	cr.Spec.ExtraEnv = []api.EnvVarSpec{{Name: "ACCESS_KEY_ID", Value: "private-sentinel"}}
	if err := validateIdentity(cr); err == nil || strings.Contains(err.Error(), "private-sentinel") {
		t.Fatal("mixed credentials")
	}
	cr.Spec.ExtraEnv = nil
	id.Phase = "unknown"
	if validateIdentity(cr) == nil {
		t.Fatal("unknown mode")
	}
}

func TestOIDCForeignAccountAndCredentialDrift(t *testing.T) {
	ctx := context.Background()
	scheme := newScheme(t)
	cr := defaultCR()
	cr.Spec.Auth.OIDC = &api.WorkloadIdentity{Phase: "Active", Account: "1234567890123456", ClusterID: "11111111-1111-1111-1111-111111111111", STSRegion: "cn-wulanchabu", PluginDigest: "sha256:" + strings.Repeat("a", 64)}
	sa := &core.ServiceAccount{}
	sa.Name, sa.Namespace = "csi-disk-node", operatorNamespace
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sa).Build()
	r := &AlibabaCloudCSIDriverReconciler{Client: c, Scheme: scheme}
	if r.ensureRBAC(ctx, cr) == nil {
		t.Fatal("adopted foreign SA")
	}
	checkLifecycle(t, r.ensureDiskControllerDeployment(ctx, cr, "fixture"))
	d := &apps.Deployment{}
	checkLifecycle(t, c.Get(ctx, client.ObjectKey{Name: "csi-disk-controller", Namespace: operatorNamespace}, d))
	d.Spec.Template.Spec.Containers[0].EnvFrom = []core.EnvFromSource{{SecretRef: &core.SecretEnvSource{LocalObjectReference: core.LocalObjectReference{Name: "other"}}}}
	checkLifecycle(t, c.Update(ctx, d))
	if r.ensureDiskControllerDeployment(ctx, cr, "fixture") == nil {
		t.Fatal("preserved mixed environment")
	}
}
