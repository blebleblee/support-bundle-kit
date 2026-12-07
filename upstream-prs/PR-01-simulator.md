# 1/13 simulator: load partial bundles, node logs and core events; free ports

Branch: `upstream/01-simulator`, one commit on `rancher/support-bundle-kit` master `6ff65f3f`. Independent of the other twelve: no manager or agent code.

## Motivation

The simulator is how a support engineer reads a bundle with `kubectl`. Several real bundles did not load, or lost debugging data:

- bundles without a `nodes/` directory, or with a missing `yamls/` subtree, aborted the load;
- one object the apiserver rejected, or a kind it could not map, stopped the whole load;
- custom resources were applied before their CRD was established and failed; CRDs whose list-map keys had lost `default: ""` were rejected (cert-manager's `imagePullSecrets`);
- `kubectl logs` on the node pods did not find log files whose names had been sanitised, and ignored `--tail`, `--since` and `--limit-bytes`;
- core `v1` Events lost `reportingComponent`, counts and first/last timestamps, and `events.k8s.io` duplicates doubled the event list.

The simulator also bound 6443, 2379, 2380 and 10250 unconditionally, so it could not start on a laptop running Rancher Desktop, k3d or kind (all of which hold 6443), and its tests had to run with `-p 1`.

## Changes

- `objects`: missing directories are not errors; unmappable objects and failed cleanups are recorded as failed objects and the load continues; CRDs are waited for until `Established`, and a CRD that is still rejected is loaded with a permissive schema so its custom resources load; list-map keys without a default or `required` get the zero value as default.
- Events: core Events keep their legacy fields and get `reportingComponent` and an event time only where validation needs them; they are preferred over `events.k8s.io` duplicates.
- `kubelet`, `objects/node_log_names.go`: node log containers map back to the files in `nodes/<node>.zip`, including sanitised names. The kubelet applies `sinceSeconds`/`sinceTime`, `tailLines`, `timestamps` and `limitBytes` to stored logs the way a real kubelet does, streaming (only the tail lines are buffered).
- New `ports` package and flags `--apiserver-port`, `--etcd-port`, `--etcd-peer-port`, `--kubelet-port`. `-1` (the default) is the port saved in `sim-home/ports.json` by the last run, else the well-known port if it is free, else any free port; `0` is any free port; a number fixes it. Availability is checked by dialling and by binding the wildcard address, because on macOS a `127.0.0.1` bind succeeds while another process listens on `*:6443`.
- The kubeconfig, the service-account issuer and the apiserver's default kubelet port follow the chosen ports, and Node objects point `status.daemonEndpoints.kubeletEndpoint.Port` at the simulated kubelet, so `kubectl logs` works on any port.
- `scripts/test`: the comment on `-p 1` (the tests no longer conflict on ports); a quick start note on ports.

## Compatibility

No change to the bundle format. With the default flags and the well-known ports free, the simulator listens where it did before. A restarted simulator keeps its ports, since etcd stores its peer URL in its data directory. Bundles that loaded before load the same way.

## Tests

43 new tests: `ports` (distinct free ports, reuse of saved ports, a held port is avoided, a wildcard listener counts as busy), `objects` (missing dirs, classification, CRD establishment and relaxed schemas, list-map key defaults, events, cleanup failures, nodes pointing at the simulated kubelet), `kubelet` (stored log filters, previous logs, sanitised node-log names). All simulator tests pass in parallel, also while Rancher Desktop holds 6443 and 10250.
