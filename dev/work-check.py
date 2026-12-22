#!/usr/bin/env python3
"""Check the committed go.work:

- every `use` and `replace` path is inside the repository (a local overlay such
  as `use ../../sqlite` must stay out of the committed file: CI's checkout has no
  such sibling);
- every liteorm.org module a workspace module requires is replaced in go.work,
  at exactly the required version, by its in-repo directory. Without that the go
  command reads the required version's go.mod from the module proxy, which fails
  for a version that is not published yet (dev/pin.py keeps them in step).
"""
import json, os, subprocess, sys

root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
os.chdir(root)

def gojson(*args):
    return json.loads(subprocess.run(["go", *args], check=True, capture_output=True, text=True).stdout)

work = gojson("work", "edit", "-json")
errors = []

uses = [u["DiskPath"] for u in work.get("Use") or []]
for d in uses:
    if d.startswith(".."):
        errors.append(f"go.work uses an out-of-repo module {d} (keep such an overlay local, not committed)")

replaced = {}
for r in work.get("Replace") or []:
    old, new = r["Old"], r["New"]
    if new["Path"].startswith(".."):
        errors.append(f"go.work replaces {old['Path']} with an out-of-repo path {new['Path']}")
    replaced[(old["Path"], old.get("Version", ""))] = os.path.normpath(new["Path"])

def show(d):
    return d if d == "." or d.startswith(".") else "./" + d

dirs = {}
for d in uses:
    if d.startswith(".."):
        continue
    dirs[gojson("mod", "edit", "-json", os.path.join(d, "go.mod"))["Module"]["Path"]] = os.path.normpath(d)

for d in uses:
    if d.startswith(".."):
        continue
    mod = gojson("mod", "edit", "-json", os.path.join(d, "go.mod"))
    for req in mod.get("Require") or []:
        path, ver = req["Path"], req["Version"]
        if path not in dirs:
            continue
        got = replaced.get((path, ver))
        if got is None:
            errors.append(f"{d}/go.mod requires {path} {ver}, but go.work has no 'replace {path} {ver} => {show(dirs[path])}'")
        elif got != dirs[path]:
            errors.append(f"go.work replaces {path} {ver} with {show(got)}, want {show(dirs[path])}")

if errors:
    print("\n".join(errors))
    sys.exit(1)
print("workspace ok")
