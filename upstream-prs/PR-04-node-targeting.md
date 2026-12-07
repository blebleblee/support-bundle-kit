# 4/13 manager: node targeting and NodeErrors

Branch: `upstream/04-node-targeting`, one commit on `upstream/03-pod-logs`.

## Motivation

The node phase waited for an agent on every node, including dead ones: the run waited for a node that would never answer, and nothing told the user which nodes were missing from the bundle. When the DaemonSet could not create pods at all (a namespace enforcing Pod Security `baseline`), the run waited for the full timeout and produced a bundle without nodes and without saying why. Any client could upload a bundle for any name.

## Changes

- The node phase moves to `nodes.go`. In every mode, missing node data is reported: `/status` gets `NodeErrors` (short messages, at most 20, omitted when empty so existing clients see the same JSON) and `bundleGenerationError.log` gets the full list. Reported: the manager pod not found, the DaemonSet's `FailedCreate` reason when it has no pods after 30 seconds, nodes whose agent is not scheduled after 5 minutes (the collection continues with the others), nodes that time out.
- `--node-targeting` (off by default): the agents get a required node affinity to the nodes that are Ready and not under disk or PID pressure and whose taints they tolerate, on Linux nodes unless the node selector names an OS. Nodes that turn bad during the run (not Ready, deleted, agent evicted or crash-looping) are given up after two checks. The agent DaemonSet is removed also after an error.
- `POST /nodes/{name}` rejects names that are not DNS-1123 node names (`400`) and, once the agent pods are known, nodes without an agent pod in this run (`403`).
- `AgentDaemonSet.buildDaemonSet` is split out of `Create`, so the spec can be tested; the default spec is unchanged (a test compares it with the previous one).

## Compatibility

Without `--node-targeting` the agents run on the same nodes as before and the DaemonSet spec is unchanged. The new `NodeErrors` field is omitted when empty. A Harvester cluster with healthy nodes sees no difference.

## Tests

20 new tests: the unchanged default DaemonSet, node selection and affinity, giving up bad nodes before the timeout, an early upload not ending the phase, `FailedCreate` messages, unscheduled agents, NodeErrors in `/status` and in the bundle, the cap, and the JSON without NodeErrors.
