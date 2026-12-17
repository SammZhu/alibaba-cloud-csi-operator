"""Exercise the release workflow without a token or publishing anything."""
import os
from pathlib import Path
import subprocess
import tempfile

job = Path(".github/workflows/ci.yaml").read_text().split("\n  sync-deploy-tag:", 1)[1].split("\n  release:", 1)[0]
assert "needs: container-build" in job and "refs/tags/v" in job
assert "ansible/playbooks/propose-component.yml" in job
assert "component=csi" in job and "release_sha=$RELEASE_SHA" in job
assert "git push origin main" not in job
script = job.split("      - name: Open a draft", 1)[1].split("run: |", 1)[1]
with tempfile.TemporaryDirectory() as tmp:
    for tool in ("git", "gh"):
        path = Path(tmp, tool)
        path.write_text('#!/bin/sh\necho "$@" >> calls\nif [ "$1" = diff ]; then exit 1; fi\n')
        path.chmod(0o755)
    env = dict(os.environ, PATH=tmp, TAG="v1.2.3", GITHUB_RUN_ID="1",
               GITHUB_RUN_ATTEMPT="2", GITHUB_SERVER_URL="example",
               GITHUB_REPOSITORY="component", GITHUB_SHA="a"*40)
    subprocess.run(["/bin/bash", "-ec", script], env=env, cwd=tmp, check=True)
    calls = Path(tmp, "calls").read_text().splitlines()
    assert "add ansible/vars/images.yml scripts/build-mirror-tarball.sh custom_manifests/04-csi-catalogsource.yaml" in calls
    assert [x for x in calls if x.startswith("push")] == [
        "push origin HEAD:refs/heads/candidate/csi-v1.2.3-1-2"]
    assert any(x.startswith("pr create --repo SammZhu/alibaba-openshift --base main")
               and "--draft" in x for x in calls)

ci = Path(".github/workflows/ci.yaml").read_text()
for artifact, parameter in [("operator", "release"), ("bundle", "bundle"), ("catalog", "catalog")]:
    assert f"--digestfile=/tmp/{artifact}.digest" in ci
    assert f"needs.container-build.outputs.{artifact}" in job
    assert f"{parameter}_digest=${parameter.upper()}_DIGEST" in job
