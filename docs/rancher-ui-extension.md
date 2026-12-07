# Rancher UI Extension for Support Bundle Kit

This guide describes how to collect and download support bundles from the **Rancher Dashboard** with the [`support-bundle-extension`](https://github.com/blebleblee/support-bundle-extension). The extension's README is the full reference for its behaviour; this page covers how it uses the kit.

---

## Overview

With the extension installed, Rancher administrators and cluster owners get a **Generate Support Bundle** action in:

1. **Cluster Management:** the row menu (`⋮`) of a cluster.
2. **Cluster explorer:** the header bar.

It is offered for the Rancher management cluster (`local`), downstream RKE2/K3s clusters (also guest clusters on Harvester) and hosted EKS/AKS/GKE clusters. Harvester clusters themselves are left out: Harvester has its own support bundle. A cluster's owners (Standard Users included) get it for that cluster; cluster and project members do not. The dialog also checks the cluster's RBAC before it starts.

The extension talks to the target cluster only through Rancher's authenticated Kubernetes API proxy (`/k8s/clusters/<cluster-id>/...`). No NodePorts, LoadBalancers or ingresses are created.

---

## How a run uses the kit

Every run gets its own random `<id>` and its own namespace, so two runs never touch each other's objects and nothing of a run lives in `cattle-system`:

| Object | Name | Scope |
|---|---|---|
| Namespace (Pod Security `privileged`) | `support-bundle-<id>` | cluster |
| Manager Job, Service | `supportbundle-manager-<id>` | run namespace |
| Token Secret | `support-bundle-token-<id>` | run namespace |
| ServiceAccount, Role, RoleBinding | `support-bundle-manager-<id>` | run namespace |
| ClusterRole (read only), ClusterRoleBinding | `support-bundle-manager-<id>` | cluster |
| Agent DaemonSet (created by the manager) | `supportbundle-agent-rancher-bundle-<id>` | run namespace |

All of them carry `support-bundle-extension.cattle.io/managed=true`.

```
Rancher UI (browser)
  │ 1. namespace, then the manager Job (suspended), token Secret, ClusterRole,
  │    SA/Role/RoleBinding/Service (owned by the Job), ClusterRoleBinding (owned by the ClusterRole)
  │ 2. unsuspend the Job
  │ 3. GET .../services/http:supportbundle-manager-<id>:8080/proxy/status   (token header)
  │ 4. GET .../proxy/bundle?token=<token>                                    (download)
  │ 5. delete the ClusterRole and the namespace (everything else goes with them)
  ▼
Target cluster, namespace support-bundle-<id>
  - manager pod :8080
  - one agent pod per collected node
```

### What the manager gets

- **Read access only.** Core resources are listed explicitly, with **no `secrets`, no `nodes/proxy` and no `pods/exec`/`attach`/`portforward`**. For other API groups the extension reads the cluster's API discovery and grants `get` and `list` (never `watch`, never `*`) on listable top-level resources, without subresources and without the excluded types (credentials, per-user attributes and preferences, OIDC clients).
- **In its own namespace** it may create, list and delete DaemonSets (its agents) and read pods.
- **It may delete exactly its own run** (namespace, ClusterRole, ClusterRoleBinding, by `resourceNames`), so it removes itself at the deadline.

### Placement

- **Manager:** a required node affinity to the Linux nodes that are Ready, not cordoned and under no pressure when the run starts. It tolerates the control-plane and etcd taints and those nodes' own taints, never the `node.kubernetes.io/*` condition taints. When no node qualifies, the start fails at once and names each node's problem.
- **Agents:** the manager targets only nodes that are Ready, not under disk or PID pressure and whose taints the agents tolerate (with the dialog's **Include tainted nodes**, the default, they tolerate every taint). Nodes left out are named in `bundleGenerationError.log`, in `/status` (`NodeErrors`) and in the dialog. See [Manager options](./manager-options.md#node-collection-agent).

### Access token

Each run generates a random token and passes it to the manager as `SUPPORT_BUNDLE_ACCESS_TOKEN` from the run's Secret (`secretKeyRef`). With it set, the manager:

- requires the token for `/status`, `/bundle` and `POST /nodes/{name}`, as the `X-Support-Bundle-Token` header or the `token` query parameter, and answers `401` otherwise;
- passes it to the agent DaemonSet, which sends it as a header when it uploads its node bundle.

The extension sends the header on every status poll. Only the download carries the token in the query string, because a plain browser download cannot send headers. `/status` includes `BundleName`, so the extension checks that it is talking to its own run.

### Lifetime and cleanup

- Every way out of the dialog (Close, Cancel, navigating away, closing the tab with a keepalive request) deletes the run.
- The Job has `activeDeadlineSeconds` (timeout + expiration, 80 min by default, extendable to 6 h). When the manager is stopped at the deadline, or after its bundle was ready, it deletes its own run (see [self-cleanup](./manager-options.md#stopping-exit-code-and-self-cleanup)).
- Runs abandoned anyway are swept when a dialog next opens on that cluster. Pods of a run stuck on a dead node are force-deleted (only in the run's namespace) so the namespace can go.

---

## Namespaces collected

The extension passes its namespace list with `--namespaces`: Rancher's and Fleet's system namespaces (`cattle-fleet-system`, `cattle-fleet-local-system`, `rancher-operator-system`, ...), plus optional application namespaces (monitoring, logging, Longhorn, NeuVector, Gatekeeper, Istio, Elemental, Harvester) when they exist on the cluster, plus any the user adds in the dialog. The manager always adds the kit's built-in `DefaultNamespaces` (`default`, `kube-system`, `cattle-system`).

See [Manager options](./manager-options.md) for everything else the manager collects, excludes and redacts.

---

## Manager options

The behaviour described here is opt-in in the manager. The extension starts it with `--redact`, `--secret-scan`, `--exclude-rancher-credentials`, `--exclude-resources=events.events.k8s.io`, `--node-collectors=auto`, `--agent-hardened`, `--node-targeting`, `--self-cleanup`, `--strict-exit`, `--skip-unready-node-pods`, `--init-container-logs`, the pod log and list limits and the node upload limits (see [Manager options](./manager-options.md#options)).

---

## Collector image

These options need a manager image built from this repository's current code. The extension defaults to such a build pinned by digest: `ghcr.io/blebleblee/support-bundle-kit:v1.1.1-dev.24-442b20fe@sha256:6715755d31a377fa5336dcc2acb27d70cdac2cc17768f33eb70df87dc2df4ad0` (see [Development](./development.md#images)). The upstream `rancher/support-bundle-kit:master-head` image does not have them. The dialog shows the image and lets an administrator change it (for a mirror).

---

## Installing the extension

Import the extension catalog image under **Extensions** → `⋮` → **Manage Extension Catalogs** → **Import Extension Catalog**, then install **Support Bundle** from **Available** and reload the page. The extension's README has the details, the upgrade steps and the alternatives (`UIPlugin` resource, Developer Load).

---

## Inspecting the downloaded bundle

The bundle replays offline in the simulator, so `kubectl get` and `kubectl logs` work as on the live cluster:

```bash
support-bundle-kit simulator --bundle-path ./supportbundle_<id>_<date>.zip
```
