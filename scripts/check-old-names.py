#!/usr/bin/env python3
"""Fails if the public source tree still uses the old name (vSwitch).

Run from the root of the published tree (CI runs it on `git archive HEAD`):
    python3 -I scripts/check-old-names.py .

The old name may stay only where it is deliberate, listed below:
identifiers in data that existing installs and files carry, the
migration from vSwitch, and upgrade instructions for vSwitch users.
"""
import os
import re
import sys

# Formats and markers kept so existing data stays readable.
LEGACY = [
    r"vswitch-(audit|maintenance|cdr-export)/1",
    r"vswitch-license/[12]",
    r"VSWITCH LICENSE SIGNING KEY",
    r"# (BEGIN|END) vSwitch",
    r"added by vswitch-start -at-login",
]

# Files that exist to move vSwitch data, or test its legacy formats.
MIGRATION_FILES = [
    r"internal/migration/.*",
    r"internal/dataroot/.*",
    r"cmd/5xb-migrate/.*",
    r"(packaging/beta/kit/)?scripts/5xb-docker-migrate\.sh",
    r"scripts/check-old-names\.py",
    r".*/legacy_[a-z_]*_test\.go",
    r"internal/license/license_test\.go",
]

# Upgrade instructions and comments that name the old install, per file.
UPGRADE = {
    ".gitignore": [r"^/vswitch"],
    "README.md": [r"from vSwitch", r"vswitch-dev"],
    "packaging/beta/kit/README.md": [r"vSwitch kit", r"-p vswitch\b"],
    "packaging/homebrew/README.md": [r"vSwitch is now", r"from vSwitch", r"brew (services stop|uninstall) vswitch",
                                    r"~/\.vswitch", r"(var|etc)/vswitch", r"vswitch\.json"],
    "packaging/homebrew/number-five.rb.in": [r"from vSwitch", r"vSwitch stopped", r"brew (services stop|uninstall) vswitch"],
    "scripts/5xb-account.sh": [r"vSwitch volume"],
    "packaging/beta/kit/scripts/5xb-account.sh": [r"vSwitch volume"],
    "cmd/5xb/main.go": [r"vSwitch data"],
    "specs/5xb.md": [
        r"~/\.vswitch", r"\.config/vswitch-license", r"(var|etc)/vswitch", r"`vswitch`",
        r"`vswitch-\*`", r"vswitch\.json",
    ],
}

OLD = re.compile(r"vswitch", re.IGNORECASE)


def allowed(path, line):
    rest = line
    for pattern in LEGACY + UPGRADE.get(path, []):
        rest = re.sub(pattern, "", rest)
    return not OLD.search(rest)


def main(root):
    problems = []
    for folder, dirs, names in os.walk(root):
        dirs[:] = [d for d in dirs if d != ".git"]
        for name in names:
            full = os.path.join(folder, name)
            path = os.path.relpath(full, root).replace(os.sep, "/")
            if OLD.search(path) and not any(re.fullmatch(p, path) for p in MIGRATION_FILES):
                problems.append(f"{path}: the file name uses the old name")
            if any(re.fullmatch(p, path) for p in MIGRATION_FILES):
                continue
            try:
                with open(full, encoding="utf-8") as f:
                    lines = f.readlines()
            except (UnicodeDecodeError, OSError):
                continue
            for number, line in enumerate(lines, 1):
                if OLD.search(line) and not allowed(path, line):
                    problems.append(f"{path}:{number}: {line.strip()[:120]}")
    for p in problems:
        print(p)
    if problems:
        print(f"{len(problems)} uses of the old name; rename them, or list a deliberate one in scripts/check-old-names.py", file=sys.stderr)
        return 1
    print("old-names-ok")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else "."))
