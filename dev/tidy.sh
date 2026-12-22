#!/usr/bin/env bash
# Run `go mod tidy` in every in-repo workspace module, or with -check fail when
# any go.mod/go.sum would change.
#
# The committed go.mod files carry no replace directives, and `go mod tidy`
# ignores go.work, so a module that uses a sibling's unreleased API cannot be
# tidied against the sibling's published version. Each module is therefore
# tidied through a temporary copy of its go.mod/go.sum (-modfile) in which every
# other in-repo module is replaced by its local directory; those replaces are
# dropped again before the result is compared or written back. As a result the
# committed go.sum files hold no checksums for liteorm.org modules: in
# development go.work resolves them, and a consumer's checksums live in the
# consumer's own go.sum.
set -euo pipefail

check=0
case "${1:-}" in
    -check) check=1 ;;
    "") ;;
    *) echo "usage: dev/tidy.sh [-check]" >&2; exit 2 ;;
esac

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
mods=$(bash "$root/.github/workflows/mods.sh")

paths=(); dirs=()
for m in $mods; do
    paths+=("$(awk '$1 == "module" { print $2; exit }' "$root/$m/go.mod")")
    dirs+=("$(cd "$root/$m" && pwd)")
done

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fail=0
for i in "${!dirs[@]}"; do
    dir="${dirs[$i]}"; self="${paths[$i]}"
    reps=(); drops=()
    for j in "${!paths[@]}"; do
        [ "${paths[$j]}" = "$self" ] && continue
        reps+=("-replace=${paths[$j]}=${dirs[$j]}")
        drops+=("-dropreplace=${paths[$j]}")
    done
    t="$tmp/$i"; mkdir -p "$t"
    cp "$dir/go.mod" "$t/go.mod"
    if [ -f "$dir/go.sum" ]; then cp "$dir/go.sum" "$t/go.sum"; else : >"$t/go.sum"; fi
    (
        cd "$dir"
        go mod edit -modfile="$t/go.mod" "${reps[@]}"
        GOWORK=off GOFLAGS=-mod=mod go mod tidy -modfile="$t/go.mod"
        go mod edit -modfile="$t/go.mod" "${drops[@]}"
    )
    rel="${dir#"$root"}"; rel=".${rel}"
    if [ "$check" -eq 1 ]; then
        if ! diff -u --label "$rel/go.mod" --label "$rel/go.mod (tidy)" "$dir/go.mod" "$t/go.mod"; then fail=1; fi
        if [ -f "$dir/go.sum" ] || [ -s "$t/go.sum" ]; then
            have="$dir/go.sum"; [ -f "$have" ] || have=/dev/null
            if ! diff -u --label "$rel/go.sum" --label "$rel/go.sum (tidy)" "$have" "$t/go.sum"; then fail=1; fi
        fi
    else
        cp "$t/go.mod" "$dir/go.mod"
        if [ -s "$t/go.sum" ]; then cp "$t/go.sum" "$dir/go.sum"; else rm -f "$dir/go.sum"; fi
    fi
done

if [ "$check" -eq 1 ]; then
    if [ "$fail" -ne 0 ]; then echo "go.mod/go.sum not tidy: run 'just tidy'" >&2; exit 1; fi
    echo "tidy ok"
fi
