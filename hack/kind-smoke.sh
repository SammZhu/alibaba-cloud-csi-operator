#!/usr/bin/env bash
# kind smoke test for alibaba-cloud-csi-operator.
#
# Brings up a throwaway kind cluster, runs THIS operator out-of-cluster against
# it, applies an AlibabaCloudCSIDriver CR, and asserts the operator reconciles
# every managed object plus the CR status.
#
#   [install]    operator CRD + external-snapshotter CRDs apply; the manager
#                starts and its cache syncs against a real API server.
#   [reconcile]  applying the CR makes the operator create the CSIDriver objects,
#                StorageClasses (incl. the Block volumeMode VM class), the disk +
#                NAS controller Deployments and node DaemonSets, the shared RBAC,
#                and the disk VolumeSnapshotClass.
#   [status]     the CR reports workloads pending (kind cannot run Alibaba CSI).
#
# HERMETIC: no Alibaba AK/SK, no real volumes are provisioned. The CSI driver
# pods themselves will NOT become Ready in kind (no cloud, no /dev) — this test
# asserts the OPERATOR created the objects, not that the driver works. That is
# the live-cluster job (#32-34).
#
# Requires: kind, kubectl, go. Container runtime: docker if present, else podman
# (KIND_EXPERIMENTAL_PROVIDER=podman; bump the podman machine to >=4GiB).
#
# Usage:  hack/kind-smoke.sh            # or: make test-kind-smoke
#   KEEP_CLUSTER=1 hack/kind-smoke.sh   # leave the cluster up to debug
set -euo pipefail

CLUSTER="${KIND_CLUSTER_NAME:-csi-op-smoke}"
CLUSTER_CREATED=0
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"
KUBECONFIG_FILE="$(mktemp -t csi-op-smoke-kubeconfig.XXXXXX)"
export KUBECONFIG="$KUBECONFIG_FILE"
OPERATOR_PID=""
OPERATOR_LOG="$(mktemp -t csi-op-smoke.XXXXXX.log)"
SNAP_VERSION="v8.2.0"

cleanup() {
  local rc=$?
  [[ -n "$OPERATOR_PID" ]] && kill "$OPERATOR_PID" >/dev/null 2>&1 || true
  if [[ "${KEEP_CLUSTER:-}" == "1" ]]; then
    echo
    echo "KEEP_CLUSTER=1 — leaving kind cluster '$CLUSTER' up with the operator stopped."
    echo "  export KUBECONFIG=$KUBECONFIG_FILE"
    echo "  operator log: $OPERATOR_LOG"
    echo "  delete with: kind delete cluster --name $CLUSTER"
  else
    if [[ "$CLUSTER_CREATED" == "1" ]]; then kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true; fi
    rm -f "$KUBECONFIG_FILE" "$OPERATOR_LOG"
  fi
  exit $rc
}
trap cleanup EXIT

# ---- preflight -------------------------------------------------------------
for bin in kind kubectl go; do
  command -v "$bin" >/dev/null 2>&1 || { echo "ERROR: '$bin' not found in PATH" >&2; exit 1; }
done
if command -v docker >/dev/null 2>&1; then
  echo "container runtime: docker"
else
  export KIND_EXPERIMENTAL_PROVIDER=podman
  echo "container runtime: podman (KIND_EXPERIMENTAL_PROVIDER=podman)"
fi
echo "kind: $(kind version 2>/dev/null)   kubectl: $(kubectl version --client -o yaml 2>/dev/null | awk '/gitVersion/{print $2; exit}')"

# ---- kind cluster ----------------------------------------------------------
if kind get clusters 2>/dev/null | grep -Fxq "$CLUSTER"; then
  echo "ERROR: cluster '$CLUSTER' already exists; set KIND_CLUSTER_NAME to an unused name" >&2
  exit 1
fi
echo "==> creating kind cluster '$CLUSTER'"
CLUSTER_CREATED=1
kind create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG_FILE" --wait 120s

# ---- CRDs ------------------------------------------------------------------
echo "==> installing operator CRD"
kubectl apply -f config/crd/bases/
kubectl wait --for=condition=Established crd/alibabacloudcsidrivers.csi.alibabacloud.com --timeout=60s

echo "==> installing external-snapshotter CRDs ($SNAP_VERSION) for the VolumeSnapshotClass path"
SNAP_OK=1
SNAP_BASE="https://raw.githubusercontent.com/kubernetes-csi/external-snapshotter/${SNAP_VERSION}/client/config/crd"
for c in volumesnapshotclasses volumesnapshotcontents volumesnapshots; do
  kubectl apply -f "${SNAP_BASE}/snapshot.storage.k8s.io_${c}.yaml" || SNAP_OK=0
done
[[ "$SNAP_OK" == "1" ]] && kubectl wait --for=condition=Established \
  crd/volumesnapshotclasses.snapshot.storage.k8s.io --timeout=60s || \
  { echo "ERROR: required snapshot CRDs unavailable"; exit 1; }

# ---- build + run the operator out-of-cluster -------------------------------
echo "==> building operator binary"
go build -o bin/manager ./cmd/main.go
echo "==> starting operator (out-of-cluster, against kind)"
./bin/manager --health-probe-bind-address=:18081 --metrics-bind-address=0 >"$OPERATOR_LOG" 2>&1 &
OPERATOR_PID=$!
sleep 3
kill -0 "$OPERATOR_PID" 2>/dev/null || { echo "ERROR: operator exited early"; cat "$OPERATOR_LOG"; exit 1; }

# Validate API admission and a real no-owner collision in this disposable cluster.
if denial="$(kubectl create --dry-run=server -f - 2>&1 <<'BAD'
apiVersion: csi.alibabacloud.com/v1alpha1
kind: AlibabaCloudCSIDriver
metadata: {name: second}
spec: {}
BAD
)"; then echo "unexpected second driver"; exit 1; fi
[[ "$denial" == *"driver name must be cluster"* ]] || { echo "$denial"; exit 1; }
kubectl -n kube-system create serviceaccount alibaba-cloud-csi-sa

# ---- apply the CR ----------------------------------------------------------
echo "==> applying AlibabaCloudCSIDriver CR (disk[3 SCs incl Block]+nas+snapshot+storageProfile)"
kubectl apply -f - <<'CR'
apiVersion: csi.alibabacloud.com/v1alpha1
kind: AlibabaCloudCSIDriver
metadata:
  name: cluster
spec:
  disk:
    enabled: true
    defaultStorageClass: true
    storageClasses:
      - { name: alicloud-disk-essd,        type: cloud_essd,       volumeMode: Filesystem }
      - { name: alicloud-disk-essd-block,  type: cloud_essd,       volumeMode: Block, virtDefault: true }
      - { name: alicloud-disk-efficiency,  type: cloud_efficiency, volumeMode: Filesystem }
    snapshot:       { enabled: true, className: alibaba-cloud-disk-snapclass }
    storageProfile: { patch: true }     # CDI absent in kind → operator skips silently
  nas:
    enabled: true
    storageClasses:
      - { name: alicloud-nas-performance, storageType: Performance, mountProtocol: nfs }
    storageProfile: { patch: true }
  oss: { enabled: false }
  imageTag: v1.35.3
  auth: { ramToken: v2 }
CR

kubectl wait alicsid/cluster --for=condition=Degraded --timeout=60s
kubectl get alicsid cluster -o json | grep -q 'not controlled by this driver'
[[ -z "$(kubectl -n kube-system get sa alibaba-cloud-csi-sa -o jsonpath='{.metadata.ownerReferences}')" ]]
kubectl -n kube-system delete serviceaccount alibaba-cloud-csi-sa

# ---- wait for reconcile ----------------------------------------------------
echo "==> waiting for reconciliation (Available=False without cloud)"
avail=""
for _ in $(seq 1 30); do
  avail="$(kubectl get alicsid cluster -o jsonpath='{.status.conditions[?(@.type=="Available")].status}' 2>/dev/null || true)"
  if [[ "$avail" == "False" ]] && kubectl -n kube-system get deployment csi-nas-controller >/dev/null 2>&1 && kubectl -n kube-system get daemonset csi-nas-node >/dev/null 2>&1; then break; fi
  sleep 2
done

# ---- assertions ------------------------------------------------------------
fail=0
ok()   { echo "  ✓ $*"; }
bad()  { echo "  ✗ $*"; fail=1; }
have() { kubectl get "$@" >/dev/null 2>&1; }

echo "[assert] CSIDriver objects"
for d in diskplugin.csi.alibabacloud.com nasplugin.csi.alibabacloud.com; do
  have csidriver "$d" && ok "CSIDriver $d" || bad "CSIDriver $d missing"
done

echo "[assert] StorageClasses"
for sc in alicloud-disk-essd alicloud-disk-essd-block alicloud-disk-efficiency alicloud-nas-performance; do
  have storageclass "$sc" && ok "StorageClass $sc" || bad "StorageClass $sc missing"
done
# Block VM class carries the OKV virt-default annotation.
vd="$(kubectl get storageclass alicloud-disk-essd-block -o jsonpath='{.metadata.annotations.storageclass\.kubevirt\.io/is-default-virt-class}' 2>/dev/null || true)"
[[ "$vd" == "true" ]] && ok "essd-block is virt-default" || bad "essd-block missing virt-default annotation"

echo "[assert] controller Deployments + node DaemonSets (kube-system)"
for dep in csi-disk-controller csi-nas-controller; do
  have -n kube-system deployment "$dep" && ok "Deployment $dep" || bad "Deployment $dep missing"
done
for ds in csi-disk-node csi-nas-node; do
  have -n kube-system daemonset "$ds" && ok "DaemonSet $ds" || bad "DaemonSet $ds missing"
done

echo "[assert] shared RBAC"
have -n kube-system serviceaccount alibaba-cloud-csi-sa && ok "ServiceAccount" || bad "ServiceAccount missing"
have clusterrole alibaba-cloud-csi-role && ok "ClusterRole" || bad "ClusterRole missing"

if [[ "$SNAP_OK" == "1" ]]; then
  echo "[assert] VolumeSnapshotClass (disk only — NAS has none by design)"
  have volumesnapshotclass alibaba-cloud-disk-snapclass && ok "VolumeSnapshotClass disk" || bad "VolumeSnapshotClass disk missing"
  have volumesnapshotclass alibaba-cloud-nas-snapclass 2>/dev/null && bad "unexpected NAS VolumeSnapshotClass" || ok "no NAS VolumeSnapshotClass (correct)"
fi

echo "[assert] automatic workload recovery"
old_uid="$(kubectl -n kube-system get deployment csi-disk-controller -o jsonpath='{.metadata.uid}')"
expected_image="$(kubectl -n kube-system get deployment csi-disk-controller -o jsonpath='{.spec.template.spec.containers[0].image}')"
kubectl -n kube-system delete deployment csi-disk-controller --wait=true >/dev/null
new_uid=""
for _ in $(seq 1 30); do
  new_uid="$(kubectl -n kube-system get deployment csi-disk-controller -o jsonpath='{.metadata.uid}' 2>/dev/null || true)"
  [[ -n "$new_uid" && "$new_uid" != "$old_uid" ]] && break
  sleep 2
done
[[ -n "$new_uid" && "$new_uid" != "$old_uid" ]] && ok "deleted Deployment recreated" || bad "Deployment was not recreated"
kubectl -n kube-system set image deployment/csi-disk-controller csi-plugin=invalid.example/test:drift >/dev/null
actual_image=""
for _ in $(seq 1 30); do
  actual_image="$(kubectl -n kube-system get deployment csi-disk-controller -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)"
  [[ "$actual_image" == "$expected_image" ]] && break
  sleep 2
done
[[ "$actual_image" == "$expected_image" ]] && ok "managed image drift repaired" || bad "managed image drift was not repaired"

echo "[assert] CR status"
[[ "$avail" == "False" ]] && ok "Available=False without cloud" || bad "Available=$avail (expected False)"
dr="$(kubectl get alicsid cluster -o jsonpath='{.status.diskDriverReady}' 2>/dev/null || true)"
nr="$(kubectl get alicsid cluster -o jsonpath='{.status.nasDriverReady}' 2>/dev/null || true)"
dr="${dr:-false}" # optional boolean fields serialize false as absent
[[ "$dr" == "false" ]] && ok "diskDriverReady=false" || bad "diskDriverReady=$dr"
nr="${nr:-false}"
[[ "$nr" == "false" ]] && ok "nasDriverReady=false" || bad "nasDriverReady=$nr"

# Only this operator writes the CR status. Repeated pending observations must
# settle instead of writing fresh transition timestamps on every reconcile.
sleep 2
rv1="$(kubectl get alicsid cluster -o jsonpath='{.metadata.resourceVersion}')"
sleep 2
rv2="$(kubectl get alicsid cluster -o jsonpath='{.metadata.resourceVersion}')"
[[ "$rv1" == "$rv2" ]] && ok "pending status writes settle" || bad "pending status keeps changing without a CR change"

if [[ "${KEEP_CLUSTER:-}" != "1" ]]; then
  echo "[assert] replace and clear scheduling fields on both controllers"
  kubectl patch alicsid cluster --type=merge -p '{"spec":{"controller":{"nodeSelector":{"old":"yes"}}}}'
  for backend in disk nas; do
    kubectl -n kube-system wait "deploy/csi-$backend-controller" --for=jsonpath='{.spec.template.spec.nodeSelector.old}'=yes --timeout=60s
  done
  kubectl patch alicsid cluster --type=json -p='[{"op":"replace","path":"/spec/controller/nodeSelector","value":{"new":"yes"}}]'
  for backend in disk nas; do
    kubectl -n kube-system wait "deploy/csi-$backend-controller" --for=jsonpath='{.spec.template.spec.nodeSelector.new}'=yes --timeout=60s
    [[ -z "$(kubectl -n kube-system get "deploy/csi-$backend-controller" -o jsonpath='{.spec.template.spec.nodeSelector.old}')" ]] || bad "stale selector"
  done
  kubectl patch alicsid cluster --type=merge -p '{"spec":{"controller":{"nodeSelector":null}}}'
  for backend in disk nas; do
    for _ in $(seq 1 30); do
      remaining="$(kubectl -n kube-system get "deploy/csi-$backend-controller" -o jsonpath='{.spec.template.spec.nodeSelector.new}')"
      [[ -z "$remaining" ]] && break
      sleep 2
    done
    [[ -z "$remaining" ]] || bad "selector removal failed"
  done
  echo "[assert] class updates and guarded removal"
  kubectl patch alicsid cluster --type=json -p='[{"op":"add","path":"/spec/disk/storageClasses/0/allowVolumeExpansion","value":false}]'
  kubectl wait sc/alicloud-disk-essd --for=jsonpath='{.allowVolumeExpansion}'=false --timeout=60s
  create_claim() {
    kubectl create -f - <<'CLAIM'
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: drain-check
spec:
  storageClassName: alicloud-disk-essd
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
CLAIM
  }
  wait_phase() {
    kubectl wait alicsid/cluster --for="jsonpath={.status.conditions[?(@.type=='Available')].reason}=$1" --timeout=90s
  }
  create_claim
  kubectl patch alicsid cluster --type=merge -p='{"spec":{"disk":{"enabled":false}}}'
  wait_phase Blocked
  have csidriver diskplugin.csi.alibabacloud.com || bad "pending PVC lost driver"
  echo "[assert] deferred deletion and late PVC"
  # Start from an empty finalizer list. Never overwrite another controller's hold.
  deploy=deployment/csi-disk-controller
  rv="$(kubectl -n kube-system get "$deploy" -o jsonpath='{.metadata.resourceVersion}')"
  [[ -z "$(kubectl -n kube-system get "$deploy" -o jsonpath='{.metadata.finalizers[*]}')" ]]
  kubectl -n kube-system patch "$deploy" --type=merge -p "{\"metadata\":{\"resourceVersion\":\"$rv\",\"finalizers\":[\"smoke.example.org/hold\"]}}"
  kubectl delete pvc drain-check --timeout=60s
  wait_phase Draining
  kubectl -n kube-system wait "$deploy" --for=jsonpath='{.metadata.deletionTimestamp}' --timeout=60s
  create_claim
  wait_phase Blocked
  kubectl -n kube-system patch "$deploy" --type=json -p='[
    {"op":"test","path":"/metadata/finalizers/0","value":"smoke.example.org/hold"},
    {"op":"remove","path":"/metadata/finalizers/0"}]'
  kubectl -n kube-system wait "$deploy" --for=delete --timeout=60s
  wait_phase Blocked
  have sc alicloud-disk-essd || bad "late PVC lost class"
  have csidriver diskplugin.csi.alibabacloud.com || bad "late PVC lost registration"
  have deployment csi-nas-controller -n kube-system || bad "NAS controller lost"
  kubectl delete pvc drain-check --timeout=60s
  kubectl wait --for=delete csidriver/diskplugin.csi.alibabacloud.com --timeout=90s
  have csidriver nasplugin.csi.alibabacloud.com || bad "NAS removed with disk"
  kubectl delete alicsid cluster --cascade=background --timeout=90s
  kubectl wait --for=delete csidriver/nasplugin.csi.alibabacloud.com --timeout=60s
  kubectl wait --for=delete clusterrole/alibaba-cloud-csi-role --timeout=60s
fi

echo
if [[ "$fail" == "0" ]]; then
  echo "✅ kind smoke PASSED — operator reconciles all objects + status against a real API server"
else
  echo "❌ kind smoke FAILED — see assertions above"
  echo "--- operator log (tail) ---"; tail -30 "$OPERATOR_LOG"
fi
exit "$fail"
