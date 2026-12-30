# Quick Start

> [Optional CSI workload identity](OIDC.md) is a source candidate for the public cloud. Legacy authentication remains the default. Use the Ansible migration and rollback flow for OIDC before any downgrade or retirement. Offline tests only.

Get hands-on with the Alibaba Cloud CSI operator in the order that wastes the
least of your time:

1. **[See it work in ~5 minutes](#1-see-it-work-in-5-minutes-no-cloud-account)** — one command, on your laptop, **no Alibaba account and no storage spend**.
2. **[Use it for real](#2-use-it-for-real)** — deploy it using the companion Ansible project and provision real disk/NAS volumes.
3. **[Pick the right project](#3-which-project-do-i-need)** — this operator is one piece; the worker plane and the full OpenShift-on-Alibaba install live in sibling repos.

> **Unofficial, community-maintained.** Not affiliated with or endorsed by
> Alibaba Cloud, Red Hat, or OpenShift. Apache-2.0, provided as-is.

---

For an isolated development catalog use the [Ansible build guide](OPERATIONS.md#development-bundles).

## 1. See it work in 5 minutes (no cloud account)

This spins up a throwaway [kind](https://kind.sigs.k8s.io/) cluster, runs **this
operator** out-of-cluster against it, applies an `AlibabaCloudCSIDriver` custom
resource, and asserts the operator reconciles **every** managed object plus the
CR status. **Hermetic: no Alibaba credentials, no volumes are provisioned.**

**Prerequisites** (all `brew install …` on macOS): `kind`, `kubectl`, `go`, and a
container runtime — Docker if present, otherwise Podman (bump the Podman machine
to ≥ 4 GiB).

```sh
make demo
```

You'll watch it print `✓` for each assertion and finish with
`✅ kind smoke PASSED`:

| Stage | What it proves |
|---|---|
| `[install]` | the operator CRD + external-snapshotter CRDs apply; the manager starts and its cache syncs against a real API server. |
| `[reconcile]` | applying the CR makes the operator create the `CSIDriver` objects, the StorageClasses (including the Block `volumeMode` VM class with the OKV virt-default annotation), the disk + NAS controller Deployments and node DaemonSets, the shared RBAC, and the disk `VolumeSnapshotClass` (and correctly **no** NAS one). |
| `[status]` | the CR reports `diskDriverReady=false`, `nasDriverReady=false`, `Available=False`, `Progressing=True` because the cloud workloads cannot finish their rollouts. |

> The CSI **driver pods** themselves won't become Ready in kind (no cloud, no
> `/dev`) — the demo asserts the **operator** created and wired everything, which
> is the real "does the operator work" gate. Actual volume provisioning is the
> live tier (real OpenShift on Alibaba).

Want to poke at the cluster afterwards instead of tearing it down:

```sh
KEEP_CLUSTER=1 ./hack/kind-smoke.sh   # prints the KUBECONFIG + operator log path
# Inspect the retained objects using the printed KUBECONFIG. The manager has stopped.
kind delete cluster --name csi-op-smoke
```

The retained mode skips teardown. Without KEEP_CLUSTER the demo checks a held
Deployment, a late PVC and independent NAS retention before uninstalling.
The default demo is the same run as `make test-kind-smoke` in CI — so a green `make demo` is
also your local signal that a build is healthy.

---

## 2. Use it for real

First run the [ownership checks](OPERATIONS.md#ownership-checks) on your intended
cluster. The v0.1.16 image predates the development controller's refusal to
adopt unowned resources.

Use the companion [security and installation guide](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/PLATFORM-SECURITY.md)
for a new cluster. Phase 08 installs the operator directly. On a registered
public installation with the dedicated Worker client already prepared, a full
rerun from its `ansible/` directory uses
`ansible-playbook -i inventory.yml playbooks/site-post.yml` and can reconcile
worker pools. For a standalone catalog first [review OLM permissions](OPERATIONS.md#olm-permissions).

For lower-level maintenance of an existing cluster, from THIS repository's root:

```sh
# From the v0.1.16 checkout. The upstream driver retains imageTag v1.35.3.
kubectl apply -k config/default
kubectl -n alibaba-cloud-csi-operator-system rollout status \
  deployment/alibaba-cloud-csi-operator-controller-manager --timeout=180s
kubectl apply -f config/samples/csi_v1alpha1_alibabacloudcsidriver.yaml
kubectl get alicsid cluster -o yaml
```

Edit the sample for your ECS RAM role, storage classes and node topology before
applying it. Source changes take effect only after you build/publish and select
the matching image. For OLM packaging see [RELEASE.md](../RELEASE.md); historical
`04-csi-*.yaml` files are not in this checkout. Choose a single management path.

> **Readiness and deployment considerations**
>
> - `Available=True` requires the enabled workloads to finish their current rollouts.
>   This does not replace live PVC provisioning and I/O checks.
> - Off Alibaba ECS, expect `Available=False` / `Progressing=True`; the drivers
>   cannot use the ECS metadata service or cloud storage APIs.
> - If another default StorageClass exists, set `defaultStorageClass: false` or
>   explicitly choose which class should be default.
> - For SNO, use `controller.replicas: 1` to reduce overhead. Anti-affinity is
>   preferred, so it does not itself prevent two replicas sharing a node.
> - The CR is cluster-scoped; omit namespace. Driver workloads run in kube-system.
>
> See [OPERATIONS.md](OPERATIONS.md) for drift recovery, health interpretation and
> upgrade acceptance, class migration and protected removal. Verify the finalizer before deleting the CR.

## 3. Which project do I need?

This operator is the **storage layer**. Depending on your goal you may want a
sibling project instead — or in addition:

| Your goal | Use | Quick demo |
|---|---|---|
| Provision Alibaba **block (ESSD) / file (NAS) volumes** on an existing OpenShift cluster | **This repo** (`alibaba-cloud-csi-operator`) | `make demo` (above) |
| Add Alibaba ECS **worker machines** to a CAPI/OpenShift management cluster | [`openshift-capi-alicloud`](https://github.com/SammZhu/openshift-capi-alicloud) — the day-2 worker plane | its own `make demo` |
| Install a **whole OpenShift cluster on Alibaba Cloud** end-to-end (VPC/SLB, control plane, then workers + this operator for storage) | [`alibaba-openshift`](https://github.com/SammZhu/alibaba-openshift) — the ansible automation | See its [E2E-RUNBOOK](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/E2E-RUNBOOK.md) |

Typical full-stack flow: `alibaba-openshift` installs the cluster and, as part of
its `site-post` step, deploys the **worker provider** and **this CSI operator**
onto it. If you're doing the whole thing, start at `alibaba-openshift`; if you
already have a cluster and just need storage, you're in the right place.

See [platform release review](../RELEASE.md#platform-release-review) before changing the deployed combination.
