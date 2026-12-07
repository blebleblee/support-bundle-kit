# 11/13 agent: node collectors for any distribution; supportconfig; host redaction

Branch: `upstream/11-node-collectors`, one commit on `upstream/10-redaction`.

## Motivation

The agent picks a collector by the node's OS ID, so on plain RKE2 or k3s nodes (Ubuntu, RHEL, Rocky, ...) it collects nothing. Host config files (RKE2/k3s `config.yaml` with the join token, system-agent connection info) and process arguments, where collected, go into the bundle verbatim. `yq` was fetched unpinned from `latest`.

## Changes

- `--node-collectors=auto` (default: by OS ID, as before): collectors are chosen by what the node runs: `collector-rke2` on any Linux distribution, plus `collector-longhorn` where Longhorn logs exist. `--collector-mode` selects the Harvester or a light set; unknown values are rejected at start.
- New `hack/collector-rke2`: RKE2/k3s/system-agent configs, service logs from journald or log files, kernel log, process list, network, disk and container state; every log capped.
- `--node-supportconfig` (off by default): runs SUSE `supportconfig` on non-Harvester nodes, with its own timeout and cleanup; the hardened agent then gets a 4 GiB working directory and a writable host mount where supportconfig needs one.
- With `--redact`, the agents mask host configs through `yq` with credential paths (fails closed without `yq`) and logs and process arguments with the manager's rules (`hack/sbk-redact-lib.sh`; a test keeps the key lists of both sides in sync).
- `hack/collector-longhorn`: never copies volume data; logs capped.
- `package/Dockerfile`: `yq` pinned and SHA-256 verified per arch; the redaction library shipped. The build image installs the same `yq` so the masking tests run in CI (`SBK_REQUIRE_YQ` makes them fail instead of skip without it).
- `--self-cleanup` never runs in Harvester mode. `scripts/build` sets `GOOS=linux`.

## Compatibility

Without the flags every node runs the collector of its OS ID with the same output, and Harvester nodes run `collector-harvester` as before.

## Tests

29 new tests: the scripts against a fake host tree with stubbed `chroot`, `journalctl`, `ps`, `dmesg` and `curl` (planted secrets in configs, logs and process lists masked; host untouched; fail closed without `yq`; supportconfig opt-in, cleanup and SIGTERM; Longhorn never copying volume data), collector selection, option validation, the node and Go key lists agreeing.
