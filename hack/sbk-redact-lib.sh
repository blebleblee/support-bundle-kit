#!/bin/bash
# Shared helpers for node collectors: credential redaction and bounded copies.
# Sourced by collector-rke2 and collector-longhorn. Must stay bash 3.2
# compatible (macOS test hosts) and must fail closed: a file that cannot be
# masked is removed and listed, never shipped.
#
# Masking is turned on by the manager's --redact, which sets
# SUPPORT_BUNDLE_REDACT=true in the agent's environment. Without it the
# sbk_mask_* functions leave files as they are.

# Keys whose values are credentials (matched case-insensitively against the key).
SBK_SENSITIVE_KEY_RE='(token|secret|passw(or)?d|passphrase|etcd-s3-access-key|etcd-s3-secret-key|etcd-s3-session-token|datastore-endpoint|identitytoken|^auth$|^authorization$|(access|private|api|secret)[-_]?key|[-_]key$)'

# Max bytes kept from a single copied host log.
SBK_LOG_CAP_BYTES=${SBK_LOG_CAP_BYTES:-52428800}
# Config files bigger than this are not copied.
SBK_CONFIG_MAX_BYTES=${SBK_CONFIG_MAX_BYTES:-5242880}

sbk_redact_enabled() {
    [ "${SUPPORT_BUNDLE_REDACT:-false}" = "true" ]
}

sbk_note() {
    echo "[support-bundle] $*" >&2
}

sbk_file_size() {
    wc -c < "$1" 2>/dev/null | tr -d ' '
}

# sbk_copy_capped SRC DST: copy at most SBK_LOG_CAP_BYTES (the newest bytes).
# Compressed files cannot be cut, so they are copied only when small enough.
sbk_copy_capped() {
    local src=$1 dst=$2 size
    [ -f "$src" ] || return 0
    case "$src" in
        *.gz|*.xz|*.bz2|*.zst)
            size=$(sbk_file_size "$src")
            if [ -n "$size" ] && [ "$size" -le "$SBK_LOG_CAP_BYTES" ]; then
                cp "$src" "$dst" 2>/dev/null || rm -f "$dst"
            else
                sbk_note "skipping $(basename "$src"): $size bytes exceeds the cap"
            fi
            ;;
        *)
            tail -c "$SBK_LOG_CAP_BYTES" "$src" > "$dst" 2>/dev/null || rm -f "$dst"
            ;;
    esac
}

# sbk_copy_newest N DST_DIR GLOB...: copy the N most recently modified files
# matching the globs into DST_DIR, each capped with sbk_copy_capped.
sbk_copy_newest() {
    local n=$1 dst=$2 f
    shift 2
    # shellcheck disable=SC2012
    ls -1t "$@" 2>/dev/null | head -n "$n" | while IFS= read -r f; do
        [ -f "$f" ] && sbk_copy_capped "$f" "$dst/$(basename "$f")"
    done
}

# sbk_mask_text FILE: line based masking for files yq cannot parse (INI/env,
# conf, toml): key = value / key=value / key: value, CLI flags and list items
# (oidc-client-secret=...), and credentials embedded in URLs.
sbk_mask_text() {
    sbk_redact_enabled || return 0
    local f=$1
    local keys='[A-Za-z0-9_.-]*(token|secret|passw(or)?d|passphrase|identitytoken|session-token|datastore-endpoint|(access|private|api|secret)[-_]?key)[A-Za-z0-9_.-]*'
    sed -E -i.sbkbak \
        -e 's#(^[[:space:]]*-?[[:space:]]*"?'"$keys"'"?[[:space:]]*:[[:space:]]*).+$#\1"***"#I' \
        -e 's#(^[[:space:]]*-?[[:space:]]*"?auth"?[[:space:]]*[:=][[:space:]]*).+$#\1"***"#I' \
        -e 's#(^[[:space:]]*"?authorization"?[[:space:]]*[:=][[:space:]]*).+$#\1"***"#I' \
        -e 's#(^[[:space:]]*"?[A-Za-z0-9_.-]*[-_]key"?[[:space:]]*[:=][[:space:]]*)([^/[:space:]"][^[:space:]]*|"[^/][^"]*")[[:space:]]*$#\1"***"#I' \
        -e 's#(^[[:space:]]*'"$keys"'[[:space:]]*=[[:space:]]*).+$#\1***#I' \
        -e 's#((Bearer|Basic)[[:space:]]+)[A-Za-z0-9._~+/=-]{8,}#\1***#Ig' \
        -e 's#('"$keys"'=)[^[:space:],"'"'"']+#\1***#Ig' \
        -e 's#(://)[^/@[:space:]:]+:[^/@[:space:]]+@#\1***:***@#g' \
        "$f" && rm -f "$f.sbkbak"
}

# sbk_mask_yaml FILE: structural masking with yq. Map values of credential
# keys are masked (paths are kept), and inside every string value
# key=value flags, URL credentials and credential lines of block scalars are
# masked. Without yq, or when yq cannot parse the file, the file is removed:
# a line based pass would mangle YAML (booleans, block scalars) and could
# still miss credentials, so it is not used for YAML.
sbk_mask_yaml() {
    sbk_redact_enabled || return 0
    local f=$1
    if ! command -v yq >/dev/null 2>&1; then
        sbk_note "yq not available, not shipping $(basename "$f")"
        rm -f "$f"
        return 1
    fi
    export SBK_HEADER="Note: this file is re-formatted and redacted by support-bundle-kit collector."
    if ! yq e -i '
        (.. | select(tag == "!!map")) |= with_entries(
            if (.key | test("(?i)'"$SBK_SENSITIVE_KEY_RE"'")) and
               (.value | tag == "!!str") and
               ((.value | test("^/")) | not)
            then .value = "***" else . end
        )
        | (.. | select(tag == "!!str")) |= (
            sub("(?i)(?P<k>[A-Za-z0-9_.-]*(token|secret|passw(or)?d|passphrase|(access|private|api|secret)[-_]?key)[A-Za-z0-9_.-]*=)[^\\s,]+"; "${k}***")
            | sub("(?P<s>://)[^/@\\s:]+:[^/@\\s]+@"; "${s}***:***@")
            | sub("(?im)^(?P<k>\\s*[A-Za-z0-9_.-]*(token|secret|passw(or)?d)[A-Za-z0-9_.-]*\\s*:\\s*).+$"; "${k}***")
        )
        | . headComment = strenv(SBK_HEADER)' "$f" 2>/dev/null; then
        unset SBK_HEADER
        sbk_note "yq could not parse $(basename "$f"), not shipping it"
        rm -f "$f"
        return 1
    fi
    unset SBK_HEADER
}

# sbk_copy_config_tree SRC_DIR DST_DIR: copy config files from SRC_DIR,
# masking every file (with redaction on). Credential-only files (kubeconfigs, connection info,
# JSON/env files, node passwords) and files that cannot be masked are skipped
# and listed in skipped-files.txt.
sbk_copy_config_tree() {
    local src=$1 dst=$2
    [ -d "$src" ] || return 0
    mkdir -p "$dst"
    local f rel name size target
    find "$src" -type f 2>/dev/null | while IFS= read -r f; do
        rel=${f#"$src"/}
        name=$(basename "$f")
        case "$name" in
            rke2.yaml|k3s.yaml|*kubeconfig*|*.kubeconfig|rancher2_connection_info.json|password|*.json|*.env|*.key|*.pem|*.crt|*.p12|token|*token*)
                echo "$rel" >> "$dst/skipped-files.txt"
                continue
                ;;
            *.yaml|*.yml)
                ;;
            *.conf|*.toml|*.cfg|*.ini)
                ;;
            *)
                echo "$rel" >> "$dst/skipped-files.txt"
                continue
                ;;
        esac
        size=$(sbk_file_size "$f")
        if [ -n "$size" ] && [ "$size" -gt "$SBK_CONFIG_MAX_BYTES" ]; then
            echo "$rel (too large)" >> "$dst/skipped-files.txt"
            continue
        fi
        target="$dst/$rel"
        mkdir -p "$(dirname "$target")"
        cp "$f" "$target" 2>/dev/null || continue
        chmod 0644 "$target" 2>/dev/null || true
        case "$name" in
            *.yaml|*.yml)
                sbk_mask_yaml "$target" || echo "$rel (could not be masked)" >> "$dst/skipped-files.txt"
                ;;
            *)
                if ! sbk_mask_text "$target"; then
                    rm -f "$target" "$target.sbkbak"
                    echo "$rel (could not be masked)" >> "$dst/skipped-files.txt"
                fi
                ;;
        esac
    done
}

# sbk_shape_sed [SED-ARGS] FILE: sed -E for credentials recognisable by
# their shape alone (what the secret scan reports): private key bodies on one
# line, Rancher API and kubeconfig tokens (the secret after the name), JWTs
# and AWS access key IDs.
SBK_PEM_BEGIN='-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----'
SBK_PEM_END='-----END [A-Z0-9 ]*PRIVATE KEY-----'
sbk_shape_sed() {
    sed -E \
        -e "s#($SBK_PEM_BEGIN)(.*)($SBK_PEM_END)#\\1***\\3#g" \
        -e "/$SBK_PEM_END/!s#($SBK_PEM_BEGIN)[[:space:]]*[^[:space:]].*\$#\\1***#" \
        -e 's#((token-[a-z0-9]{5}|kubeconfig-u(ser)?-[a-z0-9]+):)[a-z0-9]{50,64}#\1***#g' \
        -e 's#eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}#***#g' \
        -e 's#(^|[^A-Za-z0-9])(AKIA|ASIA)[A-Z0-9]{16}([^A-Za-z0-9]|$)#\1***\3#g' \
        "$@"
}

# SBK_LOG_PREFIX: an RFC3339 timestamp (with the "stdout F " stream and tag
# of a CRI pod log file) or a syslog/journal header before a log line
# ("Dec  5 10:00:00 host app[1]: "), then an optional klog header
# ("I1205 10:00:00.000000  1 x.go:1] "), so the lines of a logged private
# key are recognised after it.
SBK_LOG_PREFIX='(([0-9]{4}-[0-9]{2}-[0-9]{2}[T ][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:?[0-9]{2})?[[:space:]]+((stdout|stderr) [FP] )?|[A-Z][a-z]{2} [ 0-9][0-9] [0-9]{2}:[0-9]{2}:[0-9]{2} [^[:space:]]+ [^[:space:]:]+: )?([IWEF][0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]+[[:space:]]+[0-9]+ [^][:space:]]+\] )?)'
# SBK_DURATION: a Go duration (24h, 2m0s) after a flag is kept.
SBK_DURATION='([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h|d))+([[:space:]]|$)'

# sbk_mask_processes FILE: mask credential-looking arguments in ps output:
# --password=x / --token x, URL credentials (also redis://:pass@),
# TOKEN=x / -Dx.password=x / --from-literal=password=x assignments, curl
# -u/--user user:pass, Authorization: Bearer|Basic x, the attached
# -p<password> of MySQL/MariaDB clients and sshpass -p <password>.
sbk_mask_processes() {
    sbk_redact_enabled || return 0
    local f=$1 keep=$'\036'
    sbk_shape_sed -i.sbkbak "$f" && rm -f "$f.sbkbak" || { rm -f "$f" "$f.sbkbak"; return 1; }
    sed -E -i.sbkbak \
        -e 's#(--?[A-Za-z0-9_.-]*[= ])('"$SBK_DURATION"')#\1'"$keep"'\2#g' \
        -e 's#(--?[A-Za-z0-9_.-]*(token|secret|passw(or)?d|access-key|secret-key|api-key|apikey|credential)[A-Za-z0-9_.-]*[= ])[^[:space:]'"$keep"'][^[:space:]]*#\1***#Ig' \
        -e "s#$keep##g" \
        -e 's#(://)[^/@[:space:]:]*:[^/@[:space:]]+@#\1***:***@#g' \
        -e 's#([A-Z_]*(TOKEN|SECRET|PASSWORD|PASSWD)[A-Z_]*=)[^[:space:]]+#\1***#g' \
        -e 's#((^|[^A-Za-z0-9_.-])[A-Za-z0-9_.-]*(token|secret|passw(or)?d|passphrase)=)[^[:space:]*][^[:space:]]*#\1***#Ig' \
        -e 's#([[:space:]](-u|--user)[[:space:]=]+)[^[:space:]:]+:[^[:space:]]+#\1***:***#g' \
        -e 's#((Bearer|Basic)[[:space:]]+)[A-Za-z0-9._~+/=-]+#\1***#Ig' \
        -e '/(mysql|mysqladmin|mysqldump|mariadb|mariadb-dump)([[:space:]]|$)/ s#([[:space:]]-p)[^[:space:]]+#\1***#g' \
        -e '/sshpass/ s#([[:space:]]-p[[:space:]]*)[^-[:space:]*][^[:space:]]*#\1***#' \
        "$f" && rm -f "$f.sbkbak" || { rm -f "$f" "$f.sbkbak"; return 1; }
}

# SBK_PROSE_WORDS: values that make "key: value" an error message, not a
# credential ("failed to refresh token: Unauthorized"); same list as
# proseWords in pkg/manager/collectors/textmask.go.
SBK_PROSE_WORDS='unauthorized|invalid|expired|missing|not|required|empty|failed|failure|exit|too|unable|error|forbidden|denied|unknown|none|nil|timeout|rejected|revoked|malformed|mismatch|incorrect|wrong|bad|cannot|no|is|was|has|must|should|does|could'

# sbk_mask_log FILE: line masks for host logs (journal, messages, syslog,
# service logs), the shell counterpart of the Go free-text masks: private
# keys, credential-named flags (--x=v and --x v), KEY=value / key: value /
# "key":"value" pairs of credential keys, quoted values up to the closing
# quote (paths, variables and masked values kept), pairs nested in another
# value (--from-literal=password=x), URL credentials, tokens in Rancher
# import / Elemental registration URLs and signed URL parameters,
# Authorization values, curl -u, mysql -p, sshpass -p, docker "auth" and
# chpasswd input. Kept: error words after "key: ", references after a
# *secret key (secret: ns/name) and Basic/Bearer followed
# by a plain word outside an Authorization header ("Basic Constraints").
# sed works line by line, so memory stays bounded. A log
# that cannot be masked is removed.
sbk_mask_log() {
    sbk_redact_enabled || return 0
    local f=$1 keep=$'\036'
    local keys='[A-Za-z0-9_.-]*(token|secret|passw(or)?d|passphrase|pwd|(access|private|api|secret)[-_]?key|credentials?|ssh[-_]?key[-_]?contents|custom[-_]?data)'
    # private keys: on one line (also JSON-escaped or cut after BEGIN), and
    # the base64-only lines between a BEGIN line ending with the marker and
    # the END marker. Other lines in between are left to the other masks, so
    # a stray BEGIN marker does not swallow the rest of a log.
    local pb=$SBK_PEM_BEGIN pe=$SBK_PEM_END
    sbk_shape_sed -i.sbkbak "$f" && rm -f "$f.sbkbak" || { rm -f "$f" "$f.sbkbak"; return 1; }
    sed -E -i.sbkbak \
        -e "/${pb}[[:space:]]*\$/,/${pe}/s#^($SBK_LOG_PREFIX?[[:space:]]*)[A-Za-z0-9+/=]+[[:space:]]*\$#\\1***#" \
        -e 's#(--?[A-Za-z0-9_.-]*[= ])('"$SBK_DURATION"')#\1'"$keep"'\2#g' \
        -e 's#((^|[^A-Za-z0-9_.-])'"$keys"'\\"[[:space:]]*[:=][[:space:]]*\\")[^\\/$*<]([^\\]|\\[^"])*#\1***#Ig' \
        -e 's#((^|[^A-Za-z0-9_.-])"?'"$keys"'"?[[:space:]]*[:=][[:space:]]*")([^"\\/$*<]|\\.)([^"\\]|\\.)*"#\1***"#Ig' \
        -e "s#((^|[^A-Za-z0-9_.-])'?$keys'?[[:space:]]*[:=][[:space:]]*')[^'/\$*<][^']*'#\\1***'#Ig" \
        -e 's#(--?[A-Za-z0-9_.-]*(token|secret|passw(or)?d|access-key|secret-key|api-key|apikey|credential)[A-Za-z0-9_.-]*[= ])([^/[:space:]*'"$keep"'-][^[:space:]]*)#\1***#Ig' \
        -e 's#(://)[^/@[:space:]:*]*:[^/@[:space:]*]+@#\1***:***@#g' \
        -e 's#('"$keys"':[[:space:]]+)('"$SBK_PROSE_WORDS"')([^A-Za-z0-9_.-]|$)#\1'"$keep"'\5\6#Ig' \
        -e 's#((^|[^A-Za-z0-9_.-])[A-Za-z0-9_.-]*[Ss][Ee][Cc][Rr][Ee][Tt]"?[[:space:]]*[:=][[:space:]]*"?)([a-z0-9][-a-z0-9]{0,62}[/:][a-z0-9][-a-z0-9.]{0,252})([[:space:]",;]|$)#\1'"$keep"'\3\4#g' \
        -e 's#(^|[^A-Za-z0-9_.-])('"$keys"'"?[[:space:]]*[:=][[:space:]]*"?)([^/[:space:]"'"'"',;&}*$<'"$keep"'][^[:space:]"'"'"',;&}]*)#\1\2***#Ig' \
        -e "s#$keep##g" \
        -e 's#((^|[^A-Za-z0-9_.-])"?auth"?[[:space:]]*[:=][[:space:]]*"?)[A-Za-z0-9+/=]{8,}#\1***#Ig' \
        -e '/[Aa][Uu][Tt][Hh][Oo][Rr][Ii][Zz][Aa][Tt][Ii][Oo][Nn]/ s#((Bearer|Basic)[[:space:]]+)[A-Za-z0-9._~+/=-]{8,}#\1***#Ig' \
        -e 's#((Bearer|Basic)[[:space:]]+)[A-Za-z0-9._~+/=-]*[0-9._~+/=-][A-Za-z0-9._~+/=-]*#\1***#Ig' \
        -e 's#([[:space:]](-u|--user)[[:space:]=]+[^[:space:]:'"'"'"]+:)[^[:space:]'"'"'"]*[^0-9[:space:]'"'"'"*][^[:space:]'"'"'"]*#\1***#g' \
        -e '/(mysql|mysqladmin|mysqldump|mariadb|mariadb-dump)([[:space:]]|$)/ s#([[:space:]]-p)[^[:space:]*][^[:space:]]*#\1***#g' \
        -e '/sshpass/ s#([[:space:]]-p[[:space:]]*)[^-[:space:]*][^[:space:]]*#\1***#' \
        -e '/chpasswd/ s#((^|[[:space:]"'"'"'|,]|\\n)[A-Za-z_][A-Za-z0-9_.-]*:)[^[:space:]:'"'"'",|\\*/][^[:space:]:'"'"'",|\\]*#\1***#g' \
        -e 's%(/v3/import/)[A-Za-z0-9]{8,}%\1***%g' \
        -e 's%(/elemental/registration/)[^/[:space:]"'"'"'?#&*][^/[:space:]"'"'"'?#&]*%\1***%g' \
        -e 's%([?&](sig|signature|x-amz-signature|x-amz-credential|x-amz-security-token|token|access_token)=)[^&[:space:]"'"'"'#*][^&[:space:]"'"'"'#]*%\1***%Ig' \
        "$f" && rm -f "$f.sbkbak" || { rm -f "$f" "$f.sbkbak"; return 1; }
}

# sbk_mask_logs DIR: sbk_mask_log on every uncompressed regular file in DIR
# (not recursive). Compressed rotations cannot be masked line by line and
# are removed.
sbk_mask_logs() {
    sbk_redact_enabled || return 0
    local dir=$1 f
    [ -d "$dir" ] || return 0
    for f in "$dir"/*; do
        [ -f "$f" ] || continue
        case "$f" in
            *.gz|*.xz|*.bz2|*.zst)
                sbk_note "removing $(basename "$f"): compressed logs cannot be masked"
                rm -f "$f"
                ;;
            *)
                sbk_mask_log "$f" || sbk_note "could not mask $(basename "$f"), not shipping it"
                ;;
        esac
    done
}

# sbk_run SECONDS CMD...: run a diagnostic command with a time limit.
sbk_run() {
    local secs=$1
    shift
    if command -v timeout >/dev/null 2>&1; then
        timeout -k 10 "$secs" "$@"
    else
        "$@"
    fi
}

# sbk_host_ns_usable: whether commands can run in the host's network and
# mount namespaces. The agent has hostPID but is not privileged, so this needs
# a runtime that grants setns (e.g. a privileged agent); otherwise it is false.
sbk_host_ns_usable() {
    [ "${SBK_USE_NSENTER:-auto}" != "never" ] && command -v nsenter >/dev/null 2>&1 \
        && nsenter -t 1 -n -m -- true >/dev/null 2>&1
}

# sbk_host_cmd SECONDS CMD...: run a host diagnostic command with a time
# limit, in the host namespaces when possible, else chrooted into HOST_PATH
# (host binaries, but the pod's network namespace).
sbk_host_cmd() {
    local secs=$1
    shift
    if sbk_host_ns_usable; then
        sbk_run "$secs" nsenter -t 1 -n -m -- "$@"
    else
        sbk_run "$secs" chroot "${HOST_PATH:-/}" "$@"
    fi
}
