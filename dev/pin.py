#!/usr/bin/env python3
"""Pin every intra-repo liteorm.org* module require to one version, across all
workspace modules, together with the version-specific replace directives in
go.work. `just release` runs it; on its own:

    dev/pin.py v1.2.3     (or: just pin v1.2.3)

Only `liteorm.org`/`liteorm.org/...` versions are touched (the `// indirect`
markers and third-party + gosqlite.org versions are left alone). go.work
replaces each published module at exactly the required version with its local
directory, so the two move together and a workspace build never fetches an
intra-repo module, even before VERSION is published.
"""
import os, re, sys

if len(sys.argv) != 2 or not re.fullmatch(r"v\d+\.\d+\.\d+(-\S+)?", sys.argv[1]):
    sys.exit("usage: dev/pin.py vX.Y.Z")
ver = sys.argv[1]
root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
mods = re.findall(r"^\s+(\.(?:/\S+)?)\s*$", open(os.path.join(root, "go.work")).read(), re.M)

changed = 0
files = [os.path.join(root, m, "go.mod") for m in mods] + [os.path.join(root, "go.work")]
for gm in files:
    if not os.path.exists(gm):
        continue
    src = open(gm).read()
    out = re.sub(r"(\bliteorm\.org\S*) v\d\S*", lambda x: f"{x.group(1)} {ver}", src)
    if out != src:
        open(gm, "w").write(out)
        changed += 1
print(f"pinned liteorm.org* -> {ver} in {changed} file(s)")
