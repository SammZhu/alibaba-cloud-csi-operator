# alibaba-cloud-csi-operator

> [Optional CSI workload identity](docs/OIDC.md) is a source candidate for the public cloud. Legacy authentication remains the default. Use the Ansible migration and rollback flow for OIDC before any downgrade or retirement. Offline tests only.

For AEVP source qualification see [candidate verification](docs/OPERATIONS.md#aevp-candidate-verification).

**Operator v0.1.16** ships Linux amd64 images on Quay under
`quay.io/samzhu/alibaba-cloud-csi-operator` with the same tag for the
`-bundle` and `-catalog` repositories. The upstream plugin stays at v1.35.3.
Review [backend retirement](docs/OPERATIONS.md#disable-and-uninstall) before
upgrading. Version v0.1.16 waits for resources to disappear during retirement. Check the current generation and condition reasons. During
`Draining` or `Uninstalling`, keep the operator running and leave finalizers intact.
A successful delete request alone does not confirm removal.

**Before installation or upgrade**, run the [ownership checks](docs/OPERATIONS.md#ownership-checks).
The development controller refuses to adopt unmanaged objects and accepts only the
cluster-scoped driver named `cluster`. The published v0.1.16 image can still
adopt unowned objects. Stop on a collision even when installing that release.

OLM Operator that installs and manages [Alibaba Cloud CSI Driver](https://github.com/kubernetes-sigs/alibaba-cloud-csi-driver)
on OpenShift clusters running in **External Platform** mode.

> [!TIP]
> **New here? Run `make demo`.** It runs the operator against a throwaway local
> [kind](https://kind.sigs.k8s.io/) cluster and watches it reconcile a full CSI
> driver in ~5 minutes — **no Alibaba account, no storage spend**. Then read
> **[docs/QUICKSTART.md](docs/QUICKSTART.md)** for the Ansible deployment and to
> figure out [which project you need](docs/QUICKSTART.md#3-which-project-do-i-need).

## Overview

When OpenShift runs in External Platform mode, no cloud-provider CSI driver is installed automatically.
This operator fills that gap — it deploys and reconciles all CSI components declaratively through a
single `AlibabaCloudCSIDriver` custom resource.

| Phase | Storage type | Status |
|-------|-------------|--------|
| P1    | Disk / EBS (cloud_efficiency, cloud_essd; Block + Filesystem) | ✅ Implemented |
| P1    | NAS file storage (ReadWriteMany, for VM live migration) | ✅ Implemented |
| —     | OSS object storage | Backup target only (via OADP), **not a mount driver** — see Scope |

## Positioning — driver vs. operator

This project is **not** a reimplementation of the CSI driver. The data-plane driver
(provision / attach / mount / expand / snapshot against Alibaba Cloud APIs) is the upstream
[`kubernetes-sigs/alibaba-cloud-csi-driver`](https://github.com/kubernetes-sigs/alibaba-cloud-csi-driver).
This repo is the **OpenShift-native lifecycle + integration layer** around that driver — the same
relationship as `aws-ebs-csi-driver-operator` ↔ `aws-ebs-csi-driver`.

| | Upstream driver | This operator |
|---|---|---|
| Layer | Data plane (CSI gRPC) | Control plane (driver lifecycle; OLM packaging available) |
| Responsibility | Talk to ECS/NAS APIs, mount volumes | Install / reconcile / upgrade the driver on OpenShift |

Why it must exist: AWS / Azure / GCP / vSphere all ship a first-party CSI operator inside OpenShift,
but **Alibaba Cloud is not an OpenShift-supported platform**, so in External / `none` platform mode
nothing installs or manages the Alibaba CSI driver for you. This operator provides what the bare
upstream driver does not:

- **OLM packaging** (CatalogSource / bundle / CSV) and an independent release line.
- **OpenShift / RHCOS glue**: `seLinuxMount: true`, SCC `privileged` binding, HA controller pinned to
  control-plane nodes, IMDSv2 RAM-role auth (`ramToken: v2`, no AK/SK).
- **OpenShift Virtualization (OKV/KubeVirt) integration**: CDI does not recognise the Alibaba drivers,
  so the operator patches `StorageProfile` (claimPropertySets / cloneStrategy), exposes a per-class
  `volumeMode` (Block for VM OS disks, Filesystem for general PVCs), and a disk `VolumeSnapshotClass`.
- **Air-gap** image strategy and opinionated, ready-to-use StorageClasses.

## Scope — Alibaba Cloud storage service coverage

CSI is only meaningful for *volume*-type storage. This operator targets what general OpenShift and
OKV workloads actually need — block (EBS) and file (NAS):

| Alibaba service | Volume-type? | Upstream plugin | This operator | Rationale |
|---|---|---|---|---|
| **EBS / cloud disk (ESSD)** | Block | ✅ diskplugin | ✅ **core** | RWO; VM OS disk (Block) + general PVCs; CSI snapshots |
| **NAS file storage** | File | ✅ nasplugin | ✅ **core** | RWX; VM live migration + shared data |
| **OSS object storage** | Object (FUSE-mountable, but shouldn't) | ✅ ossplugin (ossfs) | **Backup only** | ossfs has poor random I/O and non-POSIX semantics → used as the OADP backup target (S3) / CDI import source, not a runtime volume |
| **Tablestore** | ❌ not a volume (NoSQL, SDK/API) | ❌ (impossible by nature) | ❌ N/A | Like DynamoDB — apps use the SDK; never a PV |
| **Apsara File Storage for HDFS** | HDFS protocol (not POSIX mount) | ❌ (no standard CSI) | ❌ out of scope | Big-data via Hadoop/HDFS client, not a POSIX volume |
| **DBFS (database file storage)** | Database-oriented shared block | ⚠️ specialised (dbfs) | ❌ not yet | Niche (self-managed DBs); not needed for general/OKV workloads |
| **CPFS (parallel file storage)** | Parallel FS | ✅ cpfs | ❌ not yet | HPC only; very high cost (P3) |

**Not done ≠ not considered.** OSS is deliberately positioned as backup/import, not a mount driver.
Tablestore and HDFS-version are not "volumes" at all (NoSQL API / HDFS protocol) and are outside CSI
by nature. DBFS and CPFS are volume-type and have upstream plugins, but serve niche database / HPC
scenarios outside the current target (general workloads + virtualization). The `AlibabaCloudCSIDriver`
CR is already structured per backend (`disk` / `nas` / `oss`), so adding e.g. `dbfs` later is a spec
addition, not an architecture change — there is simply no scenario demand for it now.

## Architecture

```
CatalogSource (OLM)
  └─ Subscription → InstallPlan
       └─ alibaba-cloud-csi-operator Pod
            └─ watches AlibabaCloudCSIDriver CR
                 ├─ CSIDriver object
                 ├─ ServiceAccount + ClusterRole + ClusterRoleBinding
                 ├─ SCC privileged binding (OpenShift)
                 ├─ CSI Controller Deployment (control-plane nodes)
                 ├─ CSI Node DaemonSet (all nodes, privileged)
                 └─ StorageClass objects
```

## Custom Resource

```yaml
apiVersion: csi.alibabacloud.com/v1alpha1
kind: AlibabaCloudCSIDriver
metadata:
  name: cluster          # singleton, always use this name
spec:
  disk:
    enabled: true
    defaultStorageClass: true
    storageClasses:
      - name: alicloud-disk-efficiency
        type: cloud_efficiency
        reclaimPolicy: Delete
        allowVolumeExpansion: true
      - name: alicloud-disk-essd
        type: cloud_essd
        reclaimPolicy: Delete
        allowVolumeExpansion: true
  nas:
    enabled: false
  oss:
    enabled: false
  imageTag: v1.35.3          # upstream kubernetes-sigs/alibaba-cloud-csi-driver tag
  auth:
    ramToken: v2             # ECS instance metadata IMDSv2, no AK/SK needed
  controller:
    replicas: 2
    nodeSelector:
      node-role.kubernetes.io/master: ""
    tolerations:
      - key: node-role.kubernetes.io/master
        effect: NoSchedule
```

> `Available=True` now requires enabled controller Deployments and node DaemonSets
> to finish their current rollouts. With no eligible nodes or cloud access the CR
> remains `Available=False`, `Progressing=True`. This is component readiness;
> validate real PVC provisioning and I/O separately. The operator watches managed
> workloads and RBAC, repairs drift, and periodically rechecks dependencies.
> See [operations and recovery](docs/OPERATIONS.md) and
> [QUICKSTART](docs/QUICKSTART.md) before installing.

## Authentication

The public-cloud sample uses the ECS instance RAM role. On Apsara, use the
platform's Phase 08 credential settings and [rotation procedure](docs/OPERATIONS.md#credential-rotation).
For instance roles:

- ECS nodes must have a RAM Role attached with disk-related permissions.
- The CSI driver fetches temporary tokens from the ECS instance metadata endpoint automatically.

Required RAM policy actions on the node RAM Role:
```
ecs:AttachDisk, ecs:DetachDisk, ecs:DescribeDisks, ecs:CreateDisk, ecs:DeleteDisk,
ecs:ResizeDisk, ecs:CreateSnapshot, ecs:DeleteSnapshot, ecs:DescribeSnapshots,
ecs:CreateAutoSnapshotPolicy, ecs:ApplyAutoSnapshotPolicy, ecs:DeleteAutoSnapshotPolicy,
ecs:DescribeAutoSnapshotPolicyEx, ecs:ModifyDiskAttribute
```

## Change storage or remove a driver

Follow [operations](docs/OPERATIONS.md#change-storage-classes) first. Immutable
changes require new class names. Disabling a backend now removes its owned
classes and workloads after drain checks. Verify the storage-protection
finalizer before deleting the CR. Earlier images can immediately lose children.
Keep the operator running until the CR disappears.

## Install on OpenShift

Use the companion alibaba-openshift Ansible installation guide. Its Phase 08
deploys the operator directly. Use site-post only for a registered rerun with
the Worker credentials prepared. See [QUICKSTART](docs/QUICKSTART.md#2-use-it-for-real).

For an existing cluster's lower-level manifest deployment, the paths below exist
in this repository. They use the operator image tag in config/manager; they do
not build the current checkout. Publish/select your tested operator image before
using this path for a source upgrade.

```sh
kubectl apply -k config/default
kubectl -n alibaba-cloud-csi-operator-system rollout status \
  deployment/alibaba-cloud-csi-operator-controller-manager --timeout=180s
kubectl apply -f config/samples/csi_v1alpha1_alibabacloudcsidriver.yaml
kubectl get alibabacloudcsidriver cluster -o yaml
```

The OLM bundle/catalog is a separate release path described in
[RELEASE.md](RELEASE.md). This repository does not contain the historical
`04-csi-*.yaml` install files; those old commands must not be copied from a
standalone checkout. Do not install both OLM and the direct/Ansible deployment
against the same resources.

## Build

### Prerequisites

- Go 1.26.12+ (matches go.mod and the patched builder)
- operator-sdk v1.42.2
- Docker / Podman

> **Cutting a release?** Follow **[RELEASE.md](RELEASE.md)** — it covers the
> version bump and digest-pinning the bundle (`make bundle-pin-operator`). The
> snippets below are for ad-hoc / dev image builds.

### Development operator, bundle and catalog

From a Linux amd64 checkout use Ansible Core, Podman, operator-sdk v1.42.2
and opm v1.55.0. Authenticate to your own sandbox registry first. This
command **publishes three development images**. Use a fresh tag and an
isolated catalog. The staged CSV retains the package version and channel
and must never be mixed into a release index.

```sh
ansible-playbook -i localhost, ansible/dev-images.yml \
  -e "dev_registry=${REGISTRY:?set registry/namespace}" \
  -e "dev_tag=dev-$(git rev-parse --short HEAD)-$(date +%s)"
```

The playbook pins the manager from the operator push receipt, checks all
three CSV references inside the built image and indexes the pushed bundle
by digest. For a local render without pushing anything see
[development builds](docs/OPERATIONS.md#development-bundles).
The committed bundle remains pinned to the release. The development
controller also removes dropped workload fields, including replaced node
selectors and old environment values. The v0.1.16 release predates this fix.

### Local development

```bash
make generate manifests   # regenerate DeepCopy + CRDs
make fmt vet              # format and vet
go test ./api/... ./cmd/... ./internal/...   # unit tests without the e2e suite
```

## Testing

Four tiers, fastest first:

| Tier | Command | Needs | Covers |
|------|---------|-------|--------|
| **Unit** | `go test ./internal/...` | nothing (fake client) | reconcile helpers, claim-property-sets, conditions |
| **kind smoke** | `make test-kind-smoke` | kind + docker/podman + go | runs the operator out-of-cluster against a real API server, applies a CR, and asserts it creates the CSIDriver objects, StorageClasses (incl. the Block VM class), disk+NAS controller Deployments + node DaemonSets, RBAC, the disk VolumeSnapshotClass (and **no** NAS one), and `status` pending without cloud. **Hermetic — no Alibaba cloud.** Runs in CI. |
| **e2e** | `make test-e2e` | kind + image build | operator-sdk scaffold e2e (operator deploys in-cluster, metrics endpoint) |
| **live** | n/a (manual) | real OpenShift on Alibaba | actual PVC / NAS / snapshot provisioning against the cloud (tracked as #32-34) |

The default `make test-kind-smoke` also holds a disk Deployment in deletion,
adds a late claim and checks that the registration survives while NAS stays active.
See [operations](docs/OPERATIONS.md#acceptance-after-upgrading-the-operator)
for release digest checks and diagnostics.

The kind smoke is the practical "does the operator actually work" gate: it exercises
the real reconcile loop end-to-end without any cloud credentials. The CSI driver Pods
themselves won't become Ready in kind (no cloud, no `/dev`) — that is the live tier's job.

```bash
make test-kind-smoke                 # create cluster, run, assert, tear down
KEEP_CLUSTER=1 ./hack/kind-smoke.sh  # leave it up to inspect (prints KUBECONFIG)
```

## Status

```
$ kubectl get alicsid cluster -o jsonpath='{.status.conditions[?(@.type=="Available")].status}{"\n"}'
True
```

## License

Apache License 2.0

See [platform release review](RELEASE.md#platform-release-review) before changing the deployed combination.

### Offline recovery and OLM checks

Run `python3 hack/olm_policy.py` with PyYAML before packaging. The
[OLM permissions guide](docs/OPERATIONS.md#olm-permissions) covers install
approval, cluster-wide role review and the explicit administrator verbs.
Follow [restart and rollback checks](docs/OPERATIONS.md#recovery-after-a-restart)
from the repository root. The restart test covers Disk alone and Disk with NAS.
`python3 hack/test-dev-bundle.py` uses local tool doubles and SQLite. Development
and future release builds verify the catalog's stable head, immutable bundle
path and embedded manager references before catalog push. Existing v0.1.16
artifacts stay unchanged.
