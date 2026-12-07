# 6/13 manager, agent: safe node uploads and an optional access token

Branch: `upstream/06-upload-token`, one commit on `upstream/05-agent-pod-spec`.

## Motivation

- The HTTP API is open to anything that can reach the pod: anyone could read the status, download the bundle or upload a node bundle.
- An upload was written straight to `nodes/<node>.zip`: a failed or rejected upload left a corrupt file or replaced a good one, and there was no size limit.
- The agent entry script ran with `errexit` as PID 1: a failing step (an unreachable manager, a missing tool) crash-looped the pod, the upload had no bounded retry and did not fail on HTTP errors, and SIGTERM was ignored, so every agent ended as `Error` after the grace period when the DaemonSet was removed.

## Changes

- `--access-token` / `SUPPORT_BUNDLE_ACCESS_TOKEN` (empty by default): `/status`, `/bundle` and `POST /nodes/{name}` require it as the `X-Support-Bundle-Token` header or the `token` query parameter (constant-time compare). The agents get it from the same Secret as the manager when the manager reads it from one, else as a value; collectors run without it in their environment. Without a token the endpoints stay open, as before.
- Uploads go to a temporary file and are renamed into place only after they were verified as a zip. `--node-bundle-max-bytes` and `--node-upload-budget-bytes` (unlimited by default) cap one upload (`413`) and all of them (`507`).
- `/status` carries `BundleName`, so a client can check it talks to its own run. A download interrupted by the client is logged, not answered with a second header.
- `hack/support-bundle-collector.sh`: a failing step never ends the agent; the upload is retried a bounded number of times with `--fail`, the token goes in a 0600 header file; SIGTERM stops the collector and exits 0.
- The build image installs `zip` for the entry script tests.

## Compatibility

Without a token the API is unchanged, so Harvester's controller keeps working. The agent collects the same files and uploads them the same way; it only no longer crash-loops or ends as `Error`.

## Tests

27 new tests: the entry script against a fake host and manager (upload and cleanup, failed upload, unreachable manager, SIGTERM while idle and while collecting, token header, collectors not seeing the token), token checks on every endpoint, the agent token from the manager's Secret, upload validation, the budget, duplicate and concurrent uploads, oversized and invalid uploads keeping the earlier bundle, a silent agent timing out alone.
