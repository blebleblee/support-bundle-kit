# 3/13 manager: bounded, parallel pod log collection

Branch: `upstream/03-pod-logs`, one commit on `upstream/02-discovery`.

## Motivation

Pod logs were fetched one at a time without any bound. A kubelet that accepted the connection and then hung stalled the whole run; one noisy container could fill the manager's disk. Previous logs were requested for every restarted container, also when the kubelet had already removed the old instance, and every such request ended up as a `BUG:` line in the error log. A namespace that could not be listed ended the log phase for all the remaining namespaces.

## Changes

- Logs are fetched by 4 workers (`PodLogWorkers`).
- Opt-in bounds, all off by default: `--pod-log-limit-bytes` and `--pod-log-tail-lines` (one log, as `limitBytes`/`tailLines` of the request), `--pod-log-stream-timeout` (one log), `--pod-log-timeout` (the whole phase; logs collected until then are kept and the number of skipped logs is recorded).
- `--skip-unready-node-pods`: pods on nodes that are not Ready are skipped and listed in `bundleGenerationError.log`.
- `--init-container-logs`: init container logs too.
- Previous logs are requested only for containers with a terminated previous instance; a previous log that is gone is not an error. Unscheduled pods are skipped (they have no logs). A namespace whose pods cannot be listed is recorded and the others continue. Previous instances are read from the listed pod status instead of one GET per container.

## Compatibility

Without the flags every log is collected whole, as before, into the same files. The only default changes are parallel fetching and fewer failing previous-log requests.

## Tests

7 new tests: request options with and without caps, init containers, previous logs only for terminated instances, unready and unscheduled pods, the phase deadline keeping collected logs, and the worker pool actually running in parallel.
