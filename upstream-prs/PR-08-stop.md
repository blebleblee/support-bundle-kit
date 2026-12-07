# 8/13 manager: opt-in exit codes and self-cleanup on stop

Branch: `upstream/08-stop`, one commit on `upstream/07-packaging`.

## Motivation

The manager always exits 0 and idles after any error, so a Job that runs it cannot tell a finished bundle from a run that never started or was stopped half-way (node drain, eviction). A client that creates a namespace and cluster RBAC per run has to clean them up from outside, which fails when the client is gone.

## Changes

- The signal context exists before the first phase, so a stop during any phase is seen at once.
- `--strict-exit` (off by default): exit 1 when the run cannot start (bad options, no API access; nothing has been started then), 143 when stopped before the bundle is ready, so the Job counts the pod as failed and retries it.
- `--self-cleanup` (off by default): when stopped, the manager deletes its own namespace and cluster RBAC, but only a namespace carrying the run's labels, never a system or shared namespace, within the pod's grace period; forbidden and not-found count as done.

## Compatibility

Without the flags the manager serves the bundle until it is stopped and exits 0, as before.

## Tests

11 new tests: exit codes, a stop during a phase, init failure with and without `--strict-exit`, the self-cleanup guards (unlabelled and protected namespaces, deadline, forbidden), its timeout against the grace period, and the node wait ending on a signal.
