#!/usr/bin/env python3
"""Check selected service sources/dependencies and production binary symbols.

Builds a temporary local binary only; no listener, enrollment, model, Docker
deployment, release publication or experiment is started.
"""
import json
import os
from pathlib import Path
import subprocess
import tempfile


def run(*args):
    return subprocess.run(args, check=True, text=True, capture_output=True).stdout


def packages(tags):
    args = ["go", "list", "-deps", "-json"]
    if tags:
        args += ["-tags", tags]
    raw = run(*args, "./cmd/5xb")
    decoder = json.JSONDecoder()
    result = {}
    while raw.strip():
        value, end = decoder.raw_decode(raw.lstrip())
        result[value["ImportPath"]] = value
        raw = raw.lstrip()[end:]
    return result


def main():
    os.chdir(Path(__file__).resolve().parent.parent)
    # A cache in the temporary directory works in restricted workspaces and
    # on any platform.
    os.environ.setdefault("GOCACHE", os.path.join(tempfile.gettempdir(), "blackboard-go-cache"))
    development = packages("")
    production = packages("production")
    audited = packages("production privateaudit")
    profiles = {
        "github.com/alpenlogic/number-five/internal/calls": "journal_development.go",
        "github.com/alpenlogic/number-five/internal/transport/rest": "routes_development.go",
        "github.com/alpenlogic/number-five/cmd/5xb": "profile_development.go",
    }
    for package, recorder in profiles.items():
        if recorder not in development[package].get("GoFiles", []):
            raise RuntimeError("development positive control missing: " + recorder)
    for package in production.values():
        for filename in package.get("GoFiles", []) + package.get("CgoFiles", []):
            if filename.endswith("_development.go"):
                raise RuntimeError("development implementation selected: " + filename)
    for package in ["github.com/alpenlogic/number-five/internal/inbox"]:
        if package in production:
            raise RuntimeError("unexpected production service dependency: " + package)
    if "github.com/alpenlogic/number-five/internal/inbox" not in development:
        raise RuntimeError("development plaintext-inbox positive control missing")
    # Private audit is only in the private-audit build, never in the public
    # production build or developer builds.
    audit_packages = ["github.com/alpenlogic/number-five/internal/privateaudit", "github.com/alpenlogic/number-five/internal/auditenvelope"]
    hooks = {"github.com/alpenlogic/number-five/internal/calls": "privateaudit_enabled.go", "github.com/alpenlogic/number-five/cmd/5xb": "privateaudit_enabled.go"}
    for graph, name in [(production, "production"), (development, "development")]:
        for package in audit_packages:
            if package in graph:
                raise RuntimeError(name + " build contains private audit: " + package)
        for package, hook in hooks.items():
            if hook in graph[package].get("GoFiles", []):
                raise RuntimeError(name + " build selects the audit hook: " + hook)
    for package in audit_packages:
        if package not in audited:
            raise RuntimeError("private-audit positive control missing: " + package)
    for package, hook in hooks.items():
        if hook not in audited[package].get("GoFiles", []):
            raise RuntimeError("private-audit positive control missing: " + hook)
    for package in audited.values():
        for filename in package.get("GoFiles", []) + package.get("CgoFiles", []):
            if filename.endswith("_development.go"):
                raise RuntimeError("development implementation selected in the private-audit build: " + filename)
    for package in ["github.com/alpenlogic/number-five/internal/inbox"]:
        if package in audited:
            raise RuntimeError("unexpected private-audit service dependency: " + package)
    with tempfile.TemporaryDirectory(prefix="5xb-production-privacy-") as directory:
        binary = str(Path(directory) / "5xb")
        run("go", "build", "-tags", "production", "-o", binary, "./cmd/5xb")
        symbols = run("go", "tool", "nm", binary)
        for symbol in [
            "github.com/alpenlogic/number-five/internal/calls.(*journal).reader",
            "github.com/alpenlogic/number-five/internal/transport/rest.(*Server).transcript",
            "github.com/alpenlogic/number-five/internal/transport/rest.(*Server).contact",
            "github.com/alpenlogic/number-five/internal/transport/rest.(*Server).inbox",
            "github.com/alpenlogic/number-five/internal/inbox.",
            "github.com/alpenlogic/number-five/internal/privateaudit.",
            "github.com/alpenlogic/number-five/internal/auditenvelope.",
        ]:
            if symbol in symbols:
                raise RuntimeError("excluded implementation in the production binary: " + symbol)
    print("Production source/dependency graph and binary exclude development recorders, archive/note routes, plaintext inbox and private audit.")
    print("The private-audit build selects its audit hook and still excludes development recorders.")
    print("Development positive controls passed. Run make test-production for HTTP payload-marker and common protocol checks.")


if __name__ == "__main__":
    main()
