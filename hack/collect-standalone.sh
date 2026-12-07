#!/bin/bash
# Collect a support bundle from a cluster Rancher cannot reach, with only
# kubectl, bash and curl (plus standard tools: awk, sed, od, mktemp).
#
# It applies deploy/standalone/standalone.yaml under a per-run name, with RBAC
# rules generated from the cluster's own discovery, waits for the manager,
# downloads the bundle with a per-run access token, and deletes everything it
# created on exit, also after an error or Ctrl-C.
#
# Usage: hack/collect-standalone.sh [options]
#   --image IMAGE          manager/agent image (default: the image in the manifest)
#   --namespace NS         namespace to run in (default: a new one, deleted afterwards)
#   --output DIR           where to save the bundle (default: .)
#   --node-timeout DUR     time each node may take (default: 10m)
#   --timeout SECONDS      overall wait for the bundle (default: 3600)
#   --manifest FILE        manifest template (default: deploy/standalone/standalone.yaml)
#   --static-rules         keep the manifest's fixed group list instead of discovery
#   --context CTX, --kubeconfig FILE   passed to kubectl
# Environment: KUBECTL (default: kubectl).
#
# Compatible with bash 3.2 (macOS).

set -euo pipefail

DEFAULT_IMAGE="ghcr.io/blebleblee/support-bundle-kit:v1.1.1-dev.24-442b20fe@sha256:6715755d31a377fa5336dcc2acb27d70cdac2cc17768f33eb70df87dc2df4ad0"
TEMPLATE_NAME="sbk-standalone"
# The types --exclude-rancher-credentials excludes, left out of the generated
# RBAC. Keep in sync with RancherCredentialResources (pkg/manager/manager.go);
# a test checks it.
EXCLUDED="tokens.management.cattle.io clusterregistrationtokens.management.cattle.io samltokens.management.cattle.io tokens.ext.cattle.io kubeconfigs.ext.cattle.io cloudcredentials.ext.cattle.io contents.fleet.cattle.io authconfigs.management.cattle.io clusterregistrationtokens.fleet.cattle.io passwordchangerequests.ext.cattle.io userattributes.management.cattle.io preferences.management.cattle.io oidcclients.management.cattle.io"
SUBRESOURCE_ONLY_GROUPS="subresources.kubevirt.io upload.cdi.kubevirt.io"
WANTED_NAMESPACES="default kube-system cattle-system cattle-fleet-system cattle-impersonation-system cert-manager cattle-monitoring-system cattle-logging-system longhorn-system cattle-neuvector-system cattle-gatekeeper-system cattle-istio-system cattle-elemental-system harvester-system cattle-fleet-local-system cattle-fleet-clusters-system fleet-default fleet-local cattle-global-data cattle-provisioning-capi-system cattle-capi-system cattle-turtles-system cattle-ui-plugin-system cattle-resources-system local"

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
IMAGE=$DEFAULT_IMAGE
NAMESPACE=""
OUTPUT="."
NODE_TIMEOUT="10m"
TIMEOUT=3600
MANIFEST="$SCRIPT_DIR/../deploy/standalone/standalone.yaml"
STATIC_RULES=""
KUBECTL_ARGS=()

usage() {
    sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
    exit "${1:-0}"
}

while [ $# -gt 0 ]; do
    case "$1" in
        --image) IMAGE=$2; shift 2 ;;
        --namespace) NAMESPACE=$2; shift 2 ;;
        --output) OUTPUT=$2; shift 2 ;;
        --node-timeout) NODE_TIMEOUT=$2; shift 2 ;;
        --timeout) TIMEOUT=$2; shift 2 ;;
        --manifest) MANIFEST=$2; shift 2 ;;
        --static-rules) STATIC_RULES=1; shift ;;
        --context|--kubeconfig) KUBECTL_ARGS+=("$1=$2"); shift 2 ;;
        -h|--help) usage 0 ;;
        *) echo "Unknown option: $1" >&2; usage 1 ;;
    esac
done

log() { echo "[collect-standalone] $*" >&2; }
die() { log "ERROR: $*"; exit 1; }

k() {
    # "${arr[@]+...}" keeps bash 3.2 happy with an empty array under set -u
    ${KUBECTL:-kubectl} ${KUBECTL_ARGS[@]+"${KUBECTL_ARGS[@]}"} "$@"
}

# k_bg: kubectl in the background as the direct child, so $! is kubectl's own
# PID and kill stops it (a backgrounded function runs in a subshell that
# kill would leave kubectl behind).
k_bg() {
    ( exec ${KUBECTL:-kubectl} ${KUBECTL_ARGS[@]+"${KUBECTL_ARGS[@]}"} "$@" ) &
}

stop_bg() {
    [ -n "${1:-}" ] || return 0
    kill "$1" 2>/dev/null
    wait "$1" 2>/dev/null
}

[ -f "$MANIFEST" ] || die "manifest not found: $MANIFEST"
command -v "${KUBECTL:-kubectl}" >/dev/null || die "kubectl not found"
command -v curl >/dev/null || die "curl not found"
case "$TIMEOUT" in ''|*[!0-9]*) die "--timeout must be a number of seconds" ;; esac
mkdir -p "$OUTPUT"

RUN="sbk-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')"
CREATED_NS=""
PF_PID=""
WORK=$(mktemp -d)

# A pod on a node that is not Ready never finishes terminating (no kubelet
# confirms it), and it would keep the run's namespace Terminating forever.
# Force-delete the run's pods on such nodes: all pods of a namespace this run
# created, otherwise only pods whose name carries the run's name.
release_stuck_pods() {
    local notready pod node
    notready=" $(k get nodes -o jsonpath='{range .items[*]}{.metadata.name}{" "}{range .status.conditions[?(@.type=="Ready")]}{.status}{end}{"\n"}{end}' 2>/dev/null \
        | awk '$2 != "True" { printf "%s ", $1 }')"
    [ "$notready" = " " ] && return 0
    k -n "$NAMESPACE" get pods -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.nodeName}{"\n"}{end}' 2>/dev/null \
        | while read -r pod node; do
            [ -n "$node" ] || continue
            case "$notready" in *" $node "*) ;; *) continue ;; esac
            if [ -n "$CREATED_NS" ] || case "$pod" in *"$RUN"*) true ;; *) false ;; esac; then
                log "Force-deleting pod $pod on node $node, which is not Ready"
                k -n "$NAMESPACE" delete pod "$pod" --grace-period=0 --force --ignore-not-found >/dev/null 2>&1
            fi
        done
    return 0
}

cleanup() {
    local rc=$?
    set +e
    stop_bg "${PF_PID:-}"
    stop_bg "${PROXY_PID:-}"
    if [ -n "${NAMESPACE:-}" ]; then
        log "Removing the run's objects"
        k -n "$NAMESPACE" delete job,service,serviceaccount,role,rolebinding,secret \
            -l "app.kubernetes.io/name=$RUN" --ignore-not-found --wait=false >/dev/null 2>&1
        k delete clusterrolebinding,clusterrole -l "app.kubernetes.io/name=$RUN" \
            --ignore-not-found --wait=false >/dev/null 2>&1
        release_stuck_pods
        if [ -n "$CREATED_NS" ]; then
            k delete namespace "$NAMESPACE" --ignore-not-found --wait=false >/dev/null 2>&1
        fi
    fi
    rm -rf "$WORK"
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# --- preflight -------------------------------------------------------------
k version >/dev/null 2>&1 || k get --raw /version >/dev/null || die "cannot reach the cluster with kubectl"
for check in "create clusterroles" "create clusterrolebindings" "create jobs" "create secrets"; do
    # shellcheck disable=SC2086
    if [ "$(k auth can-i $check 2>/dev/null || true)" != "yes" ]; then
        die "missing permission: $check (cluster-admin is needed to set up the collection)"
    fi
done

if [ -z "$NAMESPACE" ]; then
    NAMESPACE=$RUN
fi
# The node agents use hostPID and a hostPath mount of /: Pod Security
# admission must allow privileged pods in the run's namespace, or the agent
# DaemonSet creates no pods and the bundle has no node data.
PSA_LABELS="pod-security.kubernetes.io/enforce=privileged pod-security.kubernetes.io/audit=privileged pod-security.kubernetes.io/warn=privileged"
if k get namespace "$NAMESPACE" >/dev/null 2>&1; then
    log "Using the existing namespace $NAMESPACE (it is kept afterwards)"
    enforce=$(k get namespace "$NAMESPACE" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}' 2>/dev/null || true)
    case "$enforce" in
        baseline|restricted)
            log "WARNING: namespace $NAMESPACE enforces the '$enforce' Pod Security level; the node agents will be rejected." \
                "Label it pod-security.kubernetes.io/enforce=privileged or let the script create its own namespace." ;;
    esac
else
    k create namespace "$NAMESPACE" >/dev/null
    CREATED_NS=1
    # shellcheck disable=SC2086
    k label namespace "$NAMESPACE" "app.kubernetes.io/name=$RUN" $PSA_LABELS >/dev/null
fi

# --- manifest ---------------------------------------------------------------
manifest=$(cat "$MANIFEST")
# drop the Namespace document: the namespace is handled above
manifest=$(printf '%s\n' "$manifest" | awk '
    function flush() { if (doc != "" && !ns) printf "%s", doc; doc = ""; ns = 0 }
    /^---$/ { flush(); print; next }
    /^kind: Namespace$/ { ns = 1 }
    { doc = doc $0 "\n" }
    END { flush() }')

namespaces=""
existing=" $(k get namespaces -o jsonpath='{range .items[*]}{.metadata.name}{" "}{end}' 2>/dev/null || true) "
for ns in $WANTED_NAMESPACES; do
    case "$existing" in *" $ns "*) namespaces="$namespaces,$ns" ;; esac
done
for ns in $existing; do
    # Rancher cluster namespaces on the management cluster
    if printf '%s' "$ns" | grep -Eq '^c-(m-)?[a-z0-9]{5,8}$'; then
        namespaces="$namespaces,$ns"
    fi
done
namespaces=${namespaces#,}
[ -n "$namespaces" ] || namespaces="default,kube-system"

# RBAC: the cluster's listable resources outside the core group, without the
# excluded credential types and subresource-only groups.
if [ -z "$STATIC_RULES" ]; then
    if k api-resources --verbs=list -o name > "$WORK/resources" 2>"$WORK/discovery-errors" || [ -s "$WORK/resources" ]; then
        excl=" $EXCLUDED "
        skip=" $SUBRESOURCE_ONLY_GROUPS "
        rules=$(awk -F. -v excl="$excl" -v skip="$skip" '
            NF > 1 {
                res = $1; grp = substr($0, length($1) + 2)
                if (index(excl, " " $0 " ") || index(skip, " " grp " ")) next
                if (!(grp in seen)) { seen[grp] = 1; order[++n] = grp }
                list[grp] = list[grp] (list[grp] == "" ? "" : ", ") res
            }
            END {
                # sorted output keeps the role stable between runs
                for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (order[j] < order[i]) { t = order[i]; order[i] = order[j]; order[j] = t }
                for (i = 1; i <= n; i++) {
                    printf "  - apiGroups: [\"%s\"]\n    resources: [%s]\n    verbs: [get, list]\n", order[i], list[order[i]]
                }
            }' "$WORK/resources")
        if [ -n "$rules" ]; then
            printf '%s\n' "$rules" > "$WORK/rules"
            manifest=$(printf '%s\n' "$manifest" | awk -v f="$WORK/rules" '
                /# BEGIN-GROUP-RULES/ { while ((getline l < f) > 0) print l; skip = 1; next }
                /# END-GROUP-RULES/ { skip = 0; next }
                !skip { print }')
            log "RBAC: $(printf '%s\n' "$rules" | grep -c apiGroups) API groups from discovery"
        fi
        if [ -s "$WORK/discovery-errors" ]; then
            log "Partial API discovery (those groups are not collected): $(head -c 300 "$WORK/discovery-errors")"
        fi
    else
        log "API discovery failed, using the manifest's fixed group list"
    fi
fi

# Placement of the manager: only on Linux nodes that are Ready and not under
# disk or PID pressure (a dead node would hang the run, and its pod would block
# the namespace deletion), tolerating those nodes' own taints but never the
# node.kubernetes.io/* condition taints. Cordoned nodes stay allowed: this is
# the tool for clusters in trouble. Without a node list, the manifest's fixed
# tolerations apply.
if k get nodes -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.metadata.labels.kubernetes\.io/os}{"\t"}{range .status.conditions[*]}{.type}={.status},{end}{"\t"}{range .spec.taints[*]}{.key}{" "}{end}{"\n"}{end}' > "$WORK/nodes" 2>/dev/null \
    && [ -s "$WORK/nodes" ]; then
    awk -F'\t' '
        {
            ok = ($2 == "" || $2 == "linux") && index($3, "Ready=True,") && !index($3, "DiskPressure=True,") && !index($3, "PIDPressure=True,")
            if (ok) print "node", $1
            else {
                why = ($2 != "" && $2 != "linux") ? $2 : (!index($3, "Ready=True,") ? "not Ready" : "under resource pressure")
                print "skip", $1, why
            }
            if (ok) { n = split($4, t, " "); for (i = 1; i <= n; i++) if (t[i] !~ /^node\.kubernetes\.io\//) print "taint", t[i] }
        }' "$WORK/nodes" | sort -u > "$WORK/placement"
    targets=$(awk '$1 == "node" { print $2 }' "$WORK/placement")
    skipped=$(awk '$1 == "skip" { printf "%s%s (%s)", sep, $2, substr($0, index($0, $3)); sep = ", " }' "$WORK/placement")
    [ -n "$skipped" ] && log "Nodes that cannot run the manager: $skipped"
    [ -n "$targets" ] || die "no node can run the collector: $skipped"
    {
        if [ "$(printf '%s\n' "$targets" | wc -l)" -le 100 ]; then
            echo "      affinity:"
            echo "        nodeAffinity:"
            echo "          requiredDuringSchedulingIgnoredDuringExecution:"
            echo "            nodeSelectorTerms:"
            # one term per node: a field selector takes a single value
            for n in $targets; do
                printf '              - matchFields:\n                  - key: metadata.name\n                    operator: In\n                    values: ["%s"]\n' "$n"
            done
        fi
        echo "      tolerations:"
        echo "        - key: node.kubernetes.io/unschedulable"
        echo "          operator: Exists"
        echo "          effect: NoSchedule"
        # each key once: a node's own taint may repeat a fixed one
        for key in $( { printf '%s\n' node-role.kubernetes.io/control-plane node-role.kubernetes.io/master node-role.kubernetes.io/etcd CriticalAddonsOnly
                awk '$1 == "taint" { print $2 }' "$WORK/placement"; } | awk '!seen[$0]++'); do
            printf '        - key: "%s"\n          operator: Exists\n' "$key"
        done
    } > "$WORK/placement.yaml"
    manifest=$(printf '%s\n' "$manifest" | awk -v f="$WORK/placement.yaml" '
        /# BEGIN-PLACEMENT/ { while ((getline l < f) > 0) print l; skip = 1; next }
        /# END-PLACEMENT/ { skip = 0; next }
        !skip { print }')
fi

manifest=${manifest//"$DEFAULT_IMAGE"/$IMAGE}
manifest=${manifest//"$TEMPLATE_NAME"/$RUN}
manifest=$(printf '%s\n' "$manifest" | sed \
    -e "s#^\(  *namespace: \)$RUN\$#\1$NAMESPACE#" \
    -e "s#^\(  *value: \)default,kube-system,cattle-system,.*#\1$namespaces#" \
    -e "s#^\(  *value: \)10m\$#\1$NODE_TIMEOUT#")
printf '%s\n' "$manifest" > "$WORK/manifest.yaml"

# --- run ---------------------------------------------------------------------
# The token goes through a private file, never a command line.
umask 077
head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$WORK/token"
k -n "$NAMESPACE" create secret generic "$RUN-token" --from-file=token="$WORK/token" >/dev/null
k -n "$NAMESPACE" label secret "$RUN-token" "app.kubernetes.io/name=$RUN" >/dev/null
printf 'X-Support-Bundle-Token: %s\n' "$(cat "$WORK/token")" > "$WORK/header"

log "Starting run $RUN in namespace $NAMESPACE with $IMAGE"
k apply -f "$WORK/manifest.yaml" >/dev/null

# /status needs the run's token. kubectl get --raw cannot send a header, so
# status is read through a local "kubectl proxy" with curl and the token
# header. The proxy listens on a unix socket in the private work directory
# (not a TCP port any local process could use with the caller's kubeconfig
# rights) and accepts only the status path. Only if kubectl proxy cannot
# start is the token a query parameter on this machine's kubectl command
# line (as for the fallback download).
STATUS_PATH="/api/v1/namespaces/$NAMESPACE/services/http:$RUN:8080/proxy/status"
PROXY_SOCK=""
start_api_proxy() {
    local sock="$WORK/proxy.sock" i
    k_bg proxy "--unix-socket=$sock" "--accept-paths=^$(printf '%s' "$STATUS_PATH" | sed 's/[.]/\\./g')\$" \
        > "$WORK/proxy.out" 2>&1
    PROXY_PID=$!
    for i in $(seq 1 10); do
        if [ -S "$sock" ]; then
            PROXY_SOCK=$sock
            return 0
        fi
        kill -0 "$PROXY_PID" 2>/dev/null || break
        sleep 1
    done
    stop_bg "$PROXY_PID"
    PROXY_PID=""
    log "kubectl proxy did not start; the token is passed as a query parameter on the local kubectl command line"
    return 1
}
get_status() {
    if [ -n "$PROXY_SOCK" ]; then
        curl --fail --silent --max-time 30 --unix-socket "$PROXY_SOCK" -H "@$WORK/header" "http://localhost$STATUS_PATH"
    else
        k get --raw "$STATUS_PATH?token=$(cat "$WORK/token")"
    fi
}
start_api_proxy || true
field() { printf '%s' "$2" | sed -n "s/.*\"$1\":\"\{0,1\}\([^\",}]*\).*/\1/p"; }

deadline=$(( $(date +%s) + TIMEOUT ))
last=""
status=""
while :; do
    [ "$(date +%s)" -lt "$deadline" ] || die "timed out after ${TIMEOUT}s waiting for the bundle"
    failed=$(k -n "$NAMESPACE" get job "$RUN" -o jsonpath='{.status.failed}' 2>/dev/null || true)
    if [ -n "$failed" ] && [ "$failed" != "0" ]; then
        log "The manager failed; its last log lines:"
        k -n "$NAMESPACE" logs "job/$RUN" --tail=30 >&2 2>/dev/null || true
        die "collection failed"
    fi
    waiting=$(k -n "$NAMESPACE" get pods -l "app.kubernetes.io/name=$RUN" \
        -o jsonpath='{.items[0].status.containerStatuses[0].state.waiting.reason}' 2>/dev/null || true)
    case "$waiting" in
        ErrImagePull|ImagePullBackOff|InvalidImageName|CreateContainerConfigError|CrashLoopBackOff)
            die "the manager pod cannot start: $waiting (image $IMAGE)" ;;
    esac
    status=$(get_status 2>/dev/null || true)
    if [ -n "$status" ]; then
        phase=$(field Phase "$status")
        progress=$(field Progress "$status")
        if [ "$phase/$progress" != "$last" ]; then
            log "phase: ${phase:-?} (${progress:-0}%)"
            last="$phase/$progress"
        fi
        if [ "$(field Error "$status")" = "true" ]; then
            die "the manager reported an error: $(field ErrorMessage "$status")"
        fi
        [ "$phase" = "done" ] && break
    fi
    sleep 5
done

file=$(field FileName "$status")
size=$(field FileSize "$status")
findings=$(field SecretScanFindings "$status")
[ -n "$file" ] || file="$RUN.zip"
file=$(basename "$file")
target="$OUTPUT/$file"

download_pf() {
    local port_file="$WORK/pf.out" port="" i
    k_bg -n "$NAMESPACE" port-forward "service/$RUN" :8080 > "$port_file" 2>&1
    PF_PID=$!
    for i in $(seq 1 30); do
        port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$port_file" | head -n 1)
        [ -n "$port" ] && break
        kill -0 "$PF_PID" 2>/dev/null || return 1
        sleep 1
    done
    [ -n "$port" ] || return 1
    curl --fail --silent --show-error --max-time 1800 -H "@$WORK/header" \
        -o "$target" "http://127.0.0.1:$port/bundle"
}

log "Downloading $file"
if ! download_pf; then
    log "port-forward failed, downloading through the API service proxy instead"
    # The token is then a query parameter on this machine's kubectl command line.
    k get --raw "/api/v1/namespaces/$NAMESPACE/services/http:$RUN:8080/proxy/bundle?token=$(cat "$WORK/token")" > "$target" \
        || die "download failed"
fi

actual=$(wc -c < "$target" | tr -d ' ')
if [ -n "$size" ] && [ "$size" != "$actual" ]; then
    die "downloaded $actual bytes, expected $size; the file $target is incomplete"
fi
log "Saved $target ($actual bytes)"
node_errors=$(printf '%s' "$status" | sed -n 's/.*"NodeErrors":\[\(.*\)\].*/\1/p')
if [ -n "$node_errors" ]; then
    log "WARNING: node data is incomplete: $node_errors"
fi
if [ -n "$findings" ] && [ "$findings" != "0" ]; then
    log "WARNING: the secret scan found $findings credential-shaped strings; see secret-scan.txt in the bundle before sharing it"
fi
