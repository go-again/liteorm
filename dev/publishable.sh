#!/usr/bin/env bash
# Print the publishable module directories (relative, "./…"), one per line, in
# dependency order: every module comes after the in-repo modules it requires.
# Publishable = every in-repo workspace module except the examples and the
# conformance suite, which are never tagged. With -paths, print "DIR PATH" pairs
# (PATH is the module path from go.mod).
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

dirs=(); paths=()
for m in $(bash .github/workflows/mods.sh); do
    case "$m" in ./examples/* | ./conformance) continue ;; esac
    [ "$m" = "." ] || m="${m%/}"
    dirs+=("$m")
    paths+=("$(awk '$1 == "module" { print $2; exit }' "$m/go.mod")")
done

# requires DIR -> the liteorm.org module paths DIR's go.mod requires.
requires() {
    go mod edit -json "$1/go.mod" |
        awk -F'"' '/"Path": "liteorm\.org/ && !/"Module"/ { print $4 }'
}

done_paths=" "
emitted=0
while [ "$emitted" -lt "${#dirs[@]}" ]; do
    progress=0
    for i in "${!dirs[@]}"; do
        case "$done_paths" in *" ${paths[$i]} "*) continue ;; esac
        ready=1
        for r in $(requires "${dirs[$i]}"); do
            [ "$r" = "${paths[$i]}" ] && continue
            case "$done_paths" in *" $r "*) ;; *) ready=0 ;; esac
        done
        [ "$ready" -eq 1 ] || continue
        if [ "${1:-}" = "-paths" ]; then echo "${dirs[$i]} ${paths[$i]}"; else echo "${dirs[$i]}"; fi
        done_paths="$done_paths${paths[$i]} "
        emitted=$((emitted + 1)); progress=1
    done
    if [ "$progress" -eq 0 ]; then
        echo "dev/publishable.sh: a module requires an unpublishable or cyclic liteorm.org module" >&2
        exit 1
    fi
done
