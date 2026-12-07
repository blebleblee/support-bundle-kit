# 10/13 manager: opt-in redaction of collected objects and pod logs

Branch: `upstream/10-redaction`, one commit on `upstream/09-secret-scan`.

## Motivation

Credentials in plain fields (env values, args, URLs, `last-applied-configuration`, Helm values, cloud-init `userData`) and in logs are copied into the bundle verbatim. A reader who must share a bundle needs them masked at collection, not afterwards.

## Changes

- `--redact` (off by default): each collected object is redacted before it is written: credential-like keys (references such as `secretKeyRef` are kept), env values by name, `--flag=value` and `--set` pairs, URL credentials, the `last-applied-configuration` annotation (parsed and redacted recursively), payload fields such as Helm release values and `userData`.
- Free text (string values, ConfigMap data, container logs) is masked line by line: PEM keys (also after timestamp, CRI and klog prefixes, across lines and read chunks), `key=value`/`key: value` pairs of credential keys, bearer and basic credentials, URL tokens and passwords. Paths, references, variables, durations and plain numbers are kept.
- Pod logs go through the same masks while they are streamed, with memory bounded by one line.

## Compatibility

Without the flag objects and logs are written as before.

## Tests

44 new tests: object redaction per field kind, kept values and references, a credential corpus that must be redacted or reported by the secret scan, a benign corpus that must stay, leak forms found in review, false positives, the key lists of objects and lines agreeing, linear time on long input, logs masked only with `--redact`.
