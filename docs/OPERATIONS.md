# CSI reconciliation and recovery

The CR is the desired configuration. Owned Deployments, DaemonSets, RBAC,
ServiceAccounts and CSIDriver objects are watched and repaired; a two-minute
recheck also covers optional dependencies and missed events. Pending workloads
are rechecked after ten seconds. A CR status update alone does not trigger a
workload rollout. API-defaulted fields and unrelated annotations are preserved.
Resources controlled by a different object are rejected rather than stolen.
On upgrade, existing workloads receive their first managed-field record while
retaining unrelated annotations; subsequent no-op reconciles do not rewrite it.

`Available=True` and each backend's Ready flag require the current Deployment
and DaemonSet generations to have completed rollouts. Zero eligible DaemonSet
nodes are not ready. `Progressing=True` means workloads are pending;
`Degraded=True` reports reconciliation errors. Status-write errors are retried,
and LastTransitionTime changes only when a condition's status changes.
Optional backend Ready booleans may be omitted when false; Conditions remain
the primary status interface.
No health probe provisions billable storage: use a separate live PVC/read/write
check after rollout. An OSS mount request is rejected as unsupported. Explicitly enabling snapshots
without the VolumeSnapshotClass API reports Degraded and retries after the API
is installed.

## Install and inspect

Use the companion alibaba-openshift Ansible `site-post.yml` for the full platform.
QUICKSTART.md also documents the existing lower-level manifest path and links
the OLM release packaging guide. Choose only one manager for the same resources.

```sh
kubectl get alibabacloudcsidriver cluster -o yaml
kubectl -n kube-system get deployment csi-disk-controller csi-nas-controller
kubectl -n kube-system get daemonset csi-disk-node csi-nas-node
```

Only inspect enabled backends. Check image pulls, controller/node logs, RAM
permissions and eligible nodes when Progressing persists. After changing the CR,
wait for status.observedGeneration to match metadata.generation and Available
before running the live storage checks.

## Acceptance after upgrading the operator

Run `go test ./internal/...` for health transitions, drift repair, stable no-op
reconciles, default/annotation preservation and status-write failures.
`make test-kind-smoke` creates the managed resources and expects pending health
without Alibaba Cloud. It is not a storage provisioning test.
On a dedicated test cluster, delete a driver Deployment and verify automatic
recreation, change a managed image and verify restoration, then repeat a
reconcile with no changes and confirm no extra rollout. Run the existing
Ansible `13-csi-smoke.yml` for real storage acceptance.

## Scope of this maintenance release

StorageClass immutable-field migration and safe backend disable/uninstall are
separate lifecycle work. Changing enabled=false currently stops ensuring that
backend; it does not safely drain or uninstall existing storage workloads.
Do not delete the CR as a repair action: its owner references garbage-collect
managed resources and can interrupt existing storage operations.
