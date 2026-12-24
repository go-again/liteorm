#!/usr/bin/env bash
# Prepare a lockstep release: every publishable module is released at VERSION.
#
#   dev/release.sh v1.2.3             pin, gate, commit and tag (never pushes)
#   dev/release.sh v1.2.3 -dry-run    pin and gate only; print the commit, tag and
#                                     push commands without running them
#
# Steps: require a clean tree and unused tags; pin every intra-repo liteorm.org
# require in every workspace module, and go.work's matching replaces, to VERSION
# (dev/pin.py), so the workspace keeps building from the checkout; tidy and check every
# module; run the build, test, lint and example gates; commit the version changes,
# or, when HEAD already requires VERSION everywhere, keep HEAD as it is; tag each
# publishable module at that one commit, in dependency order (the root as VERSION,
# a submodule as <dir>/VERSION).
#
# One commit carries every tag. A module's go.mod requires its siblings at
# VERSION, and the go command fetches each of those from its own tag, so the
# order in which the proxy first sees the tags does not matter, and the committed
# go.sum files need no checksums for liteorm.org modules (consumers record them
# in their own go.sum). Push the branch and all tags in one atomic push, then run
# `just release-verify VERSION`.
set -euo pipefail

v="${1:-}"; mode="${2:-}"
[[ "$v" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || {
    echo "usage: dev/release.sh vX.Y.Z [-dry-run]" >&2; exit 2
}
case "$mode" in "" | -dry-run) ;; *) echo "unknown flag '$mode' (want -dry-run)" >&2; exit 2 ;; esac

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

git diff --quiet HEAD -- || { echo "✗ the working tree has uncommitted changes; commit or stash them first" >&2; exit 1; }
branch=$(git symbolic-ref --quiet --short HEAD || true)
[ -n "$branch" ] || { echo "✗ HEAD is detached; release from a branch" >&2; exit 1; }

mods=(); tags=()
for m in $(bash dev/publishable.sh); do
    mods+=("$m")
    if [ "$m" = "." ]; then tags+=("$v"); else tags+=("${m#./}/$v"); fi
done
for t in "${tags[@]}"; do
    if git rev-parse -q --verify "refs/tags/$t" >/dev/null; then
        echo "✗ tag $t already exists; a published version is immutable, pick a new VERSION" >&2; exit 1
    fi
done

echo "→ releasing $v (lockstep) on $branch: ${tags[*]}"

echo "→ pinning intra-repo requires to $v"
python3 dev/pin.py "$v"

echo "→ tidying every module"
bash dev/tidy.sh
bash dev/tidy.sh -check

echo "→ gates: build, test, lint, examples"
just build test lint examples

echo
echo "→ go.mod / go.sum / go.work changes:"
git diff --stat -- '*go.mod' '*go.sum' go.work
if ! git diff --quiet -- . ':(exclude)*go.mod' ':(exclude)*go.sum' ':(exclude)go.work'; then
    echo "✗ the release changed files other than go.mod/go.sum/go.work:" >&2
    git diff --stat -- . ':(exclude)*go.mod' ':(exclude)*go.sum' ':(exclude)go.work' >&2
    exit 1
fi

msg="release $v: require the liteorm.org modules at $v"
pinned=false # HEAD already requires VERSION everywhere: tag it without a commit
git diff --quiet HEAD -- && pinned=true
push="git push --atomic origin $branch ${tags[*]}"

if [ "$mode" = "-dry-run" ]; then
    echo
    echo "→ dry run: nothing committed or tagged. The release would run:"
    if $pinned; then
        echo "    (no commit: $(git rev-parse --short HEAD) already requires $v)"
    else
        echo "    git commit -am '$msg'"
    fi
    for t in "${tags[@]}"; do echo "    git tag $t"; done
    echo "  then, to publish:"
    echo "    $push"
    echo "    just release-verify $v"
    echo "  Revert the pin with: git checkout -- ."
    exit 0
fi

if $pinned; then
    echo "→ $(git rev-parse --short HEAD) already requires $v; tagging it without a commit"
else
    git commit -qam "$msg"
fi
for t in "${tags[@]}"; do git tag "$t"; done
echo
echo "→ tagged $(git rev-parse --short HEAD): ${tags[*]}"
echo
echo "Nothing is pushed. To publish (one atomic push of the branch and every tag):"
echo "    $push"
echo "then, once the module proxy serves the tags:"
echo "    just release-verify $v"
if $pinned; then
    echo "To abandon instead: git tag -d ${tags[*]}"
else
    echo "To abandon instead: git tag -d ${tags[*]} && git reset --hard HEAD~1"
fi
