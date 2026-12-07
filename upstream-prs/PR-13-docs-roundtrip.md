# 13/13 docs, test: bundle to simulator round trip

Branch: `upstream/13-docs-roundtrip`, one commit on `upstream/12-standalone`.

## Changes

- `pkg/manager/simroundtrip_test.go` (build tag `simroundtrip`) and `scripts/test-roundtrip`: a synthetic Rancher-like bundle (Rancher, Fleet and CAPI CRDs, pods with logs and restarts, events, node zips, planted fake credentials) is loaded into a simulator; the manager's cluster phase runs against it (also with a broken aggregated APIService); the result is loaded into a second simulator and checked with `kubectl` (objects, pod status, current, previous and init logs, node logs, custom resources, events) and for the planted credentials. It drives code from all earlier PRs, so it comes last. `initClientsForConfig` lets the cluster phase run against the simulator's kubeconfig.
- `README.md`: what the manager and the agent collect, how to collect a bundle, the simulator's port flags.
- `docs/development.md`: unit tests, the round trip and the broken-cluster suite.

## Tests

`scripts/test-roundtrip` passes (needs `kubectl`; a few minutes).
