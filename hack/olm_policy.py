"""Check CSI packaging against the reviewed repository RBAC, without a cluster."""
from pathlib import Path
import sys

import yaml

ROOT = Path(__file__).resolve().parents[1]
PACKAGE = "alibaba-cloud-csi-operator"
ACCOUNT = PACKAGE + "-controller-manager"
DRIVER = "alibabacloudcsidrivers.csi.alibabacloud.com"


def require(ok, message):
    if not ok:
        raise ValueError("OLM policy mismatch: " + message)


def role(name):
    return yaml.safe_load((ROOT / "config/rbac" / (name + ".yaml")).read_text())


def check_labels(obj):
    require(not any("aggregate-to-" in key for key in obj["metadata"].get("labels", {}))
            and "aggregationRule" not in obj, "aggregation")


def check_rules(rules):
    for rule in rules:
        for values in rule.values():
            require(isinstance(values, list) and all("*" not in v for v in values), "wildcard")
        require(not set(rule["verbs"]) & {"bind", "escalate", "impersonate", "approve"}, "delegation")
        require(not set(rule.get("resources", [])) & {"secrets", "serviceaccounts/token"}, "credentials")


def check_csv(csv):
    check_labels(csv)
    spec = csv["spec"]
    require(csv["kind"] == "ClusterServiceVersion" and csv["apiVersion"] == "operators.coreos.com/v1alpha1"
            and csv["metadata"]["name"] == PACKAGE + ".v" + spec["version"], "package")
    owned = spec["customresourcedefinitions"]["owned"]
    require([(o["name"], o["kind"], o["version"]) for o in owned] ==
            [(DRIVER, "AlibabaCloudCSIDriver", "v1alpha1")] and not spec.get("apiservicedefinitions")
            and not spec.get("webhookdefinitions"), "owned APIs")
    install = spec["install"]["spec"]
    require(spec["install"]["strategy"] == "deployment" and len(install["deployments"]) == 1
            and install["deployments"][0]["spec"]["template"]["spec"]["serviceAccountName"] == ACCOUNT,
            "controller account")
    for scope, names in (("permissions", ["leader_election_role"]),
                         ("clusterPermissions", ["role", "metrics_auth_role"])):
        expected = []
        for name in names:
            obj = role(name)
            check_labels(obj)
            expected.extend(obj["rules"])
        check_rules(expected)
        require(install[scope] == [dict(serviceAccountName=ACCOUNT, rules=expected)], scope)


def check_bundle(path):
    require(not path.is_symlink(), "linked manifests")
    roles = {}
    for name in ("alibabacloudcsidriver_admin_role", "alibabacloudcsidriver_editor_role",
                 "alibabacloudcsidriver_viewer_role", "metrics_reader_role"):
        obj = role(name)
        check_labels(obj)
        check_rules(obj["rules"])
        roles[PACKAGE + "-" + obj["metadata"]["name"]] = obj["rules"]
    seen = set()
    for file in path.iterdir():
        require(file.is_file() and not file.is_symlink() and file.suffix == ".yaml", "unexpected manifest")
        obj = yaml.safe_load(file.read_text())
        check_labels(obj)
        kind, name = obj["kind"], obj["metadata"]["name"]
        require((kind, name) not in seen, "duplicate resource")
        seen.add((kind, name))
        if kind == "ClusterRole":
            require(obj["apiVersion"] == "rbac.authorization.k8s.io/v1" and
                    roles.pop(name, None) == obj["rules"], "helper role")
        elif kind == "CustomResourceDefinition":
            spec = obj["spec"]
            require(obj["apiVersion"] == "apiextensions.k8s.io/v1" and name == DRIVER
                    and spec["scope"] == "Cluster" and spec["names"]["kind"] == "AlibabaCloudCSIDriver"
                    and spec["names"]["plural"] + "." + spec["group"] == DRIVER
                    and any(v["name"] == "v1alpha1" and v["served"] for v in spec["versions"]), "driver CRD")
        elif kind == "ClusterServiceVersion":
            require(file.name == PACKAGE + ".clusterserviceversion.yaml", "unexpected CSV")
            check_csv(obj)
        else:
            require(kind == "Service" and name == ACCOUNT + "-metrics-service" and obj["apiVersion"] == "v1",
                    "unexpected resource")
    require(not roles and len(seen) == 7, "missing manifests")


if __name__ == "__main__":
    check_bundle(Path(sys.argv[1]) if len(sys.argv) > 1 else ROOT / "bundle/manifests")
    print("CSI OLM permissions and owned API verified")
