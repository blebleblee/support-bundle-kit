# Manager options, exclusions and redaction

This page describes the manager's opt-in options for collecting from any Kubernetes cluster, such as with the standalone script (`hack/collect-standalone.sh`): what they collect, exclude and mask. **Every option is off by default**: a manager started without them (Harvester's controller, Longhorn, the sample manifest) collects, names and lays out its bundle as before. Each option can be set as a flag or as an environment variable; the flag wins. The standalone manifest turns on all of them except `--self-cleanup`.

## Options

| Flag | Environment variable | Default | Effect |
|---|---|---|---|
| `--redact` | `SUPPORT_BUNDLE_REDACT=true` | off | Masks credentials in collected objects, container logs and (through the agents) node files. See [Redaction](#redaction-of-collected-objects-redact). |
| `--secret-scan` | `SUPPORT_BUNDLE_SECRET_SCAN=true` | off | Scans the bundle before packaging and writes `secret-scan.txt`. See [Secret scan](#secret-scan-report-secret-scan). |
| `--exclude-rancher-credentials` | `SUPPORT_BUNDLE_EXCLUDE_RANCHER_CREDENTIALS=true` | off | Also excludes the Rancher and Fleet types that hold credentials. See [Exclusions](#exclusions). |
| `--node-collectors` | `SUPPORT_BUNDLE_NODE_COLLECTORS` | empty | `auto` selects the node collectors by what the node runs instead of by its OS ID. See [Node collection](#node-collection-agent). |
| `--collector-mode` | `SUPPORT_BUNDLE_COLLECTOR_MODE` | empty | `harvester` or `light`, passed to the agents. Only used with `--node-collectors=auto`, where empty means `light`. |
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
| `--node-supportconfig` | `SUPPORT_BUNDLE_NODE_SUPPORTCONFIG=true` | off | Runs SUSE `supportconfig` on the nodes (on Harvester nodes through `collector-harvester`). See [supportconfig](#supportconfig-opt-in) below. |
| `--access-token` | `SUPPORT_BUNDLE_ACCESS_TOKEN` | empty | Per-run token. **Set it with the environment variable**: a flag value is visible in the node's process list (`ps`). Collectors and supportconfig run with the variable removed from their environment. When set, `/status`, `/bundle` and `POST /nodes/{name}` require it as the `token` query parameter or the `X-Support-Bundle-Token` header (constant-time compare), and answer `401` otherwise. A rejected upload writes nothing. `/status` needs it too: it reveals the bundle name, phase, file name, size and finding count. The token is passed to the agent DaemonSet, which sends it as a header on upload. When the manager reads the variable from a Secret (`valueFrom.secretKeyRef` in its own pod, as the standalone manifest does), the agents read the same Secret, so the token is not written into the DaemonSet spec; the literal value is used without such a Secret, when containers of the pod name different Secrets, or when `--access-token` is given on the command line. When empty, the endpoints are open as before. |
| (none) | `POD_NAME` | empty | The manager's own pod name; set it from the downward API (`fieldRef: metadata.name`). The manager owns the agent DaemonSet through its pod and finds it by this name first, then by the labels `app=support-bundle-manager` and `rancher/supportbundle=<bundle name>`, then by the host name. Without any of them no node data is collected (reported in `NodeErrors`). |
| (none) | `POD_NAMESPACE` | the ServiceAccount namespace | The namespace the manager runs in (downward API). The agent DaemonSet and the state are created there. |

Unknown values of `--collector-mode` and `--node-collectors` are rejected at start.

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

The list was checked against the `management.cattle.io`, `fleet.cattle.io`, `ext.cattle.io`, `provisioning.cattle.io`, `rke.cattle.io` and `rke-machine-config.cattle.io` resources of Rancher 2.16. The other kinds keep their secrets in Secrets or hold only references; inline credential fields they may have are masked with `--redact`. The same list is in `hack/collect-standalone.sh` (`EXCLUDED`, left out of the generated RBAC); a test keeps them equal. Clients that must also run against older manager images, which do not have the flag, should pass the types with `--exclude-resources`.

### Events

`events.k8s.io/v1` events are the same objects as core `v1` events, read through a second API, and both are collected. To keep only the core copy, which has every field the other view has plus `count`, `firstTimestamp`, `lastTimestamp` and `source`, pass `--exclude-resources=events.events.k8s.io` (the standalone manifest does). Bundles with both copies load: the simulator loads the core copy and skips `events.k8s.io` for every namespace that has a core events file.

## Discovery

- Every resource type is listed in pages of 500 objects (`limit`/`continue`), and each page is written to the YAML file before the next is read, so the manager's memory is bounded by a page instead of the largest resource type. The files are byte-identical to an unpaginated listing, so older simulators load them unchanged.
- If a continue token expires while paging (`410 Gone`), that resource is listed again from the start once. A second expiry, or another error after the first page, keeps the objects already written and is recorded in `bundleGenerationError.log` as an incomplete list.
- With `--list-request-timeout` and `--list-resource-timeout` (the standalone manifest uses 60 seconds and 5 minutes), an API that never answers (an aggregated API whose backend hangs) is recorded as incomplete and the collection moves on instead of waiting for the Job deadline.

- API discovery runs once per collection run, not once per namespace.
- A partially failing discovery (for example an unavailable `metrics.k8s.io` APIService) is tolerated. The remaining groups are collected, and the failure is logged once in `bundleGenerationError.log`.
- Resources that do not support `list` (`tokenreviews`, `subjectaccessreviews`, `selfsubject*reviews`, `localsubjectaccessreviews`, `bindings`, ...) are skipped instead of producing errors.

## Pod logs

- Init container logs are collected with `--init-container-logs`.
- Previous logs are collected for containers that have restarted and still have a terminated previous instance (`lastState.terminated`). If the kubelet has already removed that instance, the miss is not reported as an error.
- Log errors (an unreachable kubelet, a removed container) are written to `bundleGenerationError.log` as plain messages; the `BUG:` prefix is kept only for internal errors.
- Logs are fetched by 4 workers. `--pod-log-limit-bytes`, `--pod-log-tail-lines`, `--pod-log-stream-timeout` and `--pod-log-timeout` bound each log and the whole phase (the standalone manifest uses 100 MiB, 500,000 lines, 2 minutes and 20 minutes), so a hanging kubelet cannot stall the collection.
- With `--skip-unready-node-pods`, pods on nodes that are not Ready are skipped.
- With `--redact`, logs are masked line by line while they are written, with the same line masks as free text in objects (see [Free text](#free-text-commands-configmap-data-logs)). Memory stays bounded by one line (1 MiB; longer lines are masked in pieces, cut at a blank, `,`, `;`, `&` or a closing quote so a `key=value` near the cut is masked whole; a cut never splits a PEM marker, and a private key that one piece opens is masked in the next pieces up to its END marker). Without it, logs are copied as they are.

### Known limitations

- **Log size cap:** the kubelet applies `limitBytes` from the start of the selected lines. When the newest `--pod-log-tail-lines` lines are larger than `--pod-log-limit-bytes`, the end of the log is cut off.
- **Read-only host mount** (`--agent-hardened`): the host mount is recursively read-only only where the runtime supports it (Kubernetes 1.30+ with a recent containerd). Elsewhere, mounts below `/` on the host (e.g. `/var`) stay writable in the agent. The collectors do not write to the host, except supportconfig.

## Redaction of collected objects (`--redact`)

With `--redact`, every collected object goes through these steps before it is written:

1. **Credential-named fields:** string values whose key ends (case-insensitively, ignoring `-`, `_` and `.`) in `password`, `passwd`, `pwd`, `token`, `secret`, `secretKey`, `secretAccessKey`, `accessKey`, `privateKey`, `apiKey`, `credential`, `credentials`, `passphrase`, `accountKey`, `encryptionKey`, `connectionString`, `cloudConfig`, `cloudInit`, `htpasswd`, `dockerconfigjson`, `dockercfg`, `clientKeyData`, `userData`, `userDataBase64`, `additionalManifest`, `kubeconfigContent`, `kubeconfig`, `sshKey`, `rootPass`, `authEncodedJson` or `cloudProviderConfig`, or that end in `_PASS`/`-pass`, are replaced with `***`. Keys containing `password`, `passwd` or `passphrase` anywhere match too, unless they end in a setting-like suffix (`passwordPolicy`, `passwordMinLength`, `...TTL`, `...File`, `...Path`, `...Enabled`, ...). This applies at any depth, in maps and lists, except inside `labels`.
   - Keys that only name or reference a secret are kept: keys ending in `name`, `ref`, `namespace`, `names` or `refs`, e.g. `secretName`, `tokenSecretRef`, `credentialsNamespace`.
   - For keys ending in `secret`, `credential`, `kubeconfig`, `cloudConfig` or `cloudProviderConfig`, a value that looks like a reference is kept: a Kubernetes object name (optionally `namespace:name` or `namespace/name`) or a file path, e.g. `credentialSecret: cattle-global-data:cc-abcde`, `kubeConfigSecret: my-cluster-kubeconfig`, `--kubeconfig=/etc/rancher/rke2/rke2.yaml`. Anything else, including random-looking strings, is masked.
   - Empty values and non-string values (e.g. `automountServiceAccountToken: true`) are kept.
   - **Environment variables:** in any `{name, value}` entry (container `env`), the value is masked when the name is credential-like, e.g. `AWS_SECRET_ACCESS_KEY`.
   - **Command lines:** in `args` and `command` lists, `--<credential-flag>=value` and the item following a bare `--<credential-flag>` are masked, as are the values of credential keys in `--set`/`--set-string`/`--set-file`/`--set-json`/`--set-literal` pairs (`auth.password=***`; other values such as `global.systemDefaultRegistry=` or `replicas=3` are kept, with URL credentials masked), e.g. in helm-controller Job args. Flags that name a Secret (`--dynamic-serving-ca-secret-name=serving-ca`, `...-secret-ref`) are references and are kept.
   - **Not credentials:** booleans (`true`, `false`, `yes`, `no`, `on`, `off`) and numbers of up to 3 digits are kept under any key (`management.cattle.io/no-default-sa-token: "true"`). The NodeDriver/KontainerDriver annotations `passwordFields`, `privateCredentialFields`, `publicCredentialFields`, `optionalCredentialFields`, `file-to-field-aliases` and `ui-field-hints` list field names, not values, and are kept as they are.
   - **URLs:** credentials embedded in any string value (`scheme://user:pass@host`) become `scheme://***:***@host`.
   - **Free text:** every string value, line by line, goes through the free-text masks below. This covers shell commands in `command`/`args` (`sh -c "export AWS_SECRET_ACCESS_KEY=..."`), ConfigMap `data` and other multi-line values (`password: x` in an embedded `application.yaml`, a `token:` in an embedded kubeconfig), and annotations.
2. **Payload fields:** fields of these kinds can embed credentials and are removed or masked:
   - `helm.cattle.io` HelmChart `spec.valuesContent` and `spec.set`, and HelmChartConfig `spec.valuesContent`;
   - `fleet.cattle.io` Bundle `spec.resources`;
   - `fleet.cattle.io` BundleDeployment `spec.options.helm.values` and `spec.stagedOptions.helm.values`;
   - `catalog.cattle.io` App `spec.values` and `spec.chart.values` (removed), and `spec.info.notes` (replaced with `***`: chart notes often print generated passwords in prose);
   - `fleet.cattle.io` Bundle `spec.helm.values` and `spec.targets[].helm.values`, and HelmOp `spec.helm.values`.
3. **`kubectl.kubernetes.io/last-applied-configuration`:** the annotation is parsed and redacted with the same rules. If it cannot be parsed, it is replaced with `***`.
   - Wrangler's `objectset.rio.cattle.io/applied` annotation (gzip + base64 of the applied objects) is replaced with `***`, and so is any other annotation value that is gzip + base64 encoded, since its content cannot be inspected.
4. **Secrets:** if Secrets are collected despite the default exclusion (for example with a custom collector module), the existing filter still drops the known sensitive data keys, such as the `plan` of Rancher machine-plan Secrets.

The bundle format is otherwise unchanged. Null and empty values are still written as `"null"` for the simulator. Empty label, annotation and `data` values (e.g. `node-role.kubernetes.io/control-plane: ""`) are kept, and so are large integers, the core API group `""` in RBAC rules and escaped quotes. CustomResourceDefinitions keep `""` values as they are: a schema's `default: ""` (cert-manager's `imagePullSecrets` list-map key) written as `"null"` was dropped by the simulator, which then rejected the CRD. For bundles written before, the simulator gives a list-map key that is neither required nor defaulted the zero value of its type as default, and a CRD that is still rejected is loaded with a permissive schema (annotation `sim.harvesterhci.io/schema-relaxed`, listed in the failed objects with the original error).

> **Note: `userData` and `userDataBase64` are masked.**
> With `--redact`, any string field named `userData` or `userDataBase64` (or ending in either) is written as `***`. This includes inline cloud-init in KubeVirt VirtualMachines (`spec.template.spec.volumes[].cloudInitNoCloud.userData` and `cloudInitConfigDrive.userData`) and in Harvester VM templates. Cloud-init often holds passwords, SSH keys and registration tokens.
> `userDataBase64` is the base64 form of the same cloud-init, e.g. `cloudInitNoCloud.userDataBase64`.
> `networkData` is not masked. References such as `userDataSecretRef` are kept.
> If a support case needs the cloud-init content, ask the customer for it separately.

### Free text (commands, ConfigMap data, logs)

The same line masks are used for string values of collected objects, for collected container logs and (as `sed` rules in `hack/sbk-redact-lib.sh`, `sbk_mask_log`) for node logs:

- private keys: the body of every `-----BEGIN ... PRIVATE KEY-----` block, whether it is on one line, JSON-escaped (`\n`) or spread over lines (a YAML `key: |` block, or log lines that each start with a timestamp, a CRI `stdout F ` stream tag, a syslog prefix and/or a klog header `I1205 10:00:00.000000  1 x.go:1] `); the BEGIN and END lines are kept and each body line becomes `***` after its prefix and indentation. No line is removed; after a BEGIN line, base64-looking lines are masked until the END line or the first line that is no key body, with no line limit;
- `KEY=value`, `key=value`, `key: value` and `"key":"value"` where the key is a credential key as above (also `auth`, `sshKeyContents`, `customData`), e.g. `AWS_SECRET_ACCESS_KEY=...`, `DB_PASS=...`, `password=...`, `"token":"..."`. Quoted values (`"..."`, `'...'`, JSON-escaped `\"...\"`) are masked up to the closing quote. A pair nested in the value of another key is found too: `--from-literal=password=x`, `--env=NPM_TOKEN=x`, `--set=auth.password=x`, `JAVA_OPTS=-Dspring.datasource.password=x`;
- `--<flag>=value` and `--<flag> value` where the flag name contains `token`, `secret`, `password`/`passwd`, `api-key`, `access-key` or `credential`;
- URL credentials (`scheme://user:pass@`, `redis://:pass@`), the token of Rancher import URLs (`/v3/import/***_c-xxxxx.yaml`) and Elemental registration URLs, and the query parameters `sig`, `signature`, `X-Amz-Signature`, `X-Amz-Credential`, `X-Amz-Security-Token`, `token` and `access_token`;
- `Authorization: Bearer|Basic <value>`;
- credentials recognisable by their shape alone, wherever they appear: Rancher API and kubeconfig tokens (`token-xxxxx:***`, `kubeconfig-u-xxxxx:***`), JWTs (ServiceAccount tokens included) and AWS access key IDs (`AKIA...`/`ASIA...`, except the documented `...EXAMPLE` key);
- `curl -u user:pass` (the password), `mysql -pPASS`, `sshpass -p PASS`, and `user:password` items of `chpasswd` input (a line that runs `chpasswd`, or the lines of a cloud-init `chpasswd:` block).

Kept: absolute paths (`--token-auth-file=/etc/tokens.csv`, `--image-credential-provider-config=/etc/...`), references for reference-capable keys, `${VAR}`, `$(cmd)` and `$VAR`, values already masked, plain numbers and Go durations of flags (`--token-ttl=24h0m0s`, `--authentication-token-webhook-cache-ttl=2m0s`), `none`, docker port mappings (`-p3306:3306`), and quoted object names in error messages after a token or secret key (`failed to fetch token: "default" not found`; never after a password-class key: `password: "***" is invalid`); `auth` keeps only `none`, `basic`, `bearer`, `true`, `false`, `required`, `optional` and error words (`auth: server returned 401` becomes `auth: *** returned 401`). Keys such as `secretName`, `tokenTTL`, `passwordPolicy` or `checksum/secret` are not credential keys. Error messages are kept: an unquoted `key: value` whose value is an error word (`token: Unauthorized`, `password: invalid`, `credentials: exit status 1`), and `Basic`/`Bearer` followed by a plain word (`Basic authentication`, x509 `Basic Constraints`) unless the line sets an `Authorization` header. Masking is per line (except private keys and chpasswd blocks): a credential split over lines, or under a key with an unusual name, is left to the secret scan.

## Secret scan report (`--secret-scan`)

Redaction works on known field names, so a credential in an unexpected place (a log line, a ConfigMap value, a node file) can still end up in a bundle. With `--secret-scan`, before packaging the manager scans every text file of the bundle, including the files inside the node zips, for well-known credential shapes:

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

By default the agent DaemonSet has the same spec as before: an agent on every node matching the node selector, which runs one collector chosen by the node's OS ID (`SUPPORT_BUNDLE_COLLECTOR`, else `collector-<os-id>`, with the SLES and SLE Micro IDs mapped to `collector-sle-micro-rancher`). The manager waits for the bundles of the Ready nodes with an available network; the others are listed in `NodeErrors`. If some agent pods are still not scheduled after 5 minutes, the collection continues with the nodes that have one. With `SUPPORT_BUNDLE_COLLECTOR=longhorn`, `collector-longhorn` writes the same files as before (see below for its masking with `--redact`).

### `--node-collectors=auto`

- **Collector mode:** the agents get `SUPPORT_BUNDLE_COLLECTOR_MODE`: `--collector-mode`, or `light` when it is not set.
- **Collector choice:** a Harvester node, detected by `/etc/harvester-release.yaml`, runs `collector-harvester` (full collection with supportconfig), exactly once, in `harvester` mode or with `--node-supportconfig`. In `light` mode it runs `collector-rke2` and keeps `/etc/harvester-release.yaml` and `/etc/os-release`. Other nodes run `collector-<os>` if one exists (except the SLE Micro and SLES IDs, whose collectors are Harvester-specific), and `collector-rke2` otherwise.
- **Longhorn:** `collector-longhorn` runs on non-Harvester nodes that have Longhorn logs (Harvester's collector covers Longhorn). In this mode it is bounded: it keeps the newest 3 `messages*`/`syslog*` files, each capped, copies only `*.log*` files of the Longhorn log directory (capped, flattened; volume data is never copied), writes the journal to `kubelet-journal.log`, and never overwrites a file written by another collector.
- **Config files:** only YAML/INI-style config files are copied. Kubeconfigs, keys, certificates, tokens, `*.json` and `*.env` files are skipped and listed in `skipped-files.txt` in the node bundle.
- **Logs:** logs are capped (50 MiB per file by default, 100 MiB for Longhorn).
- **Nodes without systemd** (Alpine/OpenRC, k3OS, some SLE Micro setups): when the journal is missing or empty for a service, `collector-rke2` copies the service's log file instead: `/var/log/k3s.log` (or `k3s-service.log`), `k3s-agent.log`, `rke2.log`, `containerd*.log`, `docker.log`, `kubelet*.log`, and `dmesg` for the kernel log. `/var/log/messages` and `/var/log/syslog` are always copied (newest 50 MiB each), and so are RKE2's `agent/logs/kubelet.log` and the K3s/RKE2 `containerd.log` files.
- **Network and time info:** `ip`, `ss`, `iptables-save` and `chronyc` run in the host's namespaces with `nsenter` when the runtime permits it. The agent is not privileged, so usually it does not; then they run chrooted in the pod's namespace, the file says so, and the host's interfaces and routes are copied from `/proc/1/net`.
- The agent pods get `hostPID` and `LONGHORN_LOG_PATH`, as with `SUPPORT_BUNDLE_COLLECTOR=longhorn`.

### `--redact` on the nodes

The agents get `SUPPORT_BUNDLE_REDACT=true`, and the collectors that use `hack/sbk-redact-lib.sh` (`collector-rke2`, `collector-longhorn`) mask what they copy. Without it the library's masks do nothing.

- **YAML configs** are masked with `yq` only. Without `yq`, or when `yq` cannot parse a file, the file is left out and listed in `skipped-files.txt`. Other config files are masked line by line. The image pins `yq` and checks its SHA-256.
- **Process lists** mask credential flags and also `-u user:pass`, `Authorization: Bearer|Basic <x>`, the `-p<password>` of MySQL/MariaDB clients, `sshpass -p <password>`, `redis://:pass@` and credential pairs nested in another argument (`-Dspring.datasource.password=x`, `--from-literal=password=x`).
- **Logs** (`collector-rke2`, `collector-longhorn`): journal units, kernel logs, `messages`, `syslog`, service and Longhorn logs go through `sbk_mask_log` (the free-text masks above, as `sed` rules, line by line; private key bodies spread over lines are masked line by line too, also after a timestamp, CRI stream tag, syslog prefix or klog header). Compressed log rotations cannot be masked line by line and are not shipped. `collector-longhorn` also masks `multipath.conf`. `collector-harvester` is unchanged.
- **Config masking** (`sbk_mask_text`, `sbk_mask_yaml`) covers underscore keys (`api_key`, `access_key`, `private_key`, `secret_key`), `passphrase`, and TOML `auth = "..."` / `Authorization = "Basic ..."` (containerd `config.toml`, `hosts.toml`). A test keeps the credential keys of the node masks, the object masks and the line masks in step.
- If the library is missing, the collectors leave out the process list, configs and logs rather than copy them unmasked.

### `--agent-hardened`

- The host is mounted **read-only** (recursively, where supported), unless supportconfig needs to write: `--node-supportconfig`, or `--collector-mode=harvester`.
- SELinux type `spc_t`, `hostPID`, and no ServiceAccount token (`automountServiceAccountToken: false`): the agents only talk to the manager.
- **Footprint:** requests 64Mi of memory and 64Mi of ephemeral storage, nothing for CPU (a node fully allocated by VMs must still run it); memory is limited to 512Mi, or 2Gi when supportconfig can run. It works in an `emptyDir` capped at 2Gi (4Gi with supportconfig); its ephemeral-storage limit is that plus 512Mi, above which the kubelet evicts it and the node is reported.

### `--node-targeting`

- **Which nodes:** when the node phase starts, the manager lists the nodes matching the node selector (with `kubernetes.io/os=linux` added unless an OS is given) and runs an agent only on those that are Ready, have no `DiskPressure`, `PIDPressure` or `NetworkUnavailable` (nodes with `MemoryPressure` are collected: the kubelet still admits the agent, which is Burstable), and have no taint the agent does not tolerate (cordoned nodes that are Ready are collected). A required node affinity names them, so no agent pod is ever placed on a dead node, where it would never terminate. Every other node is listed in `NodeErrors` with the reason.
- **Nodes failing during the run:** every 20 seconds the manager checks the nodes it still waits for. A node that stops being Ready or is deleted, or whose agent pod fails, is evicted, disappears or cannot start (image pull, crash loop), is given up after two checks in a row and listed in `NodeErrors`; the run does not wait for the node timeout. A bundle such a node uploads later is still kept.
- **No pods at all:** if the agent DaemonSet has no pod after 30 seconds and its events show `FailedCreate` (for example a namespace enforcing the `baseline` or `restricted` Pod Security level rejects `hostPID` and the `hostPath` mount), the node phase stops with that reason in `NodeErrors`.
- The agent DaemonSet is always deleted at the end of the node phase, also after an error.

### Agent robustness

The agent never crash-loops. A failed upload is retried, then logged, and the agent idles until the manager is removed.

## supportconfig (opt-in)

`--node-supportconfig` (`SUPPORT_BUNDLE_NODE_SUPPORTCONFIG=true`) runs SUSE `supportconfig` on every node that has it (SLES, SLE Micro), in addition to the normal collection. Use it when SUSE support asks for a supportconfig.

- **Cost:** minutes of CPU and disk I/O per node. The agent's memory limit rises to 2Gi and its host mount becomes writable, because supportconfig writes its archive to the host's `/var/log`.
- **Host files:** the archive is moved into the node bundle (`scc/scc_<name>.txz`). Its `.md5`, and on failure the work directory `/var/log/scc_<name>/` and any partial archive, are removed. A run that fails or exceeds its time limit (30 minutes; `TERM`, then `KILL` 10 seconds later) is stopped together with its helper processes and leaves nothing in `/var/log`; no archive is shipped for it. The same holds when the agent itself is stopped (the pod is deleted or the run times out): the collector traps `TERM`/`INT`, stops supportconfig and removes its files. Leftovers of runs whose agent was killed before it could clean up (`scc_supportconfig_<node>_*` older than 30 minutes, and `scc_supportbundle*` of older versions; in Harvester mode its fixed `scc_supportconfig_<node>` name) are removed at the start of the next run. Archives that supportconfig names itself (`scc_<host>_<date>`) are never touched.
- **Not redacted, not scanned:** the archive is compressed and is shipped as supportconfig wrote it. supportconfig has its own handling of passwords in the files it collects, but the kit does not check it, and the secret scan only lists the archive (`# not scanned: supportconfig archive ...` in `secret-scan.txt`). Review it before sharing the bundle outside SUSE support.
- **Obfuscation:** recent supportutils versions document options to obfuscate host names, IP and MAC addresses. They are not enabled: their names and availability on SLE Micro 6 / SLES 15 were not verified for this release.
- The access token is removed from supportconfig's environment, so it is not recorded.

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
