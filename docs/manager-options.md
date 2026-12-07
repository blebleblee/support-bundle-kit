# Manager options and exclusions

This page describes the manager's opt-in options for collecting from any Kubernetes cluster: what they collect and exclude. **Every option is off by default**: a manager started without them (Harvester's controller, Longhorn, the sample manifest) collects, names and lays out its bundle as before. Each option can be set as a flag or as an environment variable; the flag wins.

## Options

| Flag | Environment variable | Default | Effect |
|---|---|---|---|
| `--secret-scan` | `SUPPORT_BUNDLE_SECRET_SCAN=true` | off | Scans the bundle before packaging and writes `secret-scan.txt`. See [Secret scan](#secret-scan-report-secret-scan). |
| `--exclude-rancher-credentials` | `SUPPORT_BUNDLE_EXCLUDE_RANCHER_CREDENTIALS=true` | off | Also excludes the Rancher and Fleet types that hold credentials. See [Exclusions](#exclusions). |
| `--agent-hardened` | `SUPPORT_BUNDLE_AGENT_HARDENED=true` | off | Read-only host mount, SELinux `spc_t`, no ServiceAccount token, bounded memory and disk for the agents. |
| `--node-targeting` | `SUPPORT_BUNDLE_NODE_TARGETING=true` | off | Runs agents only on nodes that can run them, gives up nodes that fail during the run, and always removes the agents. |
| `--self-cleanup` | `SUPPORT_BUNDLE_SELF_CLEANUP=true` | off | On stop, removes the run's own namespace and cluster RBAC. See [Stopping](#stopping-exit-code-and-self-cleanup). |
| `--strict-exit` | `SUPPORT_BUNDLE_STRICT_EXIT=true` | off | Exit 1 when the run cannot start, 143 when stopped before the bundle is ready. |
| `--pod-log-timeout` | `SUPPORT_BUNDLE_POD_LOG_TIMEOUT` | none | Time limit for the whole pod log phase. Logs collected until then are kept; the number of skipped logs is written to `bundleGenerationError.log`. |
| `--pod-log-stream-timeout` | `SUPPORT_BUNDLE_POD_LOG_STREAM_TIMEOUT` | none | Time limit for one container log. |
| `--pod-log-limit-bytes` | `SUPPORT_BUNDLE_POD_LOG_LIMIT_BYTES` | none | `limitBytes` of each container log request. |
| `--pod-log-tail-lines` | `SUPPORT_BUNDLE_POD_LOG_TAIL_LINES` | none | `tailLines` of each container log request, so a capped log keeps recent data. |
| `--skip-unready-node-pods` | `SUPPORT_BUNDLE_SKIP_UNREADY_NODE_PODS=true` | off | Skips the logs of pods on nodes that are not Ready (their kubelet would only time out); each is listed in `bundleGenerationError.log`. If nodes cannot be listed, no pod is skipped. |
| `--init-container-logs` | `SUPPORT_BUNDLE_INIT_CONTAINER_LOGS=true` | off | Also collects init container logs. |
| `--list-request-timeout` | `SUPPORT_BUNDLE_LIST_REQUEST_TIMEOUT` | none | Time limit for one list request (one page) of the cluster collection. |
| `--list-resource-timeout` | `SUPPORT_BUNDLE_LIST_RESOURCE_TIMEOUT` | none | Time limit for all pages of one resource type. A list that hits either limit is recorded as incomplete in `bundleGenerationError.log` and collection moves on. |
| `--node-bundle-max-bytes` | `SUPPORT_BUNDLE_NODE_BUNDLE_MAX_BYTES` | 0 = unlimited | Largest accepted node bundle upload. A bigger upload is cut off, removed, and answered with `413`. |
| `--node-upload-budget-bytes` | `SUPPORT_BUNDLE_NODE_UPLOAD_BUDGET_BYTES` | 0 = unlimited | Largest total of all accepted node bundles (a re-upload of a node replaces its earlier size). An upload beyond it is answered with `507` and recorded in `bundleGenerationError.log` and `NodeErrors`. |
| `--access-token` | `SUPPORT_BUNDLE_ACCESS_TOKEN` | empty | Per-run token. **Set it with the environment variable**: a flag value is visible in the node's process list (`ps`). Collectors run with the variable removed from their environment. When set, `/status`, `/bundle` and `POST /nodes/{name}` require it as the `token` query parameter or the `X-Support-Bundle-Token` header (constant-time compare), and answer `401` otherwise. A rejected upload writes nothing. `/status` needs it too: it reveals the bundle name, phase, file name, size and finding count. The token is passed to the agent DaemonSet, which sends it as a header on upload. When the manager reads the variable from a Secret (`valueFrom.secretKeyRef` in its own pod), the agents read the same Secret, so the token is not written into the DaemonSet spec; the literal value is used without such a Secret, when containers of the pod name different Secrets, or when `--access-token` is given on the command line. When empty, the endpoints are open as before. |
| (none) | `POD_NAME` | empty | The manager's own pod name; set it from the downward API (`fieldRef: metadata.name`). The manager owns the agent DaemonSet through its pod and finds it by this name first, then by the labels `app=support-bundle-manager` and `rancher/supportbundle=<bundle name>`, then by the host name. Without any of them no node data is collected (reported in `NodeErrors`). |
| (none) | `POD_NAMESPACE` | the ServiceAccount namespace | The namespace the manager runs in (downward API). The agent DaemonSet and the state are created there. |


Other behaviour of the HTTP endpoints:

- `/status` returns `BundleName` next to `Phase`, `Progress`, `FileName` and `FileSize`, so a client can check it is talking to its own run.
- `/status` has `NodeErrors`, a list of short messages about node data missing from the bundle: the manager pod or the agent pods could not be found or created (with the DaemonSet's `FailedCreate` reason, e.g. a Pod Security violation), nodes whose agent was not scheduled or timed out, rejected uploads. It is omitted when empty, so older clients see the same JSON; at most 20 entries, the full list is in `bundleGenerationError.log`. A bundle can be complete (`Progress` 100) and still have `NodeErrors`: show them to the user.
- `POST /nodes/{name}` writes the upload to a temporary file and renames it into place only after it was verified as a zip. A rejected or failed upload (`400`, `413`, `507`) leaves no file and never replaces a node bundle accepted earlier.
- `/bundle` answers `404` until packaging has finished and the bundle is a regular file. Before, it could return `200` with a broken body while the bundle was still being built.
- Packaging writes the zip in the manager itself and deletes each collected file as soon as it is in the archive, so it needs about one bundle's worth of disk, not two (`zip -r` kept every source until the end). Files already compressed (node zips, `.gz`, `.txz`) are stored, not compressed again.
- `POST /nodes/{name}` rejects names that are not valid node names (`400`), and, once the agent pods are known, nodes that have no agent pod in this run (`403`). Nothing is written for a rejected upload.
- With `--strict-exit`, when the options are invalid or the API cannot be reached, the manager exits with status 1 instead of idling, so the Job or pod shows the failure. Nothing has been started at that point (no HTTP server, no agents). Once collection has started, the manager idles after an error, so the bundle stays downloadable and a restarted pod does not crash-loop.

## Exclusions

Core `secrets` are never collected, in addition to anything passed with `--exclude-resources`.

With `--exclude-rancher-credentials` these are excluded as well:

| Group | Resource | Why |
|---|---|---|
| `management.cattle.io` | `tokens`, `clusterregistrationtokens`, `samltokens`, `authconfigs`, `userattributes`, `preferences`, `oidcclients` | Rancher API and registration tokens; auth provider configs (inline LDAP service account passwords, OAuth client secrets, SAML keys in older versions); per-user identities and group memberships, user preferences, and OIDC provider clients |
| `fleet.cattle.io` | `contents`, `clusterregistrationtokens` | rendered manifests, often containing Secrets; agent registration tokens |
| `ext.cattle.io` | `tokens`, `kubeconfigs`, `cloudcredentials`, `passwordchangerequests` | Rancher tokens, kubeconfigs, cloud credentials and password change requests. `cloudcredentials` is excluded defensively: an exclusion of a resource the cluster does not serve has no effect. |

The list was checked against the `management.cattle.io`, `fleet.cattle.io`, `ext.cattle.io`, `provisioning.cattle.io`, `rke.cattle.io` and `rke-machine-config.cattle.io` resources of Rancher 2.16. The other kinds keep their secrets in Secrets or hold only references. Clients that must also run against older manager images, which do not have the flag, should pass the types with `--exclude-resources`.

### Events

`events.k8s.io/v1` events are the same objects as core `v1` events, read through a second API, and both are collected. To keep only the core copy, which has every field the other view has plus `count`, `firstTimestamp`, `lastTimestamp` and `source`, pass `--exclude-resources=events.events.k8s.io`. Bundles with both copies load: the simulator loads the core copy and skips `events.k8s.io` for every namespace that has a core events file.

## Discovery

- Every resource type is listed in pages of 500 objects (`limit`/`continue`), and each page is written to the YAML file before the next is read, so the manager's memory is bounded by a page instead of the largest resource type. The files are byte-identical to an unpaginated listing, so older simulators load them unchanged.
- If a continue token expires while paging (`410 Gone`), that resource is listed again from the start once. A second expiry, or another error after the first page, keeps the objects already written and is recorded in `bundleGenerationError.log` as an incomplete list.
- With `--list-request-timeout` and `--list-resource-timeout`, an API that never answers (an aggregated API whose backend hangs) is recorded as incomplete and the collection moves on instead of waiting for the Job deadline.

- API discovery runs once per collection run, not once per namespace.
- A partially failing discovery (for example an unavailable `metrics.k8s.io` APIService) is tolerated. The remaining groups are collected, and the failure is logged once in `bundleGenerationError.log`.
- Resources that do not support `list` (`tokenreviews`, `subjectaccessreviews`, `selfsubject*reviews`, `localsubjectaccessreviews`, `bindings`, ...) are skipped instead of producing errors.

## Pod logs

- Init container logs are collected with `--init-container-logs`.
- Previous logs are collected for containers that have restarted and still have a terminated previous instance (`lastState.terminated`). If the kubelet has already removed that instance, the miss is not reported as an error.
- Log errors (an unreachable kubelet, a removed container) are written to `bundleGenerationError.log` as plain messages; the `BUG:` prefix is kept only for internal errors.
- Logs are fetched by 4 workers. `--pod-log-limit-bytes`, `--pod-log-tail-lines`, `--pod-log-stream-timeout` and `--pod-log-timeout` bound each log and the whole phase, so a hanging kubelet cannot stall the collection.
- With `--skip-unready-node-pods`, pods on nodes that are not Ready are skipped.

### Known limitations

- **Log size cap:** the kubelet applies `limitBytes` from the start of the selected lines. When the newest `--pod-log-tail-lines` lines are larger than `--pod-log-limit-bytes`, the end of the log is cut off.
- **Read-only host mount** (`--agent-hardened`): the host mount is recursively read-only only where the runtime supports it (Kubernetes 1.30+ with a recent containerd). Elsewhere, mounts below `/` on the host (e.g. `/var`) stay writable in the agent. The collectors do not write to the host, except supportconfig.

## Secret scan report (`--secret-scan`)

A credential can end up in a bundle in many places (an object field, a log line, a ConfigMap value, a node file). With `--secret-scan`, before packaging the manager scans every text file of the bundle, including the files inside the node zips, for well-known credential shapes:

| Kind | Shape |
|---|---|
| `pem-private-key` | `-----BEGIN ... PRIVATE KEY-----` |
| `jwt` | three base64url parts whose header decodes to JSON with `alg` (ServiceAccount tokens included) |
| `github-token` | `ghp_`/`gho_`/`ghu_`/`ghs_`/`ghr_` tokens and `github_pat_` |
| `aws-access-key-id` | `AKIA`/`ASIA` + 16 characters (the documented `...EXAMPLE` key is ignored) |
| `slack-token` | `xox?-` tokens and Slack webhook URLs |
| `rancher-api-token` | `token-xxxxx:<secret>` and kubeconfig tokens `kubeconfig-u-xxxxx:<secret>` |
| `authorization-bearer` | `Authorization: Bearer <20+ characters>` |
| `aws-secret-access-key` | `aws_secret_access_key` / `AWS_SECRET_ACCESS_KEY` / `secretAccessKey` followed by a 40 character key |
| `url-password` | `scheme://user:pass@` where `pass` is not masked |
| `url-token` | the token of `/v3/import/<token>` and `/elemental/registration/<token>` URLs, and `sig`, `signature`, `X-Amz-Signature`, `X-Amz-Credential`, `X-Amz-Security-Token`, `token` or `access_token` query parameters (8 or more characters, not masked) |
| `kubeconfig-credential` | `client-key-data:` and `token:` values, in node files only |
| `credential-key-value` | `password`, `passwd`, `pwd`, `secret`, `token` or `api_key`/`api-key` followed by `=` or `:` and a value of 8 or more characters. Not reported: masked values (`***`, `<redacted>`, `[REDACTED]`, any value containing `***` or `redacted`, for every kind), `${...}`, `$(...)`, placeholders such as `changeme` or `<your-password>`, object names and references, paths, URLs and plain words. |

- Files are never modified. The result is `secret-scan.txt` at the bundle root, one line per finding: `file:line`, the kind and `length=<n>`, the length of the matched value. No part of the value, and no hash of it, is written. Entries inside node zips are shown as `nodes/<node>.zip!<path>`.
- `/status` reports the number of findings as `SecretScanFindings`, so a client can warn before the bundle is downloaded. It is omitted when there are none, and without the scan.
- Binary and compressed files are skipped. The scan is bounded: 3 minutes, 256 MiB per file and 8 GiB in total; the report header says how many files were skipped or not reached.
- supportconfig archives (`scc_*.txz`) are compressed, so they are neither redacted nor scanned. The report lists each one as `# not scanned: supportconfig archive <path>`.
- A finding means the value should be checked before the bundle is shared; it does not stop packaging.

## Node collection (agent)

By default the agent DaemonSet has the same spec as before: an agent on every node matching the node selector, which runs one collector chosen by the node's OS ID (`SUPPORT_BUNDLE_COLLECTOR`, else `collector-<os-id>`, with the SLES and SLE Micro IDs mapped to `collector-sle-micro-rancher`). The manager waits for the bundles of the Ready nodes with an available network; the others are listed in `NodeErrors`. If some agent pods are still not scheduled after 5 minutes, the collection continues with the nodes that have one. With `SUPPORT_BUNDLE_COLLECTOR=longhorn`, `collector-longhorn` writes the same files as before.

### `--agent-hardened`

- The host is mounted **read-only** (recursively, where supported).
- SELinux type `spc_t`, `hostPID`, and no ServiceAccount token (`automountServiceAccountToken: false`): the agents only talk to the manager.
- **Footprint:** requests 64Mi of memory and 64Mi of ephemeral storage, nothing for CPU (a node fully allocated by VMs must still run it); memory is limited to 512Mi. It works in an `emptyDir` capped at 2Gi; its ephemeral-storage limit is that plus 512Mi, above which the kubelet evicts it and the node is reported.

### `--node-targeting`

- **Which nodes:** when the node phase starts, the manager lists the nodes matching the node selector (with `kubernetes.io/os=linux` added unless an OS is given) and runs an agent only on those that are Ready, have no `DiskPressure`, `PIDPressure` or `NetworkUnavailable` (nodes with `MemoryPressure` are collected: the kubelet still admits the agent, which is Burstable), and have no taint the agent does not tolerate (cordoned nodes that are Ready are collected). A required node affinity names them, so no agent pod is ever placed on a dead node, where it would never terminate. Every other node is listed in `NodeErrors` with the reason.
- **Nodes failing during the run:** every 20 seconds the manager checks the nodes it still waits for. A node that stops being Ready or is deleted, or whose agent pod fails, is evicted, disappears or cannot start (image pull, crash loop), is given up after two checks in a row and listed in `NodeErrors`; the run does not wait for the node timeout. A bundle such a node uploads later is still kept.
- **No pods at all:** if the agent DaemonSet has no pod after 30 seconds and its events show `FailedCreate` (for example a namespace enforcing the `baseline` or `restricted` Pod Security level rejects `hostPID` and the `hostPath` mount), the node phase stops with that reason in `NodeErrors`.
- The agent DaemonSet is always deleted at the end of the node phase, also after an error.

## Namespaces

The manager always collects its built-in `DefaultNamespaces` (`default`, `kube-system`, `cattle-system`), plus everything passed with `--namespaces`.

## Stopping: exit code and self-cleanup

The manager waits for a stop signal (SIGTERM or SIGINT) after the run and exits `0`, as before.

With `--strict-exit` the exit code says whether the bundle was ready:

- **Bundle ready** (phase `done` reached before the signal): it exits `0`. This is the normal end, when the pod is deleted after the download or the Job's deadline expires.
- **Bundle not ready** (stopped during collection, e.g. a node drain or an eviction): it exits `143`, so a Job counts the pod as failed and retries it (within its `backoffLimit`) instead of completing without a bundle. A run whose required phase failed also exits `143` when stopped. The signal is handled at once, also in the middle of a phase or while waiting for node bundles: the manager does not finish the phase first, so it exits (and cleans up) inside the grace period instead of being killed.

**Self-cleanup (`--self-cleanup`).** For a client that creates a namespace and cluster RBAC per run: when it stops, the manager removes the objects of its own run, best effort, within at most 4 seconds and one second less than its pod's `terminationGracePeriodSeconds`, in this order: its own namespace, then the ClusterRoleBinding and the ClusterRole named like its pod's `spec.serviceAccountName`. The ClusterRole goes last because it is what allows the other deletions. It does so only when all of these hold:

- the namespace carries `support-bundle-extension.cattle.io/managed=true` and `rancher/supportbundle=<this bundle>` (set by the client that created it);
- the manager is not in Harvester mode, and the namespace is not a system namespace (`cattle-system`, `kube-system`, `default`, `harvester-system`, ...);
- the bundle was ready, or the Job's `activeDeadlineSeconds` expired (its `DeadlineExceeded` condition, or less than the pod's grace period left before the deadline). A pod stopped mid-run for another reason leaves everything in place for the Job's retry.

`404 Not Found` and `403 Forbidden` count as done; a `403` is logged. The client's ClusterRole needs `delete` on exactly these three names (`resourceNames`).
