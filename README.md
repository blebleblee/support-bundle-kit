# Support Bundle Kit [![Build Status](http://drone-publish.rancher.io/api/badges/rancher/support-bundle-kit/status.svg)](http://drone-publish.rancher.io/rancher/support-bundle-kit)

**working in progress**

This project contains support bundle scripts and utilities for applications running on top of Kubernetes (Harvester, RKE2, Rancher, Longhorn).

- `support-bundle-collector.sh`: The entrypoint script for node agents. By default it runs the collector of the host's OS ID (`collector-<os-id>`; SLES and SLE Micro use `collector-sle-micro-rancher`). With the manager's `--node-collectors=auto` it picks the collectors by what the node runs instead: `collector-rke2` on any Linux distribution (Ubuntu, RHEL, Rocky Linux, Debian, ...), plus `collector-longhorn` where Longhorn runs.
- `support-bundle-utils`: This application contains several commands:
  - `manager`: start a support bundle kit manager. The manager does these works:
    - It collects the cluster bundle, including YAML manifests and pod logs of the `default`, `kube-system` and `cattle-system` namespaces plus any user-specified target namespaces.
    - It collects external bundles, e.g., Longhorn support bundle.
    - It starts a web server and waits for bundle downloading and uploading.
    - It starts a daemonset on each node. The agents in the daemonset collect node bundles and push them back to the manager.

    The manager is designed to be spawned as a Kubernetes deployment by the application. But it can also be deployed manually from a manifest file. Please check [standalone mode](./docs/standalone.md) for more information.
  - `simulator`: the command allows users to simulate an end user environment by loading the support bundle into a minimal apiserver allowing end users to browse the objects and logs from the support bundle. It will do the following things
    - It runs an embedded etcd server
    - It runs a minimal apiserver only
    - It runs a minimal kubelet

## Collecting a bundle

- Harvester: see [standalone mode](./docs/standalone.md) for the sample manifest.
- Any Kubernetes cluster, with kubectl only: [`hack/collect-standalone.sh`](./docs/standalone.md#collecting-with-kubectl-only).
- From the Rancher Dashboard: the [Rancher UI extension](./docs/rancher-ui-extension.md).

What the manager collects, excludes and masks, and its options, are described in [Manager options](./docs/manager-options.md). Every new option is off by default, so a manager started without them behaves as before.

## Support bundle contents

The Harvester support bundle is structured as the following layout:

```yaml
- [logs]            # pod logs, organized by namespaces
  - [namespace1]
    - [pod1]
     - container1.log
    - [pod2]
  - [namespace2]
    - [pod1]

- [yamls]           # definition of resources
  - [cluster]        # cluster scope
    - [kubernetes]    # Kubernetes resources
      - nodes.yaml
      - volumeattachments.yaml
      - nodemetrics.yaml
    - [harvester]     # Harvester custom resources
      - settings.yaml
      - users.yaml
  - [namespaced]     # namespaced scope
    - [default]       # namespace `default`
      - [kubernetes]   # Kubernetes resources
        - pods.yaml
        - jobs.yaml
        - ...
      - [harvester]    # Harvester custom resources
        - keypairs.yaml
        - virtualmachineimages.yaml
        - ...
      - [cdi]          # cdi.kubevirt.io custom resources
        - datavolumes.yaml
      - [kubevirt]     # kubevirt.io custom resources
        - virtualmachines.yaml
        - virtualmachineinstancemigrations.yaml
        - ...
    - [harvester-system]
        - ...
    - [kube-system]
        - ...
    - [cattle-system]
        - ...

- [external]        # External support bundles
  - longhorn-support-bundle_d2f32c7f-6605-4a3b-8571-521856e64233_2021-05-05T03-28-37Z.zip

- [nodes1]          # Node support bundles
  - node1.zip
  - node2.zip
  - ...
```

## Simulator command

The simulator command loads the contents of the support bundle into the apiserver, and updates the status of objects to reflect the contents of the support bundle.

The bundle-path should be the location of the extracted support bundle

The simulator command expects the following flags

```
Usage:
  support-bundle-kit simulator [flags]

Flags:
      --apiserver-port int    apiserver port (default -1)
      --bundle-path string    location to support bundle. default is . (default ".")
      --etcd-peer-port int    etcd peer port (default -1)
      --etcd-port int         etcd client port (default -1)
  -h, --help                  help for simulator
      --kubelet-port int      simulated kubelet port (default -1)
      --reset                 reset sim-home, will clear the contents and start a clean etcd + apiserver instance
      --sim-home string       default home directory where sim stores its configuration. default is $HOME/.sim (default "$HOME/.sim")
      --skip-load             skip load / re-load of bundle. this will ensure current etcd contents are only accessible

```

**Ports.** The simulator listens on an apiserver port, two etcd ports and a kubelet port. For each one, `-1` (the default) reuses the port saved in `sim-home/ports.json` by the last run, else the well-known port (6443, 2379, 2380, 10250) if it is free, else any free port. `0` always picks a free port, and a number fixes it. So the simulator also starts next to Rancher Desktop, k3d or another local cluster holding 6443. The chosen ports are logged at start-up and written into `sim-home/admin.kubeconfig`, so `kubectl --kubeconfig $HOME/.sim/admin.kubeconfig` always reaches the right server. Node objects are pointed at the simulator's kubelet port (`status.daemonEndpoints.kubeletEndpoint.Port`) so that `kubectl logs` works on any port.

Known Issues: 
The following are known issues with the simulator at the moment:
* creationTimepstamps of objects are reset, however the original creationTimestamp is copied into the object annoations.
* to enable log parsing the node addresses are updated to localhost, to point them to the in process kubelet. The original addresses are again copied into annotations for future reference.
* APIServices are skipped during the load processes as api aggregation cannot be replicated at the moment.
* When we load the bundle, the node shows `Taints: node.kubernetes.io/not-ready:NoSchedule`, even if it doesn't have the taint. You can confirm this by checking the `yamls/cluster/v1/nodes.yaml`.

Additional information can be found in the [QuickStart Guide](./docs/quickstart.md)
