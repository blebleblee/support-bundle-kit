# 12/13 standalone: collect a bundle with only kubectl

Branch: `upstream/12-standalone`, one commit on `upstream/11-node-collectors`.

## Motivation

When Rancher cannot reach a cluster (agent disconnected, Rancher down, a cluster Rancher never managed), there is no safe way to collect a bundle with only `kubectl`. The sample manifest runs the manager with broad rights in a shared namespace and leaves it behind.

## Changes

- `hack/collect-standalone.sh` (bash 3.2+, `kubectl`, `curl`): a namespace per run with Pod Security `privileged` labels; RBAC generated from `kubectl api-resources` (no Secrets, no `nodes/proxy`, no exec/attach/port-forward, `get`/`list` only, the credential types of `--exclude-rancher-credentials` left out); a random access token in a Secret; the manager as a Job placed only on Linux nodes that are Ready and not under disk or PID pressure, and a clear stop when no node qualifies; status through `kubectl proxy`; download with the token in a header; cleanup on every exit, including the run's pods stuck on dead nodes. It turns on the options of the earlier PRs.
- `deploy/standalone/standalone.yaml`: the template, also usable with plain `kubectl apply`.
- `scripts/test-broken-cluster`: on a **disposable** cluster (it refuses to run without `SBK_BROKEN_CLUSTER_OK=1`), adds a not-Ready and a DiskPressure fake node, cordons or taints the real nodes, collects, and checks that every real node is collected, the bad nodes are reported, no pod lands on a fake node and nothing is left behind. It reverts the cluster on exit.

The default image is `rancher/support-bundle-kit:master-head`; `--image` selects another.

## Tests

16 new tests: the script against a fake `kubectl` (end to end, the generated RBAC without credential types, placement decoded into a `batchv1.Job`, the stop without a usable node, the service-proxy fallback, Pod Security labels), the static manifest, and the manager finding its pod and creating the agent DaemonSet in that setup. `scripts/test-broken-cluster` passed all scenarios on a single-node k3s.
