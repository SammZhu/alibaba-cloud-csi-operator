"""Check a single-version opm index in read-only mode. No registry access."""
import json
from pathlib import Path
import sqlite3
import sys

from olm_policy import check_csv


def verify(path, bundle, operator, name):
    with sqlite3.connect(Path(path).resolve().as_uri()+"?mode=ro&immutable=1", uri=True) as db:
        db.execute("PRAGMA trusted_schema = OFF")
        rows = db.execute("SELECT name, bundlepath, csv FROM operatorbundle LIMIT 2").fetchall()
        channels = db.execute("SELECT package_name, name, head_operatorbundle_name FROM channel LIMIT 2").fetchall()
    if channels != [("alibaba-cloud-csi-operator", "stable", name)] or len(rows) != 1 or rows[0][:2] != (name, bundle):
        raise SystemExit("Catalog channel head or immutable bundle path mismatch")
    csv = json.loads(rows[0][2])
    check_csv(csv)
    spec, meta = csv["spec"], csv["metadata"]
    managers = [c["image"] for d in spec["install"]["spec"]["deployments"]
                for c in d["spec"]["template"]["spec"]["containers"] if c["name"] == "manager"]
    related = [i["image"] for i in spec["relatedImages"] if i["name"] == "manager"]
    if (meta["name"] != name or meta["annotations"]["containerImage"] != operator or
            managers != [operator] or related != [operator]):
        raise SystemExit("Catalog CSV manager mismatch")


if __name__ == "__main__":
    verify(*sys.argv[1:])
