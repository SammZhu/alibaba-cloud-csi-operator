# Release process

Cutting a new operator release, e.g. `v0.1.16`. The maintainer only **bumps the
version and tags** — CI builds the release image and pins the bundle to it. The
bundle CSV is hand-maintained (it does not round-trip through `make bundle`, which
reflows the whole file and dupes `relatedImages`), so CI re-pins the operator
image digest with a surgical helper rather than regenerating.

Prerequisite for tagging: push access to `main`. CI holds the quay push
credentials — you do **not** build or push images locally.

## 0. Pre-flight

Install PyYAML and ansible-core for the [offline permissions checks](docs/OPERATIONS.md#olm-permissions).
CI inspects the local bundle with `ansible/verify-bundle.yml` before the release
bundle push and rechecks the embedded CSV in the index before catalog push.
Run the unit suite from a clean checkout. Use a disposable kind cluster for
the lifecycle smoke test. If API types change, regenerate and copy the CRD
into bundle/manifests before reviewing the diff.

```sh
python3 hack/olm_policy.py
python3 hack/test-dev-bundle.py
go vet ./...
go test ./api/... ./cmd/... ./internal/...
make test-kind-smoke
```

## 1. Prepare the release

For v0.1.16 update Makefile VERSION (without v), config/manager/kustomization.yaml
newTag, Dockerfile version, CSV name and spec.version, README and CHANGELOG.
Keep the plugin imageTag at v1.35.3. The Quay bundle replaces v0.1.15.
Before a separate community submission verify the published predecessor in
each target catalog. If v0.1.14 is still the head, submit v0.1.15 first or
adjust the community copy of the upgrade graph before validation.
Check the upgrade graph for every release. Keep the SDK base CSV placeholder.
The source tag still contains the previous digest until CI pins the published bundle.

## 2. Publish from reviewed main

After the release PR and main CI pass, run from a clean main checkout. Use a
new version only. Never move a published tag.

```sh
git pull --ff-only origin main
TAG=v$(awk '/^VERSION / {print $3; exit}' Makefile)
git tag "$TAG" HEAD && git push origin "refs/tags/$TAG"
```

Tag CI builds the operator, checks the container and uses the registry digest
to pin all three manager references before publishing the bundle and catalog.
The catalog is built from the pushed bundle digest. Before catalog push
`ansible/verify-index.yml` inspects the local opm SQLite database, checks the
single stable head, bundle digest and three manager references. A mismatch
stops publication of the catalog. Inspect earlier pushes before retrying,
and never overwrite a released version. Exercise failures offline with
`python3 hack/test-dev-bundle.py`. CI commits the digest back to main with [skip ci]. The platform proposal
uses the tagged source commit. Run CI manually on the digest commit to verify
the published CSV. OperatorHub submission is separate.

## 3. Verify

```sh
git pull --ff-only origin main
TAG=v$(awk '/^VERSION / {print $3; exit}' Makefile)
for suffix in "" -bundle -catalog; do
  oc image info --filter-by-os=linux/amd64 "quay.io/samzhu/alibaba-cloud-csi-operator${suffix}:$TAG" -o json | jq -er .digest
done
grep 'containerImage:' bundle/manifests/*.clusterserviceversion.yaml
gh workflow run ci.yaml --ref main
```

Compare the first digest with containerImage, the Deployment image and the
manager relatedImage. Check the Actions run for the pinned commit and the
candidate PR in alibaba-openshift.

## 4. Publish to OperatorHub (community-operators-prod)

Optional, per release. The OpenShift embedded OperatorHub "Community" tab is
sourced from [`redhat-openshift-ecosystem/community-operators-prod`](https://github.com/redhat-openshift-ecosystem/community-operators-prod)
— a classic bundle-per-version layout (`operators/<name>/<version>/…` + an
operator-level `ci.yaml`). Assemble the submission tree from the committed bundle
(after § 3, so it's digest-pinned):

```sh
hack/build-community-submission.sh                 # VERSION from Makefile
#   -> dist/community-operators/operators/alibaba-cloud-csi-operator/{ci.yaml,<ver>/}
# or set FORK to your local fork path and write into its operators directory:
hack/build-community-submission.sh 0.1.16 "$FORK/operators"
```

It copies `bundle/{manifests,metadata,tests}`, rewrites `bundle.Dockerfile` to
relative `COPY`, writes `ci.yaml` (`updateGraph: replaces-mode` + reviewers), and
runs `operator-sdk bundle validate`. It **refuses to run** if the operator image
isn't digest-pinned.

Then, in a fork of `community-operators-prod`, DCO-sign and PR:

```sh
git add operators/alibaba-cloud-csi-operator
git commit -s -m "operator alibaba-cloud-csi-operator (0.1.16)"
git push && gh pr create --repo redhat-openshift-ecosystem/community-operators-prod
```

The community pipeline validates + a reviewer/bot approves (like the CAPA upstream
PR). First submission = new operator dir; updates = add a new `<version>/` dir.
The **author cannot self-`/lgtm`** (Prow) — a repo maintainer approves.

### Update graph — `replaces` vs `skips` (CSV `spec`)

A new version added to the `stable` channel must connect to its predecessor or the
predecessor **dangles** (`check_dangling_bundles`, a channel-graph check that
**ignores** the OCP range). How you connect depends on the OCP range:

- **First submission**: no `replaces` (no predecessor).
- **Same/narrower OCP range as the predecessor**: add
  `spec.replaces: alibaba-cloud-csi-operator.v<prev>`.
- **WIDER OCP range than the predecessor** (e.g. predecessor caps at 4.20, you
  want 4.22): **use `spec.skips: [alibaba-cloud-csi-operator.v<prev>]`, NOT
  `replaces`** — and set `com.redhat.openshift.versions` to the *disjoint* new
  range (e.g. `v4.21-v4.22`). `replaces` triggers `check_replaces_availability`,
  which requires the replaced bundle to exist in **every** OCP catalog the new
  bundle targets — impossible when the (immutable) predecessor's range is
  narrower. `skips` connects the channel graph without that per-catalog
  requirement. (The truly general answer for per-OCP graphs is **FBC**; the
  pipeline warns to migrate. `skips` is the classic-format workaround.)

`v0.1.9` is the worked example: OCP `v4.21-v4.22`, `spec.skips: [...v0.1.8]`, no
`replaces`.

## Manual pin (rarely needed)

`make bundle-pin-operator VERSION=x.y.z` resolves the pushed `:vx.y.z` image's
digest and re-pins the committed bundle locally. CI does this automatically on a
tag; run it by hand only to repair a bundle out of band.

## Why the bundle isn't regenerated in CI

The CI catalog build builds the bundle image **from the committed dir**
(`make bundle-build bundle-push`), not by regenerating with `make bundle`.
Regenerating reflows the CSV and, with `--use-image-digests`, merges
`relatedImages` into duplicate entries — so the committed bundle is the SSOT, kept
digest-pinned by CI's re-pin step.

## Platform release review

The full OpenShift installation selects both companion images and source commits
in [the platform lock](https://github.com/SammZhu/alibaba-openshift/blob/main/ansible/vars/images.yml).
Use the [combination guide](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/PLATFORM-VERSIONS.md)
before updating an existing installation. An independent tag does not promote a platform pair.

After a stable vX.Y.Z image build, CI uses the installation project's
`propose-component.yml` to open a draft against alibaba-openshift. Land that
playbook first. The optional ANSIBLE_REPO_TOKEN needs contents and pull requests
write there. Without it, use the manual candidate instructions in the guide.
Review both public and Apsara pins, retain any required downstream changes,
and record live acceptance before merging. Rebase and retest overlapping
proposals. Run `python3 hack/test-platform-release.py` at this repository root
to exercise the push and draft commands with local stand-ins.

When reviewing a platform candidate, compare the optional
`custom_manifests/04-csi-catalogsource.yaml` reference with the catalog digest
in `ansible/vars/images.yml`. The draft stages both files and the mirror script.
The installer must support this pin before the next tagged release.
