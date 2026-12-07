# Upstream pull requests

A stacked series of thirteen branches on `rancher/support-bundle-kit` master `6ff65f3f`, in the fork [`blebleblee/support-bundle-kit`](https://github.com/blebleblee/support-bundle-kit). Each branch is one commit on the previous one. Each builds and passes gofmt, `go vet -tags=test`, `go test ./pkg/... ./cmd/... -count=1` and `bash -n` on its own; upstream's lint and `scripts/test` in its build container are listed under [CI](#ci). The series is built by a script from `master`; its end equals `master` except for the fork-only content listed below.

**Upstream defaults are unchanged.** Every new behaviour that changes what is collected, how agents run or how the manager exits is behind a flag that is off by default. Without flags, a Harvester bundle from this series has the same layout and file counts as one from the stock v0.0.92 image (271 YAML files, 181 types, 295 logs, 3 nodes; only the random suffix of the supportconfig archive differed).

| # | Branch | Topic | Opt-in flags | PR text |
|---|---|---|---|---|
| 1 | `upstream/01-simulator` | Simulator loads partial bundles, node logs, core events; free ports. Independent | port flags | [PR-01](PR-01-simulator.md) |
| 2 | `upstream/02-discovery` | Tolerant discovery, paged and streamed lists, integer-safe YAML | `--list-*-timeout`, `--exclude-rancher-credentials` | [PR-02](PR-02-discovery.md) |
| 3 | `upstream/03-pod-logs` | Parallel, bounded pod logs; previous logs only when they exist | `--pod-log-*`, `--skip-unready-node-pods`, `--init-container-logs` | [PR-03](PR-03-pod-logs.md) |
| 4 | `upstream/04-node-targeting` | `NodeErrors` in `/status`; agents only on usable nodes | `--node-targeting` | [PR-04](PR-04-node-targeting.md) |
| 5 | `upstream/05-agent-pod-spec` | Hardened agent spec; manager pod by `POD_NAME`; DaemonSet replacement | `--agent-hardened` | [PR-05](PR-05-agent-pod-spec.md) |
| 6 | `upstream/06-upload-token` | Verified uploads, upload caps, access token; robust agent entry script | `--access-token`, `--node-bundle-max-bytes`, `--node-upload-budget-bytes` | [PR-06](PR-06-upload-token.md) |
| 7 | `upstream/07-packaging` | Streamed zip at about 1x disk; `/bundle` only when complete | | [PR-07](PR-07-packaging.md) |
| 8 | `upstream/08-stop` | Exit codes and self-cleanup on stop | `--strict-exit`, `--self-cleanup` | [PR-08](PR-08-stop.md) |
| 9 | `upstream/09-secret-scan` | `secret-scan.txt` report, never the values | `--secret-scan` | [PR-09](PR-09-secret-scan.md) |
| 10 | `upstream/10-redaction` | Redaction of objects and pod logs | `--redact` | [PR-10](PR-10-redaction.md) |
| 11 | `upstream/11-node-collectors` | `collector-rke2` for any distribution, supportconfig, host redaction, pinned yq | `--node-collectors=auto`, `--collector-mode`, `--node-supportconfig` | [PR-11](PR-11-node-collectors.md) |
| 12 | `upstream/12-standalone` | `hack/collect-standalone.sh`; broken-cluster suite | | [PR-12](PR-12-standalone.md) |
| 13 | `upstream/13-docs-roundtrip` | Bundle to simulator round trip; README and development docs | | [PR-13](PR-13-docs-roundtrip.md) |

**Why stacked.** Most topics change `pkg/manager/manager.go`, `cmd/manager.go` and `docs/manager-options.md`, and the later ones use the earlier ones (redaction uses the streamed lists and the pod-log pipeline; the node collectors use the agent spec and the token; the standalone script turns on all the flags). Open the PRs in order; each can be reviewed as its own diff against the previous branch. PR 1 can be merged on its own at any time.

**How it was cut.** From the fork's `master`, minus the fork-only content, one topic at a time was removed from the top, and every state in between had to pass the gates above. The PR commits are those states in forward order.

**Left out (fork only):** the fork's image references (the series keeps `rancher/support-bundle-kit:master-head`), the `fork-*.yml` workflows, `scripts/version` and the fork's sections of `docs/development.md`, `docs/rancher-ui-extension.md` and the README link to the Rancher UI extension (the extension lives in its own repository), and this directory.

## CI

Upstream's own build image (`Dockerfile`): the `validate` stage (golangci-lint) and, in the `base` stage, `go vet -tags=test ./...` and `scripts/test` (unit and integration tests).

| Branch | Lint issues | `go vet` + `scripts/test` | Skipped tests |
|---|---|---|---|
| `upstream/01-simulator` | 0 | pass | 0 |
| `upstream/02-discovery` | 0 | pass | 0 |
| `upstream/03-pod-logs` | 0 | pass | 0 |
| `upstream/04-node-targeting` | 0 | pass | 0 |
| `upstream/05-agent-pod-spec` | 0 | pass | 0 |
| `upstream/06-upload-token` | 0 | pass | 0 |
| `upstream/07-packaging` | 0 | pass | 0 |
| `upstream/08-stop` | 0 | pass | 0 |
| `upstream/09-secret-scan` | 0 | pass | 0 |
| `upstream/10-redaction` | 0 | pass | 0 |
| `upstream/11-node-collectors` | 0 | pass | 0 |
| `upstream/12-standalone` | 0 | pass | 0 |
| `upstream/13-docs-roundtrip` | 0 | pass | 0 |
| `master` (series end plus fork-only content) | 0 | pass | 0 |

Run on 2026-12-07 with podman on arm64 (linux/arm64 build image). "pass" means `go vet -tags=test ./...` and `scripts/test` exited 0; no test was skipped.
