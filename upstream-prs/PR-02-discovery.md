# 2/13 manager: collect from degraded clusters; paged lists; opt-in exclusions

Branch: `upstream/02-discovery`, one commit on `upstream/01-simulator` (it does not use the simulator change, which is only below it in the stack).

## Motivation

A bundle matters most when the cluster is unhealthy, which is when the cluster collection failed or ran out of memory:

- one broken aggregated APIService (for example metrics-server down) failed discovery, and with it the whole cluster or namespace collection;
- every resource type was listed in one request and held in memory, so large clusters OOM-killed the manager;
- a hanging list request stalled the run without a bound;
- the JSON-to-YAML conversion turned large integers into floats (`1.2e+08`) and rewrote `""` inside labels, annotations and CRD schemas to `"null"`, which the simulator then removed.

## Changes

- `client/discovery.go`: discovery runs once and tolerates failing groups; the failure is recorded in `bundleGenerationError.log` and the remaining groups are collected. Only resources that support `list` are listed.
- Lists are paged (500 per page) and streamed to the YAML file page by page (`collectors/yamlstream.go`). The output is byte-identical to an unpaged list. An expired `continue` token restarts the resource once; a second expiry or another error after the first page is recorded as an incomplete list.
- `--list-request-timeout` and `--list-resource-timeout` (off by default) bound one request and all pages of one resource.
- `collectors/normalize.go`: numbers keep their integer form, and the historical `"null"` placeholder is applied only to map values outside free-form string maps (labels, annotations, data, ...) and CRDs.
- `--exclude-rancher-credentials` (off by default) also excludes the Rancher and Fleet types that hold credentials in plain fields (`DefaultExcludeResources` stays core Secrets only).
- `collectors.DefaultNamespaces` names the namespaces always collected (`default`, `kube-system`, `cattle-system`), as before.
- `docs/manager-options.md`: new page for the manager's options; later PRs add their rows and sections.
- Two tests of existing behaviour that later PRs change (`/bundle` download, empty-key tolerations).

## Compatibility

Without the new flags the same resources are collected, into the same files. The YAML differs only where the old conversion lost data (float integers, `""` turned into `"null"`). A Harvester bundle collected by this series without flags had the same layout and file counts as one from the stock v0.0.92 image (271 YAML files, 181 types, 295 logs, 3 nodes).

## Tests

26 new tests: discovery with failing groups and retries, paged output equal to unpaged output, expired continue tokens, forbidden resources, a server error mid-list, a very large list, a hanging list against the timeouts, normalisation (integers, arrays, escaped quotes, the placeholder, CRD defaults), the exclusion lists.
