#!/bin/sh
# HEALTHCHECK : le dernier cycle doit être récent et au moins un compte doit avoir réussi (s'il y en a en échec).
set -eu

DB_DIR="$(dirname "${MAILFILTER_DB:-/home/imapfilter/data/mailfilter.sqlite3}")"
STATUS_FILE="${MAILFILTER_STATUS_FILE:-$DB_DIR/last_run}"
INTERVAL="${MAILFILTER_INTERVAL:-600}"
MODE="${1:-}"

if [ -n "$MODE" ] && [ "$MODE" != "--liveness" ]; then
    echo "usage: healthcheck.sh [--liveness]"
    exit 2
fi

[ -f "$STATUS_FILE" ] || { echo "no completed run yet"; exit 1; }
read -r ts ok fail skipped < "$STATUS_FILE" || exit 1

age=$(( $(date +%s) - ts ))
max_age=$(( 3 * INTERVAL + 300 ))
if [ "$age" -gt "$max_age" ]; then
    echo "last run is ${age}s old (max ${max_age}s)"
    exit 1
fi

if [ "$MODE" = "--liveness" ]; then
    echo "ok (last run was ${age}s ago)"
    exit 0
fi

if [ "$ok" -eq 0 ] && [ $((fail + skipped)) -gt 0 ]; then
    echo "no account succeeded (failed=$fail, paused=$skipped)"
    exit 1
fi
echo "ok (accounts ok=$ok failed=$fail paused=$skipped, ${age}s ago)"
