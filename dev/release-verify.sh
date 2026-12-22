#!/usr/bin/env bash
# Check that a released VERSION resolves the way a consumer sees it: in an empty
# module outside the repository, with GOWORK=off, `go get` every published
# library module at VERSION, build a program that imports each of them, and
# `go install` every published command at VERSION.
#
# It resolves through the normal GOPROXY/GOSUMDB settings, so run it once the
# tags are pushed and the module proxy serves them.
set -euo pipefail

v="${1:-}"
[[ "$v" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || {
    echo "usage: dev/release-verify.sh vX.Y.Z" >&2; exit 2
}

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
libs=(); cmds=()
while read -r dir path; do
    # A module whose root package is a command is installed; the rest are imported.
    if grep -qsx 'package main' "$root/$dir"/*.go; then cmds+=("$path"); else libs+=("$path"); fi
done < <(bash "$root/dev/publishable.sh" -paths)

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export GOWORK=off GOFLAGS=-mod=mod

go mod init example.com/releaseverify >/dev/null 2>&1
gets=(); for p in "${libs[@]}"; do gets+=("$p@$v"); done
go get "${gets[@]}"

{
    echo "package main"
    echo
    echo "import ("
    for p in "${libs[@]}"; do echo "	_ \"$p\""; done
    echo ")"
    echo
    echo "func main() {}"
} >main.go
go build -o /dev/null .
go mod verify

# MVS may only select VERSION or a later release; a different version means a
# required module was not tagged at VERSION.
for p in "${libs[@]}"; do
    got=$(go list -m -f '{{.Version}}' "$p")
    [ "$got" = "$v" ] || { echo "✗ $p resolved to $got, want $v" >&2; exit 1; }
done

for p in "${cmds[@]}"; do GOBIN="$tmp/bin" go install "$p@$v"; done

echo "release $v ok: ${#libs[@]} libraries built, ${#cmds[@]} command(s) installed"
