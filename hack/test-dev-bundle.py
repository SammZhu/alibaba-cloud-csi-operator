"""Exercise the real playbooks using isolated stand-ins for local build tools."""
from pathlib import Path
import os
import subprocess
import sys
import tempfile
import yaml

root = Path(__file__).resolve().parents[1]
csv = next((root / "bundle/manifests").glob("*.clusterserviceversion.yaml"))
source = csv.read_bytes()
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
        shutil.copy(next(Path("bundle/manifests").glob("*.clusterserviceversion.yaml")), home/"packaged")
    elif args[0] == "create":
        print("e"*64)
    elif args[0] == "cp":
        text = (home/"packaged").read_text()
        if os.environ.get("BREAK_CSV"):
            text = text.replace("sha256:"+"a"*64, "sha256:"+"f"*64, 1)
        Path(args[-1]).write_text(text)
''')
        f.chmod(0o700)

    env = dict(os.environ, PATH=tmp+os.pathsep+os.environ["PATH"], TMPDIR=tmp)
    cmd = ["ansible-playbook", "-i", "localhost,", "ansible/dev-images.yml",
           "-e", "dev_registry=registry.test:5000/team", "-e", "dev_tag=dev-test"]
    for bad in (False, True):
        (work/"calls").write_text("")
        result = subprocess.run(cmd, env=dict(env, BREAK_CSV="yes" if bad else ""), cwd=root,
                                capture_output=True, text=True, timeout=140)
        assert (result.returncode == 0) == (not bad), result.stdout[-2000:]+result.stderr[-300:]
        calls = (work/"calls").read_text()
        if bad:
            assert "Require three matching manager pins" in result.stdout and "opm index" not in calls
            assert calls.count("podman push") == 1 and "podman rm" in calls
        else:
            assert calls.count("podman push") == 3 and "-bundle@sha256:"+"b"*64 in calls
            text = (work/"packaged").read_text()
            assert text.count("registry.test:5000/team/alibaba-cloud-csi-operator@sha256:"+"a"*64) == 3
            assert yaml.safe_load(text)["spec"]["relatedImages"][1:] == yaml.safe_load(source)["spec"]["relatedImages"][1:]
        assert csv.read_bytes() == source
    print("Development bundle and post-build mismatch checks passed")
