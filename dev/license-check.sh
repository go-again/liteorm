#!/usr/bin/env bash
# Fail unless every publishable module directory carries a LICENSE identical to
# the repository root's. A module zip holds only its own directory, so each
# published module needs its own copy.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

fail=0
for m in $(bash dev/publishable.sh); do
    [ "$m" = "." ] && continue
    if [ ! -f "$m/LICENSE" ]; then
        echo "$m/LICENSE is missing (copy ./LICENSE)"; fail=1
    elif ! cmp -s LICENSE "$m/LICENSE"; then
        echo "$m/LICENSE differs from ./LICENSE"; fail=1
    fi
done
[ "$fail" -eq 0 ] && echo "license ok"
