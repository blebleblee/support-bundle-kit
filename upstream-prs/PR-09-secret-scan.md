# 9/13 manager: opt-in secret scan report

Branch: `upstream/09-secret-scan`, one commit on `upstream/08-stop`.

## Motivation

Bundles are attached to tickets. Core Secrets are excluded, but credentials also sit in plain object fields, logs, ConfigMaps and node files, and nothing tells the person sharing a bundle whether it is clean.

## Changes

- `--secret-scan` (off by default): before packaging, the manager scans every text file of the bundle, including the files inside the node zips, for well-known credential shapes (PEM private keys, kubeconfig client keys and tokens, `Authorization: Bearer` values, URL passwords and tokens, Rancher API tokens, AWS keys, GitHub and Slack tokens, `password=`-style pairs) with false-positive rules.
- `secret-scan.txt` lists `file:line kind length=N`, never the value. `/status` gets `SecretScanFindings` (omitted when zero). The scan never changes files and never fails packaging; it is bounded in files, bytes and line length.

## Compatibility

Without the flag nothing changes.

## Tests

9 new tests: planted credentials found without leaking them, files left unchanged, limits and very long lines, key/value and URL rules, log line and node kubeconfig corpora, the report and `/status` count.
