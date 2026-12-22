#!/usr/bin/env bash
set -euo pipefail

# 审批策略：ask（询问）、edit（自动编辑）、full（全部授权）。
approval="${ACPCLI_APPROVAL:-full}"

# 历史保存：reference（引用后端历史）、archive（本地归档）。
history="${ACPCLI_HISTORY:-reference}"

# 预热后端：留空关闭，或填逗号分隔的列表，例如 codex,cursor。
prewarm="${ACPCLI_PREWARM-codex,cursor,antigravity,workbuddy}"

# Review 隔离模式默认开关：true 或 false；客户端 connect --review/--review=false 可单独覆盖。
review="${ACPCLI_REVIEW:-false}"

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"

# Match Go's os.UserConfigDir() for the daemon and connect defaults.
case "$OSTYPE" in
    darwin*) config_home="$HOME/Library/Application Support" ;;
    *)       config_home="${XDG_CONFIG_HOME:-$HOME/.config}" ;;
esac
state_dir="${ACPCLI_STATE_DIR:-$config_home/acpcli/sessions}"
socket="${ACPCLI_SOCKET:-$(dirname -- "$state_dir")/daemon.sock}"

mkdir -p logs
log_file="logs/acpcli.log"
pid_file="logs/daemon.pid"

find_socket_pids() {
    local target="$1"
    if [[ "$OSTYPE" != darwin* ]] && command -v ss >/dev/null 2>&1; then
        ss -H -xlp 2>/dev/null | ACPCLI_LOOKUP_SOCKET="$target" awk '
            BEGIN { sock = ENVIRON["ACPCLI_LOOKUP_SOCKET"] }
            {
                line = $0
                # Skip the four columns before the local address; the address can contain spaces.
                for (i = 0; i < 4; i++) sub(/^[[:space:]]*[^[:space:]]+/, "", line)
                sub(/^[[:space:]]+/, "", line)
                if (substr(line, 1, length(sock)) != sock) next
                line = substr(line, length(sock) + 1)
                # Require the local inode, wildcard peer, and process list after the exact path.
                if (!sub(/^[[:space:]]+[0-9]+[[:space:]]+\*[[:space:]]+[0-9]+[[:space:]]+users:/, "", line)) next
                while (match(line, /pid=[0-9]+/)) {
                    pid = substr(line, RSTART + 4, RLENGTH - 4)
                    print pid
                    line = substr(line, RSTART + RLENGTH)
                }
            }
        '
    elif command -v lsof >/dev/null 2>&1; then
        lsof -t -- "$target" 2>/dev/null || true
    fi
}

is_daemon_pid() {
    local pid="$1"
    [[ "$pid" =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null || return 1
    local cmd=""
    if [[ -r "/proc/$pid/cmdline" ]]; then
        cmd="$(tr '\0' ' ' < "/proc/$pid/cmdline" 2>/dev/null || true)"
    else
        cmd="$(ps -p "$pid" -o args= 2>/dev/null || true)"
    fi
    [[ "$cmd" == *acp-router* && "$cmd" == *daemon* ]]
}

stop_pid() {
    local pid="$1"
    if ! kill -0 "$pid" 2>/dev/null; then
        return 0
    fi
    kill -TERM "$pid" 2>/dev/null || true
    for _ in $(seq 1 80); do
        if ! kill -0 "$pid" 2>/dev/null; then
            return 0
        fi
        sleep 0.1
    done
    kill -KILL "$pid" 2>/dev/null || true
    for _ in $(seq 1 20); do
        if ! kill -0 "$pid" 2>/dev/null; then
            return 0
        fi
        sleep 0.1
    done
}

stop_existing() {
    # macOS ships Bash 3.2, which does not support associative arrays.
    local -a pids=()
    local pid

    if [[ -f "$pid_file" ]]; then
        pid="$(tr -d '[:space:]' < "$pid_file" 2>/dev/null || true)"
        if [[ -n "$pid" ]] && is_daemon_pid "$pid"; then
            pids+=("$pid")
        fi
    fi

    while IFS= read -r pid; do
        [[ "$pid" =~ ^[1-9][0-9]*$ && " ${pids[*]:-} " != *" $pid "* ]] || continue
        if kill -0 "$pid" 2>/dev/null; then
            pids+=("$pid")
        fi
    done < <(find_socket_pids "$socket")

    if [[ -n "${pids[0]:-}" ]]; then
        echo "stopping existing daemon (pid: ${pids[*]})..."
        for pid in "${pids[@]}"; do
            stop_pid "$pid"
        done
    fi

    rm -f -- "$pid_file"
    if [[ -e "$socket" ]] && [[ -z "$(find_socket_pids "$socket")" ]]; then
        rm -f -- "$socket"
    fi
}

make build
stop_existing

if command -v setsid >/dev/null 2>&1; then
    nohup setsid ./bin/acp-router \
        daemon --approval "$approval" --history "$history" --prewarm "$prewarm" --review="$review" "$@" \
        </dev/null >>"$log_file" 2>&1 &
else
    nohup ./bin/acp-router \
        daemon --approval "$approval" --history "$history" --prewarm "$prewarm" --review="$review" "$@" \
        </dev/null >>"$log_file" 2>&1 &
fi
daemon_pid=$!
echo "$daemon_pid" > "$pid_file"

for _ in $(seq 1 50); do
    if ! kill -0 "$daemon_pid" 2>/dev/null; then
        rm -f -- "$pid_file"
        echo "acp-router daemon exited unexpectedly; recent logs:" >&2
        tail -n 20 "$log_file" >&2 || true
        exit 1
    fi
    if [[ -S "$socket" ]]; then
        sleep 0.1
        if kill -0 "$daemon_pid" 2>/dev/null; then
            echo "acp-router daemon started (pid=$daemon_pid, socket=$socket, log=$log_file)"
            exit 0
        fi
    fi
    sleep 0.1
done

echo "acp-router daemon did not create socket within timeout (socket=$socket); check $log_file" >&2
exit 1
