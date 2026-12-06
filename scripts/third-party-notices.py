#!/usr/bin/env python3
"""Collects the license texts of everything linked into the programs.

  scripts/third-party-notices.py          rewrites THIRD-PARTY-NOTICES.txt
  scripts/third-party-notices.py -check   fails if it is out of date

Covers every supported platform and the Go toolchain's own license.
Packages ship the file beside the programs.
"""
import json
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, "THIRD-PARTY-NOTICES.txt")
PLATFORMS = [(o, a) for o in ("darwin", "linux") for a in ("amd64", "arm64")]
TAGS = ("", "codexruntime", "production", "production,privateaudit", "production,distributed", "distributed")
TEXTS = re.compile(r"^(licen[cs]e|notice|copying|copyright|patents)", re.I)
LINE = "=" * 78


def go(*args, **env):
    return subprocess.run(["go", *args], cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0", **env},
                          check=True, capture_output=True, text=True).stdout


def modules():
    found = {}
    for goos, arch in PLATFORMS:
        for tags in TAGS:
            out = go("list", "-deps", "-tags", tags, "-f", "{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}",
                     "./cmd/...", GOOS=goos, GOARCH=arch)
            found.update(dict.fromkeys(out.split()))
    for path in found:
        found[path] = json.loads(go("list", "-m", "-json", path))
    return found


def section(title, directory):
    names = sorted(n for n in os.listdir(directory) if TEXTS.match(n) and not n.endswith(".go") and os.path.isfile(os.path.join(directory, n)))
    if not names:
        sys.exit(f"no license text found for {title}")
    out = [LINE, title, LINE, ""]
    for name in names:
        with open(os.path.join(directory, name), encoding="utf-8") as f:
            text = "\n".join(line.rstrip() for line in f.read().splitlines()).strip("\n")
        out += [f"--- {name}", "", text, ""]
    return "\n".join(out)


def render():
    parts = ["Third-party software linked into these programs, with its license texts.\n"
             "Written by scripts/third-party-notices.py; do not edit.\n"]
    parts.append(section("The Go programming language and standard library", go("env", "GOROOT").strip()))
    for path, m in sorted(modules().items()):
        m = m.get("Replace", m)
        parts.append(section(f"{path} {m['Version']}", m["Dir"]))
    return "\n".join(parts)


text = render()
if sys.argv[1:] == ["-check"]:
    with open(OUT, encoding="utf-8") as f:
        if f.read() != text:
            sys.exit("THIRD-PARTY-NOTICES.txt is out of date; run scripts/third-party-notices.py")
elif sys.argv[1:]:
    sys.exit(__doc__)
else:
    with open(OUT, "w", encoding="utf-8") as f:
        f.write(text)
