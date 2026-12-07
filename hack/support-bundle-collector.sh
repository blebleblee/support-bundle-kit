#!/bin/bash -x
# Node agent entry point. Collects node data with the right collector, zips it
# and uploads it to the manager. It must never crash-loop: a container restart
# would redo the whole (possibly heavy) collection on every node.

HOST_PATH=${SUPPORT_BUNDLE_HOST_PATH:-/}
OUTPUT_DIR=${SUPPORT_BUNDLE_CACHE_PATH:-/tmp/support-bundle}

UPLOAD_RETRIES=${SUPPORT_BUNDLE_UPLOAD_RETRIES:-10}
UPLOAD_RETRY_DELAY=${SUPPORT_BUNDLE_UPLOAD_RETRY_DELAY:-5}
# Time limit of one upload attempt in seconds; 0: none.
UPLOAD_MAX_TIME=${SUPPORT_BUNDLE_UPLOAD_MAX_TIME:-0}

# The script is PID 1 of the agent container: bash ignores SIGTERM there unless
# it is trapped, and defers traps while a foreground child runs. Without this,
# every agent is SIGKILLed when the manager deletes the DaemonSet and its pod
# ends as "Error". Children run in the background and are waited for, so the
# trap fires at once; it stops the running child and exits cleanly.
CHILD=""
on_term() {
    echo "Stopping: the manager removed the agents"
    [ -n "$CHILD" ] && kill -TERM "$CHILD" 2>/dev/null && wait "$CHILD" 2>/dev/null
    [ -n "${HEADER_FILE:-}" ] && rm -f "$HEADER_FILE"
    exit 0
}
trap on_term TERM INT

# Runs a command in the background and waits for it, so SIGTERM is handled
# promptly. Returns the command's exit status.
run_waited() {
    "$@" &
    CHILD=$!
    wait "$CHILD"
    local rc=$?
    CHILD=""
    return $rc
}

idle_forever() {
    # Tests run the agent synchronously.
    [ -n "${SUPPORT_BUNDLE_AGENT_NO_IDLE:-}" ] && exit 0
    # Keep the pod Running until the manager deletes the DaemonSet.
    while true; do run_waited sleep 3600; done
}

if [ -z "$SUPPORT_BUNDLE_MANAGER_URL" ]; then
    echo "Environment variable SUPPORT_BUNDLE_MANAGER_URL is not defined"
    idle_forever
fi

[ ! -e "${OUTPUT_DIR}" ] && mkdir -p "$OUTPUT_DIR"

NODE_NAME=${SUPPORT_BUNDLE_NODE_NAME:-$(cat "${HOST_PATH}/etc/hostname" 2>/dev/null)}
# never let BUNDLE_DIR collapse to OUTPUT_DIR (it is removed after zipping)
NODE_NAME=$(printf '%s' "$NODE_NAME" | tr -cd 'A-Za-z0-9._-')
[ -z "$NODE_NAME" ] && NODE_NAME="unknown-node"
BUNDLE_DIR="${OUTPUT_DIR}/${NODE_NAME}"

mkdir -p "${BUNDLE_DIR}"

# Collectors already run on this node; each runs at most once.
RAN_COLLECTORS=" "

have_collector() {
    [ -x "$(which "$1" 2>/dev/null)" ]
}

run_collector() {
    local col=$1
    case "$RAN_COLLECTORS" in
        *" $col "*)
            echo "Collector $col already ran, skipping"
            return 0
            ;;
    esac
    if ! have_collector "$col"; then
        echo "Collector $col not found, skipping"
        return 0
    fi
    RAN_COLLECTORS="${RAN_COLLECTORS}${col} "
    echo "Running collector: $col"
    # Collectors (and supportconfig, which records the environment) never
    # see the upload token.
    run_waited env -u SUPPORT_BUNDLE_ACCESS_TOKEN "$col" "$HOST_PATH" "$BUNDLE_DIR" || echo "Collector $col exited with $?"
}

is_harvester_node() {
    [ -f "${HOST_PATH}/etc/harvester-release.yaml" ]
}

# Determine OS ID
OS_ID=""
if [ -f "${HOST_PATH}/etc/os-release" ]; then
    OS_ID=$(bash -c "source ${HOST_PATH}/etc/os-release && echo \$ID" 2>/dev/null)
fi

# select_by_os runs one collector, chosen as it always was: the one named
# by SUPPORT_BUNDLE_COLLECTOR, else collector-<os-id>, where the SUSE IDs
# (SLE Micro, SL Micro, SLES) use collector-sle-micro-rancher (Harvester).
select_by_os() {
    local os_collector id
    if [ -n "${SUPPORT_BUNDLE_COLLECTOR:-}" ]; then
        os_collector="collector-$SUPPORT_BUNDLE_COLLECTOR"
    else
        if [ -z "$OS_ID" ]; then
            echo "Unable to determine OS ID"
            return 0
        fi
        os_collector="collector-$OS_ID"
        for id in sle-micro-rancher sl-micro sles; do
            if [ "$OS_ID" = "$id" ]; then
                os_collector="collector-sle-micro-rancher"
                break
            fi
        done
    fi
    echo "OS_COLLECTOR=${os_collector}"
    if have_collector "$os_collector"; then
        run_collector "$os_collector"
    else
        echo "No OS collector found"
    fi
}

# Collection mode with SUPPORT_BUNDLE_NODE_COLLECTORS=auto, from the
# manager's --collector-mode: "harvester" (full collection with
# supportconfig) or "light" (read-only host mount, small memory limit).
COLLECTOR_MODE=${SUPPORT_BUNDLE_COLLECTOR_MODE:-light}

# Whether the full Harvester collection (supportconfig) may run here.
harvester_collection_allowed() {
    [ "$COLLECTOR_MODE" = "harvester" ] || [ "${SUPPORT_BUNDLE_NODE_SUPPORTCONFIG:-false}" = "true" ]
}

# Light mode on a Harvester node: keep the release information.
copy_harvester_release_info() {
    local dst="${BUNDLE_DIR}/configs/etc"
    mkdir -p "$dst"
    local f
    for f in harvester-release.yaml os-release; do
        [ -f "${HOST_PATH}/etc/$f" ] && cp "${HOST_PATH}/etc/$f" "$dst/" 2>/dev/null
    done
    return 0
}

# select_auto (SUPPORT_BUNDLE_NODE_COLLECTORS=auto) picks the collectors by
# what the node runs:
# - Harvester nodes in harvester mode (or with supportconfig requested):
#   collector-harvester
# - Harvester nodes in light mode: the generic collector plus release info
# - a dedicated collector-<os-id> if one exists (e.g. k3os), except the
#   SLE Micro wrapper which is Harvester specific
# - otherwise the generic RKE2/K3s collector
# then the collectors named by SUPPORT_BUNDLE_COLLECTOR, or else
# collector-longhorn on non-Harvester nodes with Longhorn logs.
select_auto() {
    local primary col col_bin
    if is_harvester_node && harvester_collection_allowed; then
        primary="collector-harvester"
    elif is_harvester_node; then
        primary="collector-rke2"
        copy_harvester_release_info
    elif [ -n "$OS_ID" ] && [ "$OS_ID" != "sle-micro-rancher" ] && [ "$OS_ID" != "sl-micro" ] && [ "$OS_ID" != "sles" ] \
        && have_collector "collector-$OS_ID"; then
        primary="collector-$OS_ID"
    else
        primary="collector-rke2"
    fi
    run_collector "$primary"

    if [ -n "${SUPPORT_BUNDLE_COLLECTOR:-}" ]; then
        IFS=',' read -ra EXTRA_COLLECTORS <<< "$SUPPORT_BUNDLE_COLLECTOR"
        for col in "${EXTRA_COLLECTORS[@]}"; do
            col=$(echo "$col" | tr -d '[:space:]')
            [ -z "$col" ] && continue
            case "$col" in
                collector-*) col_bin="$col" ;;
                *) col_bin="collector-$col" ;;
            esac
            if { [ "$col_bin" = "collector-harvester" ] || [ "$col_bin" = "collector-sle-micro-rancher" ]; }; then
                if ! is_harvester_node; then
                    echo "Skipping $col_bin: this is not a Harvester node"
                    continue
                fi
                if ! harvester_collection_allowed; then
                    echo "Skipping $col_bin: the manager runs in $COLLECTOR_MODE mode"
                    continue
                fi
            fi
            run_collector "$col_bin"
        done
    elif ! is_harvester_node && { [ -d "${HOST_PATH}/var/log/longhorn" ] || [ -n "${LONGHORN_LOG_PATH:-}" ]; }; then
        # Longhorn logs present on this node. Harvester nodes are left out:
        # their own collector covers Longhorn.
        run_collector "collector-longhorn"
    fi
}

if [ "${SUPPORT_BUNDLE_NODE_COLLECTORS:-}" = "auto" ]; then
    select_auto
else
    select_by_os
fi

cd "${OUTPUT_DIR}" || idle_forever
rm -f node_bundle.zip
if ! zip -qr node_bundle.zip "$(basename "${BUNDLE_DIR}")"; then
    echo "Failed to zip node bundle"
fi
# The zip holds everything now; free the space on the node.
rm -rf "${BUNDLE_DIR}"

if [ -f node_bundle.zip ]; then
    # The access token goes in a header read from a private file, so it never
    # shows up in the process list of the (hostPID) node. xtrace is paused
    # while it is written so it does not reach the pod log either.
    HEADER_FILE=$(mktemp)
    chmod 600 "$HEADER_FILE"
    echo "Content-Type: application/zip" > "$HEADER_FILE"
    case $- in *x*) XTRACE_WAS_ON=1 ;; *) XTRACE_WAS_ON= ;; esac
    { set +x; } 2>/dev/null
    if [ -n "${SUPPORT_BUNDLE_ACCESS_TOKEN:-}" ]; then
        printf 'X-Support-Bundle-Token: %s\n' "$SUPPORT_BUNDLE_ACCESS_TOKEN" >> "$HEADER_FILE"
    fi
    if [ -n "$XTRACE_WAS_ON" ]; then set -x; fi
    if run_waited curl --fail --silent --show-error \
        --retry "$UPLOAD_RETRIES" --retry-all-errors --retry-delay "$UPLOAD_RETRY_DELAY" \
        --connect-timeout 10 --max-time "$UPLOAD_MAX_TIME" \
        -X POST -H "@${HEADER_FILE}" \
        -T node_bundle.zip "${SUPPORT_BUNDLE_MANAGER_URL}/nodes/${NODE_NAME}"; then
        rm -f "$HEADER_FILE"
        echo "Node bundle uploaded"
        rm -f node_bundle.zip
    else
        rm -f "$HEADER_FILE"
        echo "Failed to upload the node bundle to ${SUPPORT_BUNDLE_MANAGER_URL} after retries; the manager will report this node as timed out"
    fi
fi

idle_forever
