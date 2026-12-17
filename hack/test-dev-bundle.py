"""Exercise the real playbooks using isolated stand-ins for local build tools."""
from pathlib import Path
import os
import subprocess
import sys
import tempfile
from copy import deepcopy

from olm_policy import check_bundle, check_csv
import yaml

root = Path(__file__).resolve().parents[1]
csv = next((root / "bundle/manifests").glob("*.clusterserviceversion.yaml"))
source = csv.read_bytes()
check_bundle(csv.parent)
for case in ("role", "owner", "aggregation", "account", "wildcard", "scc"):
    obj = deepcopy(yaml.safe_load(source))
    spec = obj["spec"]
    grant = spec["install"]["spec"]["clusterPermissions"][0]
    if case == "owner":
        spec["customresourcedefinitions"]["owned"] *= 2
    elif case == "aggregation":
        obj["metadata"]["labels"] = {"rbac.authorization.k8s.io/aggregate-to-admin": "true"}
    elif case == "account":
        grant["serviceAccountName"] = "different"
    elif case == "scc":
        next(r for r in grant["rules"] if "securitycontextconstraints" in r["resources"]).pop("resourceNames")
    else:
        grant["rules"].append(dict(apiGroups=[""], resources=["secrets"], verbs=["*" if case=="wildcard" else "get"]))
    try:
        check_csv(obj)
    except ValueError:
        continue
    raise AssertionError(case)

with tempfile.TemporaryDirectory() as tmp:
    work = Path(tmp)
    for tool in ("podman", "operator-sdk", "opm"):
        f = work / tool
        f.write_text("#!" + sys.executable + "\n" + r'''
import os, sys, shutil
from pathlib import Path
tool = Path(sys.argv[0]).name
args = sys.argv[1:]
home = Path(__file__).parent
with (home/"calls").open("a") as out:
    print(tool, *args, file=out)
if tool == "podman":
    if args[0] == "push":
        name = Path(args[1].split("=", 1)[1])
        name.write_text("sha256:" + dict(operator="a",bundle="b",catalog="c")[name.name]*64)
    elif args[0] == "build" and "bundle.Dockerfile" in args:
        shutil.copytree("bundle/manifests", home/"built", dirs_exist_ok=True)
        shutil.copy(next(Path("bundle/manifests").glob("*.clusterserviceversion.yaml")), home/"packaged")
    elif args[0] == "create":
        print("e"*64)
    elif args[0] == "cp" and args[1].endswith("/database/index.db"):
        import sqlite3,json,yaml
        csv = yaml.safe_load((home/"packaged").read_text())
        name = csv["metadata"]["name"]
        with sqlite3.connect(args[-1]) as db:
            db.execute("CREATE TABLE operatorbundle(name, bundlepath, csv)")
            db.execute("CREATE TABLE channel(package_name, name, head_operatorbundle_name)")
            db.execute("INSERT INTO channel VALUES(?,?,?)",("alibaba-cloud-csi-operator","stable",name))
            if os.environ.get("BREAK_INDEX") == "operator":
                csv["spec"]["relatedImages"][0]["image"]="wrong"
                csv["metadata"]["annotations"]["containerImage"]="wrong"
            if os.environ.get("BREAK_INDEX") == "grant":
                csv["spec"]["install"]["spec"]["clusterPermissions"][0]["serviceAccountName"]="other"
            bundle = (home/"ref").read_text() if os.environ.get("BREAK_INDEX") != "bundle" else "wrong"
            db.execute("INSERT INTO operatorbundle VALUES(?,?,?)",(name,bundle,json.dumps(csv)))
    elif args[0] == "cp":
        text = (home/"packaged").read_text()
        if os.environ.get("BREAK_CSV"):
            text = text.replace("sha256:"+"a"*64, "sha256:"+"f"*64, 1)
        assert args[1].endswith(":/manifests")
        dest = Path(args[-1])
        shutil.copytree(home/"built", dest)
        next(dest.glob("*.clusterserviceversion.yaml")).write_text(text)
        if os.environ.get("BREAK_INDEX") == "helper":
            helper = next(dest.glob("*admin-role*"))
            helper.write_text(helper.read_text().replace("- deletecollection", "- '*'"))
        if os.environ.get("BREAK_INDEX") == "scope":
            crd = next(dest.glob("csi.alibabacloud.com*"))
            crd.write_text(crd.read_text().replace("scope: Cluster", "scope: Namespaced"))
if tool == "opm":
    (home/"ref").write_text(args[args.index("--bundles")+1])
''')
        f.chmod(0o700)

    env = dict(os.environ, PATH=tmp+os.pathsep+os.environ["PATH"], TMPDIR=tmp)
    cmd = ["ansible-playbook", "-i", "localhost,", "ansible/dev-images.yml",
           "-e", "dev_registry=registry.test:5000/team", "-e", "dev_tag=dev-test"]
    for bad in ("", "csv", "operator", "bundle", "grant", "helper", "scope"):
        (work/"calls").write_text("")
        result = subprocess.run(cmd, env=dict(env, BREAK_CSV="yes" if bad=="csv" else "", BREAK_INDEX=bad), cwd=root,
                                capture_output=True, text=True, timeout=140)
        assert (result.returncode == 0) == (not bad), result.stdout[-2000:]+result.stderr[-300:]
        calls = (work/"calls").read_text()
        if bad in ("helper","scope","grant"):
            assert "OLM policy mismatch" in result.stdout
            assert calls.count("podman push") == (2 if bad == "grant" else 1)
            assert "podman rm" in calls
        elif bad in ("bundle", "operator"):
            assert "Catalog " in result.stdout and "mismatch" in result.stdout, result.stdout[-2000:]
            assert calls.count("podman push") == 2
        elif bad:
            assert "Require three matching manager pins" in result.stdout and "opm index" not in calls
            assert calls.count("podman push") == 1 and "podman rm" in calls
        else:
            assert calls.count("podman push") == 3 and "-bundle@sha256:"+"b"*64 in calls
            text = (work/"packaged").read_text()
            assert text.count("registry.test:5000/team/alibaba-cloud-csi-operator@sha256:"+"a"*64) == 3
            assert yaml.safe_load(text)["spec"]["relatedImages"][1:] == yaml.safe_load(source)["spec"]["relatedImages"][1:]
        assert csv.read_bytes() == source
    print("Development bundle and post-build mismatch checks passed")
