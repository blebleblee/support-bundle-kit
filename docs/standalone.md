# Standalone mode

To deploy the support bundle manager manually on Harvester, use the [sample manifest file](../deploy/manifests/support-bundle-manager.yaml) (see [Harvester cluster deployment](#harvester-cluster-deployment)). On any other cluster, use the script below.

Manager options, default exclusions and redaction are described in [Manager options](./manager-options.md).

## Collecting with kubectl only

When Rancher cannot reach the cluster (agent disconnected, Rancher down, a cluster Rancher never managed), collect with `hack/collect-standalone.sh`. It needs only `kubectl`, `bash` (3.2 or later, so the macOS one works), `curl` and standard tools (`awk`, `sed`, `od`, `mktemp`), and a kubeconfig with cluster-admin rights on the target cluster.

```bash
hack/collect-standalone.sh --output ~/bundles
# other cluster or kubeconfig:
hack/collect-standalone.sh --context my-cluster --kubeconfig ~/.kube/other --output ~/bundles
# air-gapped: a mirrored image
hack/collect-standalone.sh --image <registry>/support-bundle-kit:<tag>
```

The script:

1. Checks that it can create ClusterRoles, ClusterRoleBindings, Jobs and Secrets.
2. Creates a new namespace `sbk-<random>` (or uses `--namespace`, which is then kept) and labels it for the `privileged` Pod Security level (`pod-security.kubernetes.io/enforce`, `audit` and `warn`). The node agents use `hostPID` and a `hostPath` mount of `/`, which the `baseline` and `restricted` levels reject; without the label the agent DaemonSet creates no pods. An existing namespace given with `--namespace` is not relabelled; the script warns if it enforces `baseline` or `restricted`.
3. Builds the manifest from [`deploy/standalone/standalone.yaml`](../deploy/standalone/standalone.yaml) under the run's name:
   - **RBAC:** core resources are listed explicitly (no Secrets, no `nodes/proxy`, no `pods/exec|attach|portforward`). Other groups get `get/list` (no `watch`: the manager never watches) on exactly the resources `kubectl api-resources --verbs=list` reports, without the excluded credential types (Rancher tokens, kubeconfigs, cloud credentials, Fleet contents) and without subresource-only groups such as KubeVirt consoles.
   - **Placement:** the manager runs only on Linux nodes that are Ready and not under disk or PID pressure (cordoned nodes are allowed: this is the tool for clusters in trouble), with a required node affinity naming them (up to 100 nodes) and tolerations for the control-plane/etcd taints and those nodes' own taints, never the `node.kubernetes.io/*` condition taints. Nodes left out are listed; when no node qualifies, the script stops before creating anything.
   - **Namespaces:** the Kubernetes, Rancher, Fleet, Longhorn, monitoring and Harvester namespaces, limited to the ones that exist, plus Rancher's `c-xxxxx` cluster namespaces.
   - **Manager options:** the manifest turns on the opt-in options of the manager (see [Manager options](./manager-options.md)): masking (`--redact`), the secret scan, the Rancher credential exclusions, the automatic node collectors, the hardened and targeted node agents, the pod log and list limits, the node upload limits and a failing exit code (`--strict-exit`). It does not use `--self-cleanup`: the script deletes what it created.
   - **Access token:** a random token in a Secret, passed to the manager with `secretKeyRef`. It is written through a private temporary file, never on a command line.
   - **Manager pod:** `POD_NAME` and `POD_NAMESPACE` from the downward API and the labels `app=support-bundle-manager`, `rancher/supportbundle=<run>`, so the manager finds its own pod (the owner of the agent DaemonSet). It requests 1Gi of ephemeral storage and is limited to 11Gi, matching its 10Gi `emptyDir`; node uploads are limited to 8 GiB in total.
4. Waits for the manager through the API service proxy: `/status` is read through a local `kubectl proxy` with `curl` and the token header; the proxy listens on a unix socket in the script's private work directory (no TCP port) and accepts only the status path, and it is stopped with the port-forward when the script exits (if `kubectl proxy` cannot start, with `kubectl get --raw .../proxy/status?token=...`, which puts the token on the local command line), and stops early on image pull or start failures.
5. Downloads the bundle through `kubectl port-forward` with the token in a header and checks its size. If port-forward is not possible, it downloads through the service proxy, with the token as a query parameter on the local kubectl command line.
6. Prints a warning when the bundle's secret scan found credential-shaped strings (see `secret-scan.txt` in the bundle), and when `/status` reports `NodeErrors` (node data missing from the bundle).
7. Deletes everything it created on exit, also after an error or Ctrl-C: the Job (and with it the manager pod and the agent DaemonSet), Service, ServiceAccount, Role/RoleBinding, Secret, ClusterRole/ClusterRoleBinding, and the namespace if it created it. Pods of the run that sit on a node that is not Ready would never finish terminating, so they are force-deleted (only in the run's namespace) to let the namespace go. The Job also has `activeDeadlineSeconds` (2 hours) and `ttlSecondsAfterFinished`, so an interrupted run that could not be cleaned up stops by itself.

Options: `--image`, `--namespace`, `--output`, `--node-timeout` (default `10m`), `--timeout` (seconds, default 3600), `--manifest`, `--static-rules`, `--context`, `--kubeconfig`. The default image is the one in the manifest.

### Applying the manifest by hand

`deploy/standalone/standalone.yaml` also works with plain `kubectl apply` (the steps are in its header). It uses the fixed name and namespace `sbk-standalone`.

**Caveat:** a static manifest cannot discover the cluster's API groups, so its ClusterRole grants `get/list` on `*` in a fixed list of common groups (Kubernetes, CAPI, Longhorn, monitoring, cert-manager, Harvester/KubeVirt, Rancher groups without credential types). `management.cattle.io` and `fleet.cattle.io` are never granted `*`: their resources are listed one by one, without the excluded credential types, and `ext.cattle.io` is not granted. The core group lists its resources explicitly, so Secrets stay unreadable. Groups or resources not in the list are not collected. Prefer the script, which grants exactly the listable resources. The Namespace in the manifest carries the `privileged` Pod Security labels (see above).

## Harvester Cluster Deployment

Here is an example for Harvester:

```
(with a Harvester Kubernetes cluster context)

$ wget https://raw.githubusercontent.com/harvester/support-bundle-utils/master/deploy/manifests/support-bundle-manager.yaml

# Edit the file if needed, the user might want to change the supportbundle name (default: "sample").

# Create the manager deployment and service
$ kubectl create -f support-bundle-manager.yaml
service/support-bundle-sample created


# Check if the supportbundle file is generated
$ kubectl logs -n harvester-system deployments/supportbundle-manager-sample
...
time="2021-05-24T04:40:56Z" level=info msg="succeed to run phase packaging. Progress (80)."
time="2021-05-24T04:40:56Z" level=info msg="running phase done"
time="2021-05-24T04:40:56Z" level=info msg="support bundle /tmp/harvester-support-bundle/harvester-supportbundle_2d3a9c33-e6c3-4c56-b747-3272326374ba_2021-05-24T04-40-38Z.zip ready to download"
time="2021-05-24T04:40:56Z" level=info msg="succeed to run phase done. Progress (100)."


# Get the supportbundle manager pod:
$ kubectl get pods --selector "app=support-bundle-manager" -n harvester-system
NAME                                            READY   STATUS    RESTARTS   AGE
supportbundle-manager-sample-8477487f46-2lnvq   1/1     Running   0          3m15s

# Copy out the bundle to `/tmp/bundle.zip`
$ kubectl cp harvester-system/supportbundle-manager-sample-8477487f46-2lnvq:/tmp/harvester-support-bundle/harvester-supportbundle_2d3a9c33-e6c3-4c56-b747-3272326374ba_2021-05-24T04-40-38Z.zip /tmp/bundle.zip
```

The bundle is copied and the user can delete the sample deployment to free up resources:

```
$ kubectl delete -f support-bundle-manager.yaml
```
