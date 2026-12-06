#!/usr/bin/env python3
"""Fails if a Markdown file links to a file that is not in the tree.

  python3 -I scripts/check-links.py [DIR]    DIR defaults to the repository

CI runs it on the public tree (`git archive HEAD`), so a link to a file that
stays private fails there. Only relative links are checked; web addresses
and anchors within the same file are not.
"""
import os
import re
import sys

LINK = re.compile(r"\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")
FENCE = re.compile(r"^\s*(```|~~~)")


def links(path):
    inside = False
    with open(path, encoding="utf-8", errors="replace") as f:
        for number, line in enumerate(f, 1):
            if FENCE.match(line):
                inside = not inside
                continue
            if inside:
                continue
            for target in LINK.findall(line):
                yield number, target


def broken(root):
    for d, dirs, names in os.walk(root):
        dirs[:] = [x for x in dirs if x not in (".git", "node_modules")]
        for name in names:
            if not name.endswith(".md"):
                continue
            path = os.path.join(d, name)
            for number, target in links(path):
                if re.match(r"^[a-z][a-z0-9+.-]*:", target, re.I) or target.startswith("#"):
                    continue
                file = target.split("#", 1)[0].split("?", 1)[0]
                resolved = os.path.normpath(os.path.join(root if file.startswith("/") else d, file.lstrip("/")))
                if not os.path.exists(resolved):
                    yield os.path.relpath(path, root), number, target


def main():
    root = os.path.abspath(sys.argv[1] if len(sys.argv) > 1 else os.path.join(os.path.dirname(__file__), ".."))
    found = list(broken(root))
    for path, number, target in found:
        print(f"{path}:{number}: no such file: {target}")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
