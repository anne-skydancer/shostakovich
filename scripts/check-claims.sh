#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# Fails when user-facing docs describe unbuilt features as shipped.
# Each phrase below was an overstatement found by the v0.1 readiness audit.
# When a feature really ships, delete its line here in the same change.
set -eu

cd "$(dirname "$0")/.."

status=0
check() {
    file="$1"
    phrase="$2"
    why="$3"
    if grep -Fqi -- "$phrase" "$file"; then
        echo "error: $file claims \"$phrase\": $why" >&2
        status=1
    fi
}

for f in README.md control/README.md docs/DEPLOYMENT.md; do
    check "$f" "ACME TLS management" "no ACME code exists yet"
    check "$f" "single source of truth" "PostgreSQL only mirrors platform_state.json"
    check "$f" "Vue 3 + TypeScript" "the UI is plain JavaScript with vendored Vue, no TypeScript"
    check "$f" "self-applied kernel isolation" "no Landlock or seccomp policy is applied"
    check "$f" "self-apply \`PR_SET_NO_NEW_PRIVS\`, \`PR_SET_DUMPABLE(0)\`, and Linux Landlock" "the sandbox policy is empty"
    check "$f" "authentication/RBAC" "routes check for a session only, not roles"
    check "$f" "lookahead caching, \`kqueue\`" "LookaheadCache is never constructed"
    check "$f" "HTTPS (for browsers" "no TLS listener is rendered yet"
done
check docs/ARCHITECTURE.md "webhooks," "the project deliberately has no outbound webhooks"

if [ "$status" -eq 0 ]; then
    echo "docs claims check passed"
fi
exit "$status"
