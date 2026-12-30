# CSI workload identity for OpenShift

Development feature, tested offline only. The released operator does not implement this field. See the [Ansible deployment and recovery guide](https://github.com/SammZhu/alibaba-openshift/blob/1f430f3ac4afe1b0d1b2d155f0ac80b79ca737dd/docs/OIDC-CSI.md). Use that entry point for an existing, registered, non-OLM public cloud installation. Upgrade the schema and manager together using separately reviewed artifacts before migration. The playbook checks the installed manager digest. It neither publishes images nor upgrades a release.

## Credential consumers

The manager reconciles Kubernetes objects. Cloud requests originate in the upstream csi-plugin. [Disk](https://github.com/kubernetes-sigs/alibaba-cloud-csi-driver/blob/v1.35.3/pkg/disk/disk.go) and NAS [v1](https://github.com/kubernetes-sigs/alibaba-cloud-csi-driver/blob/v1.35.3/pkg/nas/cloud/nas_client_v1.go) and [v2](https://github.com/kubernetes-sigs/alibaba-cloud-csi-driver/blob/v1.35.3/pkg/nas/cloud/nas_client_v2.go) use [the plugin provider](https://github.com/kubernetes-sigs/alibaba-cloud-csi-driver/blob/v1.35.3/pkg/credentials/credential.go). This branch targets v1.35.3 at 038412d0c4cbb3520af378a57d9313235f80fd36 and its pinned credentials-go v1.4.10.

Omit spec.auth.oidc to keep the existing shared ServiceAccount, instance role, Secret references, AK/SK or existing externally managed session credential configuration. The operator does not implement an AK-based AssumeRole broker. The operator host's CLI profile is independent of the plugin. Existing explicit extraEnv installations require a reviewed migration to the clean public configuration first. No Secret is read or converted by the identity transition.

The [default SDK chain](https://github.com/aliyun/credentials-go/blob/v1.4.10/credentials/providers/default.go) checks environment credentials before OIDC and can try other providers after failure. The driver also prefers an ACK managed token. Active rejects extraEnv, removes RAM_ROLE_TOKEN, disables SDK instance credentials and CLI lookup, and redirects file providers to absent paths on a read-only projection. Keep images and admission configuration free of ambient credentials and credential URIs. Instance metadata for topology can still be needed. Restrict access to privileged nodes, pods, token requests and the driver CR. Projected volume isolation does not defend against host compromise. Never collect raw plugin errors, request bodies, environment dumps, tokens or session credentials.

## Reconciliation

* Prepare creates driver-owned ServiceAccounts in kube-system for enabled services. Names match the existing csi-disk-controller, csi-disk-node, csi-nas-controller and csi-nas-node workloads. A foreign object blocks adoption. Existing pods keep their credential path.
* Active selects each dedicated account, grants the existing CSI Kubernetes role and grants privileged SCC only to new node accounts. Original shared bindings remain for rolling migration. Only csi-plugin receives the sts.aliyuncs.com projection at /var/run/oidc/token, valid for 3600 seconds. Kubernetes API authentication remains available. Disk uses DISK_AD_CONTROLLER=true so that the controller owns attach and detach.
* Each role name is ocp-&lt;clusterID&gt;-p2-&lt;workload&gt;. The provider is ocp-&lt;clusterID&gt;. The CR stores phase, account, clusterID, stsRegion, vpc and pluginDigest. The SDK builds the endpoint using ALIBABA_CLOUD_STS_REGION and ALIBABA_CLOUD_VPC_ENDPOINT_ENABLED. [Refresh](https://github.com/aliyun/credentials-go/blob/v1.4.10/credentials/providers/oidc.go) occurs on credential use within 180 seconds of expiration and rereads the projected file.
* Removing only spec.auth.oidc restores the legacy template. Verify all rollouts before revoking RAM trust. Dormant managed SAs remain for retries until CR deletion. Do not downgrade the operator or schema, disable backends or remove the issuer first. Never delete a PVC, PV or StorageClass to roll back authentication.

## Offline checks

Use Go from go.mod and ansible-core 2.18. Populate the dependency cache on a connected build host first. Run from the repository root.

```sh
go mod download
go mod download github.com/aliyun/credentials-go@v1.4.10
(cd "$(go env GOMODCACHE)/github.com/aliyun/credentials-go@v1.4.10" && go mod download)
```

With the cache present and an immutable checkout, run offline.

```sh
export GOPROXY=off CGO_ENABLED=0
ansible-playbook -i localhost, ansible/verify-candidate.yml -e "expected_source=$(git rev-parse HEAD)"
ansible-playbook -i localhost, ansible/verify-oidc-sdk.yml
go test -count=1 ./internal/... ./api/... ./cmd/...
```

The SDK test uses a private copy of the pinned dependency and substitutes its HTTP function with an in-memory stub. It tests endpoint selection, rereading a rotated file, refresh and denial. No real token, signed exchange, image validation or storage I/O is involved. The Kubernetes tests use a fake client. Validate actual pod admission, container logs, token rotation, RAM boundaries and storage operations before release.
