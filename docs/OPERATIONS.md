# CSI reconciliation and recovery

> [Optional CSI workload identity](OIDC.md) is a source candidate for the public cloud. Legacy authentication remains the default. Use the Ansible migration and rollback flow for OIDC before any downgrade or retirement. Offline tests only.

Before upgrading from v0.1.15, compare existing disk and NAS workloads to the CR.
Resolve unintended enabled=false settings first. After rollout, verify the
protection finalizer and current observedGeneration before any retirement.

The CR is the desired configuration. Owned Deployments, DaemonSets, RBAC,
ServiceAccounts and CSIDriver objects are watched and repaired; a two-minute
recheck also covers optional dependencies and missed events. Pending workloads
are rechecked after ten seconds. A CR status update alone does not trigger a
workload rollout. API-defaulted fields and unrelated annotations are preserved.
Resources controlled by a different object are rejected rather than stolen.
On upgrade, workloads already controlled by this CR receive their first managed-field record while
retaining unrelated annotations; subsequent no-op reconciles do not rewrite it.

`Available=True` requires every enabled backend's current Deployment
and DaemonSet generations to have completed rollouts. Zero eligible DaemonSet
nodes are not ready. `Progressing=True` covers rollout and pending retirement.
`Degraded=True` reports reconciliation errors. Status-write errors are retried,
and LastTransitionTime changes only when a condition's status changes.
Optional backend Ready booleans may be omitted when false; Conditions remain
the primary status interface.
No health probe provisions billable storage: use a separate live PVC/read/write
check after rollout. An OSS mount request is rejected as unsupported. Explicitly enabling snapshots
without the VolumeSnapshotClass API reports Degraded and retries after the API
is installed.

## Ownership checks

Run these read-only checks against the intended cluster before choosing either
install path. Skip the driver query only on a fresh cluster without that CRD.
Check the snapshot API separately where installed.

```sh
kubectl config current-context
kubectl get alibabacloudcsidrivers.csi.alibabacloud.com -o yaml
kubectl -n kube-system get sa/alibaba-cloud-csi-sa deployment/csi-disk-controller deployment/csi-nas-controller daemonset/csi-disk-node daemonset/csi-nas-node --ignore-not-found -o yaml
kubectl get clusterrole/alibaba-cloud-csi-role clusterrolebinding/alibaba-cloud-csi-binding clusterrolebinding/alibabacloud-csi-privileged csidriver/diskplugin.csi.alibabacloud.com csidriver/nasplugin.csi.alibabacloud.com --ignore-not-found -o yaml
kubectl get storageclasses -o yaml
kubectl get volumesnapshotclasses.snapshot.storage.k8s.io -o yaml
```

The only supported CR is cluster-scoped and named `cluster`. If a differently
named CR exists, stop before changing the CRD. Migrate its consumers and retire
it with its current manager and protection intact. Check every existing target
object, including the configured class names. Its controller reference must
match the driver's API version, kind, name and UID. On a fresh install any
existing target is a collision. Check historical records for prior unintended
adoption before uninstalling an older deployment.

With the development controller a collision reports Degraded and leaves the
conflicting object unchanged. The new CRD also rejects additional names.
v0.1.16 does not include these safeguards. Stop on an unknown owner, even
with a managed-manifest annotation. There is no automatic transfer or force
switch. For a legacy migration, inventory UIDs, back up manifests and data,
obtain owner approval, migrate consumers and let the verified original manager
retire the old objects before retrying. Never add owner references by hand
or remove finalizers to bypass a conflict.

## Install and inspect

Follow [the Ansible installation sequence](QUICKSTART.md#2-use-it-for-real) for the full platform.
QUICKSTART.md also documents the existing lower-level manifest path and links
the OLM release packaging guide. Choose only one manager for the same resources.

```sh
kubectl get alibabacloudcsidriver cluster -o yaml
kubectl -n kube-system get deployment,daemonset
```

Only inspect enabled backends. Check image pulls, controller/node logs, RAM
permissions and eligible nodes when Progressing persists. After changing the CR,
wait for status.observedGeneration to match metadata.generation and Available
before running the live storage checks.

## Acceptance after upgrading the operator

Run `go test ./internal/...` for health transitions, drift repair, stable no-op
reconciles, default/annotation preservation and status-write failures.
`make test-kind-smoke` creates the managed resources and expects pending health
without Alibaba Cloud. Run from the repository root with Go, kind, kubectl,
Docker or Podman and network access for dependencies and snapshot CRDs.
The smoke test first rejects a second CR name and checks that a pre-existing
ServiceAccount stays unowned. It removes only its own disposable fixture.
The teardown phase injects a temporary finalizer in the disposable cluster.
With disk disabled, expect `Available.reason` to move from `Blocked` to
`Draining` and back to `Blocked` for a late PVC. Only deleting the test claim
allows the disk registration to disappear. NAS remains until CR deletion.
Use `go test ./internal/controller -run TestDelayedRetirement -count=1` for
a local simulation with cached Go dependencies. Neither test provisions storage.

For a tagged release, compare the Operator, Bundle and Catalog push receipts
with `release_digest`, `bundle_digest` and `catalog_digest` in the installer
proposal. Verify the Bundle CSV pins the same Operator before promotion.
Keep private rebuild digests separate from these three public digests.
On a dedicated test cluster, delete a driver Deployment and verify automatic
recreation, change a managed image and verify restoration, then repeat a
reconcile with no changes and confirm no extra rollout. Run the existing
Ansible `13-csi-smoke.yml` for real storage acceptance.

## OLM permissions

For a separate OLM installation, review the [Red Hat OLM Classic advisory](https://access.redhat.com/security/vulnerabilities/RHSB-2026-022)
and verify the fixed cluster, role aggregation settings and exceptions before
approving a plan. Use manual InstallPlan approval. Review the CSV, dependency
CSVs, catalog digest, manager account, SCC use and effective bindings. The
driver CRD is cluster-scoped even with a single-namespace OperatorGroup.
Keep driver writes with platform administrators. Do not aggregate the supplied
helper roles into tenant roles or grant the manager credential minting rights.
Check an actual tenant context for denied cluster-wide driver writes and verify
legitimate administrator access on a disposable cluster.

From the checkout root with Python 3, PyYAML and ansible-core installed, run

```sh
python3 hack/olm_policy.py
python3 hack/test-dev-bundle.py
```

The first compares the CSV manager grants with config/rbac, requires one
cluster-scoped driver API and checks unbound helper roles. The second uses
local tool doubles to exercise packaged manifest and catalog checks, including
a changed account, CRD scope, wildcard grant and image digest drift.
Development and release jobs inspect all packaged manifests before pushing
the bundle. The index check verifies the embedded CSV permissions before the
catalog push. On any mismatch, discard the candidate and review the source
and packaged manifests together. Earlier pushes may already exist.
The admin helper now lists explicit verbs including deletecollection on the
driver resource. Existing published v0.1.16 artifacts and installed roles
remain unchanged until separately upgraded. Audit those grants independently.

## Credential rotation

On the platform, follow [Phase 08](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/POST-INSTALL.md)
with the updated installer. It puts Secret references and a non-sensitive
`CSI_CREDENTIALS_REVISION` (Secret UID and resourceVersion) in `spec.extraEnv`.
Only a pod template change triggers a rollout. Updating a Secret alone does
not refresh an existing container's environment. For standalone installations
update the referenced Secret in kube-system and change the revision in the
managed CR. Never store keys in literal environment values. Check each enabled
controller and node rollout, then verify I/O and snapshot recovery before
retiring the previous credentials. When reverting to RAM roles remove both
static references and the marker, then verify the new rollout.

## Change storage classes

Deploy a build containing this change first. Inspect the running image and CR.
For a platform install, persist changes in the installation inventory/template
before running Phase 08 again. The lower-level kubectl examples below assume
a standalone installation. Pause other writers and provisioning throughout.

Expansion and Kubernetes/virtualization default annotations reconcile in place.
For provisioner, parameters (including encryption or NAS server), binding mode
or reclaim policy changes, a same-name request reports Degraded. Restore the old
spec or add a uniquely named class, retaining the old entry until tested.
Provision a new PVC, verify I/O, copy or restore data and switch consumers.
Move the default by reordering the list if needed. Removing a class from the list
retires its defaults and retains the object until backend removal. Existing
PVCs never migrate automatically. Roll back by restoring the old list and
consumer references before deleting any data. Foreign classes are rejected.

Switching off snapshots or renaming the snapshot class retires the previous
owned default. With profile patching enabled, only a recorded link still equal
to the operator's previous value is cleared. Inspect legacy CDI profiles and
external classes separately. Turning off profile patching leaves CDI objects alone.

## Disable and uninstall

The following condition reasons are available starting with v0.1.16.
The v0.1.15 image predates the additional waits. Check observedGeneration
against metadata.generation. Read the reason of Available and Progressing.

| Reason | Meaning and action |
|---|---|
| Enabled | At least one backend is enabled and the desired rollouts have finished. |
| Reconciling | An enabled workload is still rolling out. |
| Blocked | A consumer or unresolved snapshot prevents retirement. Inspect the Degraded message. |
| Draining | Owned workloads or driver resources remain. Wait for another live inventory. |
| Disabled | Both backends are off and the managed backend resources have disappeared. Shared RBAC remains. |
| Uninstalling | Deletion is pending, including any remaining owned RBAC. Wait for CR disappearance. |
| Degraded | Inspect the API or reconciliation error before retrying. |

While removal is pending, Available is False and Progressing is True.
Available means that the requested state was reached, including when both
backends are off. For partial retirement also verify the disabled backend’s
resources are gone. The operator requests foreground deletion of its own
children in stages, rechecking consumers on later passes. The CR itself
must use background deletion. A new consumer can block further work but
cannot cancel a deletion already accepted by Kubernetes.


Back up the CR and data. Verify the protection finalizer in the output before
proceeding. If absent, stop and upgrade the operator. List consumers across all
namespaces, including inline Pod CSI volumes, retained PVs, pending claims,
attachments, snapshot contents and unbound snapshots. Skip snapshot queries
only on clusters without the snapshot APIs.

```sh
kubectl get alicsid cluster -o yaml
kubectl get sc,pv,volumeattachment
kubectl get pvc,pods -A
kubectl get volumesnapshotclass,volumesnapshotcontent
kubectl get volumesnapshot -A
```

Stop new provisioning first. The checks are point-in-time reads, not admission
control. Migrate workloads, check each reclaim/deletion policy and independently
verify backups. The operator never deletes user claims, volumes or snapshots.
An unresolved pending snapshot can conservatively block removal. To retire NAS
only after draining it, run the following and inspect Degraded, observedGeneration
and the remaining workloads. Use disk instead of nas for disk retirement.

```sh
kubectl patch alicsid cluster --type=merge -p '{"spec":{"nas":{"enabled":false}}}'
kubectl get alicsid cluster -o yaml
kubectl -n kube-system get deploy,ds
```

A blocked change preserves the backend. Resolve the reported reference and wait
for retry, or re-enable it. Successful disable removes owned backend classes,
CSIDriver, controller and node workloads. Shared RBAC stays until CR deletion.
Externally managed classes (including the platform NAS class) require separate
retirement. Restore enabled=true and the class list to reinstall.

For full removal disable both backends, verify drain and confirm the CR carries
`csi.alibabacloud.com/storage-protection`. Keep the manager and CRD installed.
Use background deletion. Foreground cascading deletion can bypass protection
by removing children early. A deletion request cannot be cancelled.

```sh
kubectl delete alicsid cluster --cascade=background --wait=true --timeout=300s
kubectl get csidriver,sc
```

On timeout, inspect CR conditions, restore the manager if absent, fix API/RBAC
errors and finish migration. Never strip finalizers. After confirming CR and
owned children are gone, remove the operator through its original installation
method. Only for a dedicated direct installation with no other CRs, run
`kubectl delete -k config/default` from the matching checkout. This removes
the CRD and operator namespace. OLM users remove their Subscription and CSV
instead. Keep shared credentials, namespace policies and external resources
until separately audited. A later platform Phase 08 will reinstall the operator.


### Offline regression

Run `go test -count=1 ./internal/controller -run 'TestDelayedRetirement|TestProtection|TestCredentialRevisionRollout'`
from the repository root. Fake clients hold workload, driver and service
account finalizers, simulate a late PVC and resume across reconciler restarts. The credential test checks disk and NAS controllers and node plugins through rotation and rollback.

## Replacing scheduling and environment settings

For development builds, change the driver CR through its original manager.
Use a full replacement or JSON Patch for a selector map. A merge patch
adding a new key alone leaves the old key in the CR. Omitting the selector
restores the master selector. An explicit empty map removes managed selector
keys. Empty tolerations restore the controller default. When switching an
extraEnv entry between a literal and a Secret reference, replace the whole
entry. Keep only one source. Use Secret references for credentials.

Check both controller templates and the node DaemonSets. Inspect environment
variable names without printing literal values. Wait for observedGeneration,
rollout completion and Available before proceeding. For rollback restore
the saved CR through its original manager. Keep unrelated admission fields.

```sh
kubectl -n kube-system get deploy/csi-disk-controller deploy/csi-nas-controller -o custom-columns=NAME:.metadata.name,SELECTOR:.spec.template.spec.nodeSelector
kubectl -n kube-system get deploy/csi-disk-controller deploy/csi-nas-controller ds/csi-disk-node ds/csi-nas-node -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.template.spec.containers[0].env[*].name}{"\n"}{end}'
kubectl get alicsid cluster -o jsonpath='{.metadata.generation}{" "}{.status.observedGeneration}{" "}{.status.conditions}{"\n"}'
```

Only query enabled backends. Fields already orphaned by an older controller
and missing from its managed manifest cannot be distinguished from external
fields. Review these manually before changing the CR.

## Development bundles

From the repository root use a fully qualified, untagged operator repository
and the exact sha256 digest from a Podman push receipt. For an offline
render run the following with Ansible Core. No registry is contacted.

```sh
ansible-playbook -i localhost, ansible/dev-bundle.yml -e render_only=true \
  -e "dev_operator=${OPERATOR_REPO:?}@${OPERATOR_DIGEST:?}"
python3 hack/test-dev-bundle.py
```

The test uses Ansible Core and PyYAML with simulated Podman, operator-sdk
and opm commands. For an actual local image build replace `-e render_only=true`
with `-e "dev_bundle=${REGISTRY:?}/alibaba-cloud-csi-operator-bundle:dev-local"`.
The [three-image workflow](../README.md#development-operator-bundle-and-catalog)
also pushes the images. Stop if the CSV annotation, manager container or
manager related image differs from the push digest. Use a fresh development
tag after any interrupted publish. The playbook reports temporary paths for
receipts and staged files. Inspect them before local cleanup.

For offline controller checks run
`go test ./internal/controller -run 'TestSchedulingAndEnvRemoval|TestLastManagedKeyRemoval'`.
With local envtest binaries set KUBEBUILDER_ASSETS and run
`go test -tags integration ./internal/controller -run TestAPIFieldRemoval`.
Kind checks selector replacement against the API with `make demo`.

## Recovery after a restart

Before a maintenance test record the driver UID, generation, current Secret
reference and snapshot class. If a snapshot is pending, keep its PVC, class
and content. Restarting the operator does not resume data movement itself.
Check the external snapshotter and wait for readyToUse before restore.
A blocked disable must retain protection. Restore the original disk setting
on the same owner, wait for current status and check both workload rollouts.
On an interrupted platform regression use the installer's run-specific
recovery procedure. Never erase the run annotation to force a retry.

From the repository root with cached Go dependencies run

```sh
go test -count=1 ./internal/controller -run TestRestartWithSnapshotAndCredentialRollback
```

The test recreates the controller against persisted fake objects, starting
with an older CR without an explicit plugin tag. It verifies a pending
snapshot blocks retirement across two restarts and rotates Secret references
on Disk and NAS workloads before restoring the original reference.
It does not read Secret values or prove cloud-side credential validity.

For a local catalog check, run `python3 hack/test-dev-bundle.py`. It stages
a synthetic SQLite index and exercises the Ansible pre-push check against a
wrong bundle path and a wrong manager. Real catalog builds require opm v1.55.0
and a single stable channel. Retain both earlier push receipts on failure.

## AEVP candidate verification

Run from a clean repository root with ansible-core 2.18, the Go version in go.mod and cached modules for offline use. Use the independently reviewed full commit ID for `expected_source`. For a local self-check run

```sh
ansible-playbook -i localhost, ansible/verify-candidate.yml -e "expected_source=$(git rev-parse HEAD)"
```

CI checks the checkout commit, tracked schema digest and named foreign resource, retirement and restart tests. Review schema changes before updating the digest. Record the commit and checksum with the AEVP candidate. The result covers source only. Keep the current release v0.1.16 until a separately approved build has been verified by digest.
