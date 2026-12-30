package controller

import (
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	api "github.com/SammZhu/alibaba-cloud-csi-operator/api/v1alpha1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
)

var allIdentityNames = []string{"csi-disk-controller", "csi-disk-node", "csi-nas-controller", "csi-nas-node"}

func identityNames(cr *api.AlibabaCloudCSIDriver) []string {
	var names []string
	if cr.Spec.Auth.OIDC != nil {
		if cr.Spec.Disk.Enabled {
			names = append(names, allIdentityNames[:2]...)
		}
		if cr.Spec.NAS.Enabled {
			names = append(names, allIdentityNames[2:]...)
		}
	}
	return names
}

func identitySubjects(cr *api.AlibabaCloudCSIDriver, privileged bool) []rbac.Subject {
	// Retain the original SA for rolling upgrades and rollback.
	names := []string{serviceAccountName}
	if id := cr.Spec.Auth.OIDC; id != nil && id.Phase == "Active" {
		names = append(names, identityNames(cr)...)
	}
	var result []rbac.Subject
	for _, name := range names {
		if privileged && strings.HasSuffix(name, "-controller") {
			continue
		}
		result = append(result, rbac.Subject{Kind: "ServiceAccount", Namespace: operatorNamespace, Name: name})
	}
	return result
}

func validateIdentity(cr *api.AlibabaCloudCSIDriver) error {
	id := cr.Spec.Auth.OIDC
	if id == nil {
		return nil
	}
	if (id.Phase != "Prepare" && id.Phase != "Active") || len(identityNames(cr)) == 0 || cr.Spec.OSS.Enabled ||
		len(cr.Spec.ExtraEnv) != 0 || (cr.Spec.ImageTag != "" && cr.Spec.ImageTag != "v1.35.3") ||
		!regexp.MustCompile(`^[0-9]{16}$`).MatchString(id.Account) ||
		!regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`).MatchString(id.ClusterID) ||
		!regexp.MustCompile(`^cn-[a-z0-9-]+$`).MatchString(id.STSRegion) ||
		!regexp.MustCompile(`^sha256:[a-f0-9]{64}$`).MatchString(id.PluginDigest) ||
		(cr.Spec.ECSEndpoint != "" && !regexp.MustCompile(`^ecs(-vpc)?\.cn-[a-z0-9-]+\.aliyuncs\.com$`).MatchString(cr.Spec.ECSEndpoint)) {
		return errors.New("invalid CSI workload identity or incompatible driver configuration")
	}
	return nil
}

func injectIdentity(cr *api.AlibabaCloudCSIDriver, name string, pod *core.PodSpec) error {
	id := cr.Spec.Auth.OIDC
	if id == nil {
		return nil
	}
	if err := validateIdentity(cr); err != nil {
		return err
	}
	if id.Phase == "Prepare" {
		return nil
	}
	pod.ServiceAccountName = name
	ttl := int64(3600)
	pod.Volumes = append(pod.Volumes, core.Volume{Name: "csi-oidc", VolumeSource: core.VolumeSource{
		Projected: &core.ProjectedVolumeSource{Sources: []core.VolumeProjection{{ServiceAccountToken: &core.ServiceAccountTokenProjection{
			Audience: "sts.aliyuncs.com", Path: "token", ExpirationSeconds: &ttl,
		}}}},
	}})
	root := "acs:ram::" + id.Account + ":"
	prefix := "ocp-" + id.ClusterID
	for i := range pod.Containers {
		c := &pod.Containers[i]
		if c.Name != "csi-plugin" {
			continue
		}
		c.Image = csiImage + "@" + id.PluginDigest
		c.VolumeMounts = append(c.VolumeMounts, core.VolumeMount{Name: "csi-oidc", MountPath: "/var/run/oidc", ReadOnly: true})
		env := []core.EnvVar{}
		for _, e := range c.Env {
			if e.ValueFrom != nil && e.ValueFrom.FieldRef != nil {
				e.ValueFrom.FieldRef.APIVersion = "v1"
			}
			if e.Name != "RAM_ROLE_TOKEN" {
				env = append(env, e)
			}
		}
		// credentials-go v1.4.10 builds its STS endpoint from region and VPC.
		// Hide alternate profile files and the driver's higher priority ACK token.
		if strings.HasPrefix(name, "csi-disk-") {
			env = append(env, core.EnvVar{Name: "DISK_AD_CONTROLLER", Value: "true"})
		}
		c.Env = append(env, []core.EnvVar{
			{Name: "ALIBABA_CLOUD_ROLE_ARN", Value: root + "role/" + prefix + "-p2-" + name},
			{Name: "ALIBABA_CLOUD_OIDC_PROVIDER_ARN", Value: root + "oidc-provider/" + prefix},
			{Name: "ALIBABA_CLOUD_OIDC_TOKEN_FILE", Value: "/var/run/oidc/token"},
			{Name: "ALIBABA_CLOUD_STS_REGION", Value: id.STSRegion},
			{Name: "ALIBABA_CLOUD_VPC_ENDPOINT_ENABLED", Value: strconv.FormatBool(id.VPC)},
			{Name: "ALIBABA_CLOUD_ECS_METADATA_DISABLED", Value: "true"},
			{Name: "ALIBABA_CLOUD_CLI_PROFILE_DISABLED", Value: "true"},
			{Name: "ALIBABA_CLOUD_CREDENTIALS_FILE", Value: "/var/run/oidc/no-profile"},
			{Name: "ALIBABA_CLOUD_ACK_ADDON_TOKEN_PATH", Value: "/var/run/oidc/no-addon"},
		}...)
		return nil
	}
	return errors.New("missing CSI plugin")
}

// Three-way reconciliation preserves unrelated fields. Do not preserve extra
// credential sources injected into a plugin when activating workload identity.
func checkMergedIdentity(desired, merged map[string]interface{}) error {
	template := func(m map[string]interface{}) map[string]interface{} {
		for _, k := range []string{"spec", "template", "spec"} {
			m, _ = m[k].(map[string]interface{})
		}
		return m
	}
	plugin := func(p map[string]interface{}) map[string]interface{} {
		containers, _ := p["containers"].([]interface{})
		for _, item := range containers {
			c := item.(map[string]interface{})
			if c["name"] == "csi-plugin" {
				return c
			}
		}
		return nil
	}
	want := template(desired)
	if want == nil || want["serviceAccountName"] == serviceAccountName {
		return nil
	}
	got := template(merged)
	c := plugin(got)
	if c == nil || c["envFrom"] != nil || !reflect.DeepEqual(c["env"], plugin(want)["env"]) ||
		!reflect.DeepEqual(c["volumeMounts"], plugin(want)["volumeMounts"]) {
		return errors.New("unexpected CSI plugin environment or mount drift")
	}
	return nil
}
