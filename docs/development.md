# Development instructions

## Building the Binaries and Container Images

### 1. Do You Need to Compile?
- **Using Prebuilt Images:** If you just want to run the manager on your Kubernetes cluster, you **do not** need to compile anything. The deployment manifests default to the upstream `rancher/support-bundle-kit:master-head`, which does not contain this fork's changes; builds of this fork are published to `ghcr.io/blebleblee/support-bundle-kit` (see [Images](#images)). The standalone manifest and `hack/collect-standalone.sh` use `ghcr.io/blebleblee/support-bundle-kit:v1.1.1-dev.24-442b20fe@sha256:6715755d31a377fa5336dcc2acb27d70cdac2cc17768f33eb70df87dc2df4ad0`.
- **Using Custom Changes:** If you have made changes to the collector scripts or Go source code and want to deploy them to a cluster, you need to compile the binaries and build the container image.
- **Using the Simulator:** To run the `simulator` CLI tool locally, you can compile the Go binary for your machine.

---

### 2. Building the CLI Binary Locally

Prerequisites: Go 1.22+ installed.

```bash
# Build binary directly for your local OS and architecture:
go build -o bin/support-bundle-kit main.go

# Or run the multi-arch build script (outputs to ./bin/):
./scripts/build
```

You can then run the CLI:
```bash
./bin/support-bundle-kit --help
./bin/support-bundle-kit simulator --bundle-path /path/to/supportbundle.zip
```

---

### 3. Building and Packaging the Container Image

To build the container image containing the manager, node agent runner, and all OS/RKE2 collectors:

```bash
# Step 1: Compile binaries
./scripts/build

# Step 2: Build container image with your desired tag
docker build -f package/Dockerfile -t <your-registry>/support-bundle-kit:<tag> .

# Step 3: Push to your container registry accessible by your cluster
docker push <your-registry>/support-bundle-kit:<tag>
```

Then pass it to the standalone script with `hack/collect-standalone.sh --image <your-registry>/support-bundle-kit:<tag>`.

---

## Testing

### Unit tests

```bash
go build ./... && go vet ./pkg/...
go test ./pkg/... -count=1
```

The simulator tests start etcd, the apiserver and the kubelet on free ports, so the packages run in parallel and do not need 6443, 2379, 2380 or 10250 to be free. CI runs them this way.

The script tests in `pkg/manager/scripts_test.go` run the node collectors and the agent entry point against a fake host tree with stubbed `chroot`, `journalctl` and `ps`. They need `bash`, `zip`, `curl` and, for the config-redaction tests, `yq` v4 (the tests that need `yq` are skipped without it). Check script syntax with `bash -n hack/<script>`.

### Simulator round trip

`pkg/manager/simroundtrip_test.go` (build tag `simroundtrip`) proves that a bundle produced by the manager loads in the simulator and is useful for debugging Rancher:

1. It writes a synthetic source bundle that looks like a Rancher management cluster. It has Rancher, Fleet and CAPI CRDs, pods with logs and restarts, events (one with a real `eventTime: null`), node zips, and planted fake credentials.
2. It starts simulator A on that bundle.
3. It runs the manager's cluster phase against simulator A's API server. It collects once normally and once with a broken aggregated APIService registered, to prove partial discovery is tolerated.
4. It copies the node zips into the generated bundle, then loads that bundle into simulator B.
5. It checks simulator B with `kubectl`:
   - namespaces, nodes and pods, including pod status;
   - current, previous and init-container logs, and node logs (`kernel-1`, `networkmanager`, ...);
   - Rancher custom resources and failed objects;
   - ConfigMap values, the core RBAC API group, large integers and event fields (`count`, first/last timestamps, `source`);
   - that none of the planted credentials appear anywhere in the bundle.

Run it from the repository root. Each simulator is started with free ports (`--apiserver-port 0` etc.) and is reached through its generated kubeconfig, so a local cluster on 6443 does not get in the way:

```bash
go build -o bin/support-bundle-kit .
SIM_RT_DIR=/some/empty/dir go test -tags simroundtrip ./pkg/manager/ \
    -run TestSimRoundTrip -count=1 -v -timeout 30m
```

Or `scripts/test-roundtrip [dir]`, which builds the binary and runs the same test (it uses a temporary directory when none is given). It is not part of `scripts/test`, because it takes a few minutes and needs `kubectl`.

| Variable | Meaning |
|---|---|
| `SIM_RT_DIR` | Work directory for the source and generated bundles and the simulator homes (required; the test is skipped without it) |
| `SIM_RT_BIN` | Simulator binary (default `<repo>/bin/support-bundle-kit`) |
| `SIM_RT_KUBECTL` | `kubectl` binary (default: `kubectl` from `PATH`) |

`TestCollectClusterBundle` runs only the manager's cluster phase against any reachable API server, and writes the bundle to `SIM_RT_OUT`:

```bash
SIM_RT_KUBECONFIG=<kubeconfig> SIM_RT_OUT=<dir> go test -tags simroundtrip \
    ./pkg/manager/ -run TestCollectClusterBundle -count=1 -v
```

### Broken-cluster suite

`scripts/test-broken-cluster` runs the standalone collection against a **disposable** cluster that it
breaks on purpose, and checks that a bundle still comes out and that nothing is left behind. It
changes the cluster (fake nodes, cordon, taints) and reverts it on exit, so it refuses to run unless
`SBK_BROKEN_CLUSTER_OK=1` is set. Never point it at a cluster you care about.

```bash
SBK_BROKEN_CLUSTER_OK=1 scripts/test-broken-cluster --context <disposable-context> \
    [--image <collector image>] [dead-nodes] [cordoned] [tainted]
```

| Scenario | What it does | Checks |
|---|---|---|
| `dead-nodes` | Adds a fake node that is not Ready and one under DiskPressure (with capacity, so the scheduler would consider them) | Collection succeeds, every real node is collected, both fake nodes are reported in `bundleGenerationError.log`, no collector pod is placed on a fake node |
| `cordoned` | Cordons every real node | Collection succeeds and every node is collected |
| `tainted` | Adds a `NoSchedule` taint to every real node | Collection succeeds and every node is collected |

After each scenario it checks that the run namespace and the cluster RBAC are gone. Without
scenario arguments it runs all three. Logs and bundles are kept in a temporary directory when a
check fails. A single-node Rancher Desktop or k3d cluster is enough.

---

## Vendor Dependencies and Patching

The support-bundle-kit simulator patches a few upstream Kubernetes files in the vendor directory. The patch is stored in `patches/simulator.patch`.

After changing Go dependencies, run `go mod vendor` followed by `make simulator-vendor-patch`, then commit the patched vendor files. Renovate does this automatically by running `go generate ./...` after `go mod vendor` (see `vendor_patch.go`); the simulator code generators in `generate.go` require `go generate -tags codegen ./...`. If an upstream change makes a patch hunk incompatible, the target fails and asks for the patch to be refreshed.

To refresh the patch, start from the output of `go mod vendor`, make the simulator changes described below, and regenerate `patches/simulator.patch` from the vendor diff. Run `make simulator-vendor-check` to verify that the committed vendor directory contains the patch. The `ci` target runs this check before building and testing.

The patch contains the following changes required by the `simulator` functionality:

## creationTimestamp support
To ensure that the `creationTimestamp` is honored from the exported objects we have disabled the validation on `creationTimestamp` the following changes have been made:

* `k8s.io/apimachinery/pkg/api/validation/objectmeta.go`
```go
	allErrs = append(allErrs, ValidateImmutableField(newMeta.GetName(), oldMeta.GetName(), fldPath.Child("name"))...)
	allErrs = append(allErrs, ValidateImmutableField(newMeta.GetNamespace(), oldMeta.GetNamespace(), fldPath.Child("namespace"))...)
	allErrs = append(allErrs, ValidateImmutableField(newMeta.GetUID(), oldMeta.GetUID(), fldPath.Child("uid"))...)
	//Disabled to ensure the objectMeta from support bundle is honored while importing the object
	//allErrs = append(allErrs, ValidateImmutableField(newMeta.GetCreationTimestamp(), oldMeta.GetCreationTimestamp(), fldPath.Child("creationTimestamp"))...)
	allErrs = append(allErrs, ValidateImmutableField(newMeta.GetDeletionTimestamp(), oldMeta.GetDeletionTimestamp(), fldPath.Child("deletionTimestamp"))...)
	allErrs = append(allErrs, ValidateImmutableField(newMeta.GetDeletionGracePeriodSeconds(), oldMeta.GetDeletionGracePeriodSeconds(), fldPath.Child("deletionGracePeriodSeconds"))...)
	allErrs = append(allErrs, ValidateImmutableField(newMeta.GetClusterName(), oldMeta.GetClusterName(), fldPath.Child("clusterName"))...)

	allErrs = append(allErrs, v1validation.ValidateLabels(newMeta.GetLabels(), fldPath.Child("labels"))...)
	allErrs = append(allErrs, ValidateAnnotations(newMeta.GetAnnotations(), fldPath.Child("annotations"))...)
	allErrs = append(allErrs, ValidateOwnerReferences(newMeta.GetOwnerReferences(), fldPath.Child("ownerReferences"))...)
	allErrs = append(allErrs, v1validation.ValidateManagedFields(newMeta.GetManagedFields(), fldPath.Child("managedFields"))...)
```

* `k8s.io/apiserver/pkg/registry/rest/meta.go`
```go
// FillObjectMetaSystemFields populates fields that are managed by the system on ObjectMeta.
// we need to honor the creation timestamp in the bundle so we need to ensure
// the creation timestamp is only set if it is not already present on the object
func FillObjectMetaSystemFields(meta metav1.Object) {
	if meta.GetCreationTimestamp().String() == "" {
		meta.SetCreationTimestamp(metav1.Now())
	}
	meta.SetUID(uuid.NewUUID())
	meta.SetSelfLink("")
}
```

* k8s.io/apiserver/pkg/registry/rest/meta.go
```go
// WipeObjectMetaSystemFields erases fields that are managed by the system on ObjectMeta.
func WipeObjectMetaSystemFields(meta metav1.Object) {
	//meta.SetCreationTimestamp(metav1.Time{})
	meta.SetUID("")
	meta.SetDeletionTimestamp(nil)
	meta.SetDeletionGracePeriodSeconds(nil)
	meta.SetSelfLink("")
}
```
## virtual kubelet log support
The `support-bundle-kit simulator` runs a minimal virtual-kubelet to support log streaming from the support bundle.

`kubectl logs` options work on the stored logs (pkg/simulator/kubelet/logfilter.go): `--previous` (`<container>.log.1`; for node logs the first rotation, `kernel` -> `kernel-1`), `--since` and `--since-time` (on the RFC3339 timestamp the collector stores at the start of each line; continuation lines without one follow their entry), `--tail` (including `--tail=0`), `--limit-bytes`, and `--timestamps` (without it the stored timestamp is stripped). `--follow` returns after the stored log, since a bundle is a snapshot.
The simulator listens on localhost, to ensure kubectl and other cli tooling works natively, 
the routes in the apiserver have been patched to update NodeAddress to localhost.
The change needs to be performed in method `func LogLocation`

* `k8s.io/kubernetes/pkg/registry/core/pod/strategy.go`

```go
	nodeInfo, err := connInfo.GetConnectionInfo(ctx, nodeName)
	if err != nil {
		return nil, nil, err
	}

	//patch to allow the node to point to localhost to ensure virtual kubelet can return logs
	nodeInfo.Hostname = "localhost"

	params := url.Values{}
```

## Versioning

`scripts/version` (sourced by `scripts/build` and `scripts/package`) sets:

| | Clean tree, HEAD tagged `vX.Y.Z` | Otherwise |
|---|---|---|
| `VERSION` (binary, `support-bundle-kit --version`) | `vX.Y.Z` | `v<next patch>-dev.<commits since the last vX.Y.Z tag>+<sha>`, e.g. `v1.1.3-dev.42+99831bd2`; `.dirty` is appended for uncommitted changes |
| `TAG` (image tag) | `vX.Y.Z` | the same with `+` replaced by `-` (`v1.1.3-dev.42-99831bd2`), since Docker tags cannot contain `+` |

The patch number is bumped for development builds so they sort after the release they are based on (`v1.1.2 < v1.1.3-dev.42 < v1.1.3`). Without any tag the base is `v0.0.1`. In CI the tag is taken from `DRONE_TAG` or, in GitHub Actions, from `GITHUB_REF_NAME` when `GITHUB_REF_TYPE=tag`. The commit count needs the full history: check out with `fetch-depth: 0`. `VERSION` and `TAG` can be overridden from the environment.

## Fork CI

The fork adds its own workflows next to upstream's (`fork-*.yml`). Upstream's publishing workflows (`master.yml`, `tag.yml`, `renovate-vault.yml`) need Rancher's secrets and are disabled in the fork.

| Workflow | Trigger | What it does |
|---|---|---|
| `fork-ci.yml` | every push and pull request | `go build ./...`, `go vet` (also with `-tags simroundtrip`), `go test ./pkg/... -count=1`, `bash -n` and `shellcheck -S error` on the scripts |
| `fork-roundtrip.yml` | push to `master`, manual dispatch | `scripts/test-roundtrip` (bundle → simulator round trip; installs `kubectl`) |
| `fork-image.yml` | tag `v*`, manual dispatch | `scripts/build`, then a `linux/amd64` + `linux/arm64` image pushed to `ghcr.io/blebleblee/support-bundle-kit:<TAG>`; the job summary prints the digest to pin |

## Images

`fork-image.yml` publishes to the GitHub Container Registry with the workflow's own token (no secrets to set up). Run it from the Actions tab (**Run workflow**) for a development build, or push a tag (`git tag v1.2.0 && git push <remote> v1.2.0`) for a release. Pin images by digest.
