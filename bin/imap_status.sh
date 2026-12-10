#!/bin/sh
# Affiche la réponse IMAP "STATUS <mailbox> (UIDVALIDITY)" via openssl s_client.
# Entrées (variables d'environnement) : MF_HOST, MF_PORT, MF_USER, MF_MAILBOX,
# MF_SECRET_ENV (nom de la variable contenant le mot de passe), MF_STARTTLS (0|1), MF_VERIFY (0|1).
set -eu

PASS=$(printenv "$MF_SECRET_ENV")

quote() {
    printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'
}

set -- s_client -quiet -crlf -connect "$MF_HOST:$MF_PORT" -servername "$MF_HOST"
[ "${MF_STARTTLS:-0}" = "1" ] && set -- "$@" -starttls imap
[ "${MF_VERIFY:-1}" = "1" ] && set -- "$@" -verify_return_error -verify_hostname "$MF_HOST"

{
    sleep 1
    printf 'a1 LOGIN "%s" "%s"\n' "$(quote "$MF_USER")" "$(quote "$PASS")"
    printf 'a2 STATUS "%s" (UIDVALIDITY)\n' "$(quote "$MF_MAILBOX")"
    printf 'a3 LOGOUT\n'
    sleep 3
} | timeout 20 openssl "$@" 2>/dev/null
