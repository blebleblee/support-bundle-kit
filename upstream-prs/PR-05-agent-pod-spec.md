# 5/13 manager: hardened agent pod spec; reliable manager pod lookup

Branch: `upstream/05-agent-pod-spec`, one commit on `upstream/04-node-targeting`.

## Motivation

- The agent runs privileged with a writable host mount and a ServiceAccount token it never needs, and without resource requests, so on a node fully allocated by VMs it may not be scheduled and on SELinux enforcing hosts it may not read the journal.
- The manager found its own pod (the owner of the agent DaemonSet) only by labels. A manager started from a plain manifest or a Job without those labels collected no node data.
- When a Job retried an evicted manager pod, the DaemonSet of the earlier pod was still there (its owner stays as a Failed pod), so the node phase failed with `AlreadyExists`.

## Changes

- `--agent-hardened` (off by default): read-only host mount (recursively where the runtime supports it, Kubernetes 1.30+), SELinux type `spc_t`, `hostPID`, no ServiceAccount token, requests of 64 MiB memory and 64 MiB ephemeral storage and no CPU, a 512 MiB memory limit, and a 2 GiB `emptyDir` as working directory with a matching disk limit.
- The manager pod is found by `POD_NAME` (downward API) first, then by the historical labels, then by the host name. The error names the fix.
- A DaemonSet left by an earlier manager pod of the same run is deleted and created again (bounded wait, stops with the manager).

## Compatibility

Without `--agent-hardened` the agent spec is unchanged. A manager with the historical labels finds its pod as before.

## Tests

6 new tests: the hardened spec and its bounded disk, the three lookup paths, and the replacement of an earlier DaemonSet against a fake API server.
