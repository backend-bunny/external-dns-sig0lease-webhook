#!/usr/bin/env python3
"""Collect the license files of every Go module linked into the webhook.

  notices.py TREE OUT_JSON

Writes each module's license, notice and patent files to TREE/<module>/, those
of Go itself to TREE/go/, and the list of modules with their versions and files
to OUT_JSON. Fails if a module has no license file, or is replaced.
"""

import json
import os
import pathlib
import re
import shutil
import subprocess
import sys

COMMAND = "./cmd/external-dns-sig0lease-webhook"
ARCHES = ("amd64", "arm64")
# sig0lease has its copyright notices in its README.
EXTRA = {"github.com/NetworkCommons/sig0lease": ["README.md"]}
NOTICE = re.compile(r"(licen[cs]e|notice|copying|copyright|patents|authors|contributors)", re.I)


def go(*args, **env):
    return subprocess.run(
        ["go", *args], check=True, stdout=subprocess.PIPE, text=True,
        env={**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", **env},
    ).stdout


def objects(text):
    decoder = json.JSONDecoder()
    while text := text.lstrip():
        value, end = decoder.raw_decode(text)
        yield value
        text = text[end:]


def copy(source, tree, name, files):
    for file in files:
        target = tree / name / file.relative_to(source)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(file, target)  # not its mode: the module cache is read-only


def linked():
    """The modules linked on any architecture, and the directories used of each."""
    modules, used = {}, {}
    for arch in ARCHES:
        for package in objects(go("list", "-deps", "-json=Dir,Module", COMMAND, GOARCH=arch)):
            module = package.get("Module")
            if not module or module.get("Main"):
                continue
            if module.get("Replace"):
                sys.exit(f"error: {module['Path']} is replaced; its license needs a look")
            modules[module["Path"]] = module
            used.setdefault(module["Path"], set()).add(pathlib.Path(package["Dir"]))
    return modules, used


def notice_files(root, directories):
    """Notices at the module's root, and beside or above each package used."""
    places = {root}
    for directory in directories:
        while directory != root:
            places.add(directory)
            directory = directory.parent
    return sorted(
        f for place in places for f in place.iterdir()
        if f.is_file() and NOTICE.match(f.name) and not f.name.endswith(".go")
    )


def main(tree, out):
    tree = pathlib.Path(tree)
    entries = []
    modules, used = linked()
    for path, module in sorted(modules.items()):
        root = pathlib.Path(module["Dir"])
        files = notice_files(root, used[path]) + [root / name for name in EXTRA.get(path, [])]
        if not any(re.match(r"(licen[cs]e|copying)", f.name, re.I) for f in files if f.parent == root):
            sys.exit(f"error: {path} {module['Version']} has no license file")
        copy(root, tree, path, files)
        entries.append({
            "module": path, "version": module["Version"],
            "files": {str(f.relative_to(root)): f.read_text("utf-8", "replace") for f in files},
        })

    goroot = pathlib.Path(go("env", "GOROOT").strip())
    files = [goroot / "LICENSE", goroot / "PATENTS"]
    files = [f for f in files if f.is_file()]
    if not files:  # Nix keeps them beside the tree
        sys.exit(f"error: no Go license in {goroot}")
    copy(goroot, tree, "go", files)
    entries.append({
        "module": "std", "version": go("env", "GOVERSION").strip(),
        "files": {f.name: f.read_text("utf-8", "replace") for f in files},
    })

    pathlib.Path(out).write_text(json.dumps({"modules": entries}, indent=2) + "\n")
    for entry in entries:
        print(f"  {entry['module']} {entry['version']}: {', '.join(entry['files'])}")


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    main(*sys.argv[1:])
