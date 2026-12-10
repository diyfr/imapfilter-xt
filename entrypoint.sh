#!/bin/sh
set -eu

DEFAULT_ENGINE="/home/imapfilter/bin/mailfilter.lua"
CONFIG_FILE="${MAILFILTER_ENGINE:-$DEFAULT_ENGINE}"
INTERVAL="${MAILFILTER_INTERVAL:-600}"
BACKOFF_MAX="${MAILFILTER_BACKOFF_MAX:-3600}"
DB_DIR="$(dirname "${MAILFILTER_DB:-/home/imapfilter/data/mailfilter.sqlite3}")"
LOCK_FILE="${MAILFILTER_LOCK:-$DB_DIR/mailfilter.lock}"

log() {
    printf '%s [imapfilter] %s\n' "$(date -u +'%Y-%m-%d %H:%M:%S UTC')" "$*"
}

child=""
term_handler() {
    log "Received termination signal. Exiting gracefully..."
    if [ -n "$child" ]; then
        kill "$child" 2>/dev/null || true
    fi
    exit 0
}

trap term_handler TERM INT

if [ ! -f "$CONFIG_FILE" ]; then
    if [ -f "$DEFAULT_ENGINE" ]; then
        log "Engine $CONFIG_FILE not found, using built-in rule engine ($DEFAULT_ENGINE)"
        CONFIG_FILE="$DEFAULT_ENGINE"
    else
        log "ERROR: Configuration file not found at $CONFIG_FILE"
        exit 1
    fi
fi

# Un seul processus par volume de données : deux instances se disputeraient les mêmes messages.
mkdir -p "$DB_DIR"
exec 9>"$LOCK_FILE"
if ! flock -n 9; then
    log "ERROR: another instance already uses $DB_DIR (lock $LOCK_FILE). Exiting."
    exit 1
fi

# Délai avant la prochaine exécution : l'intervalle, doublé à chaque échec consécutif jusqu'à BACKOFF_MAX.
next_delay() {
    cap="$BACKOFF_MAX"
    [ "$cap" -lt "$INTERVAL" ] && cap="$INTERVAL"
    delay="$INTERVAL"
    n=1
    while [ "$n" -lt "$1" ] && [ "$delay" -lt "$cap" ]; do
        delay=$((delay * 2))
        n=$((n + 1))
    done
    [ "$delay" -gt "$cap" ] && delay="$cap"
    echo "$delay"
}

failures=0
log "Starting email filter loop (interval: ${INTERVAL}s, engine: $CONFIG_FILE)..."

while true; do
    log "Running imapfilter..."
    /usr/local/bin/imapfilter -c "$CONFIG_FILE" 9>&- &
    child=$!
    if wait "$child"; then
        failures=0
        log "imapfilter run completed successfully."
    else
        status=$?
        failures=$((failures + 1))
        log "imapfilter exited with status code $status (consecutive failures: $failures)."
    fi
    child=""
    delay="$(next_delay "$failures")"
    log "Sleeping for ${delay}s until next check..."
    sleep "$delay" &
    child=$!
    wait "$child" || true
    child=""
done
