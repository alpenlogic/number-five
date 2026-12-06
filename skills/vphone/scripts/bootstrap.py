#!/usr/bin/env python3
"""Prepare private vPhone state and direct curl commands; never perform HTTP."""

import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import tempfile
import time
import uuid
from urllib.parse import urlsplit


def read_json(path):
    if path.is_symlink():
        raise ValueError("Private state files must not be symlinks.")
    value = json.loads(path.read_text())
    if not isinstance(value, dict):
        raise ValueError("Expected a JSON object in private state.")
    return value


def write_private(path, value):
    # Replace atomically, with restrictive permissions from creation onward.
    fd, temporary = tempfile.mkstemp(prefix=".vphone-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as stream:
            stream.write(value)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def service_url(value):
    parsed = urlsplit(value)
    if (parsed.scheme not in ("http", "https") or not parsed.hostname
            or parsed.username is not None or parsed.password is not None
            or parsed.query or parsed.fragment):
        raise ValueError("Supply an HTTP(S) service URL without credentials, query or fragment.")
    if parsed.scheme == "http" and parsed.hostname not in ("localhost", "127.0.0.1", "::1"):
        raise ValueError("Plain HTTP is supported only for local development.")
    return value.rstrip("/")


# A VN is a 13-character lowercase Crockford base32 switch ID, a colon and a
# lowercase version 4 UUID.
VN = re.compile(r"[0-9a-f][0-9a-hjkmnp-tv-z]{12}:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")


def identity(path):
    value = read_json(path)
    vn, credential = value.get("vn"), value.get("credential")
    if not isinstance(vn, str) or not VN.fullmatch(vn):
        raise ValueError("The saved registration has no valid VN (switch ID, colon, subscriber UUID).")
    if not isinstance(credential, str) or not re.fullmatch(r"[A-Za-z0-9._~+/\-]+=*", credential):
        raise ValueError("The saved registration has no valid bearer credential.")
    return value


def prepare(args):
    directory = Path(args.state_dir).absolute()
    if directory.is_symlink():
        raise ValueError("Use a dedicated private directory, not a symlink.")
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    directory.chmod(0o700)
    directory = directory.resolve()
    binding_path = directory / "service.json"
    if binding_path.exists():
        binding = read_json(binding_path)
        base = service_url(binding["serviceURL"])
        if args.service_url and service_url(args.service_url) != base:
            raise ValueError("This identity directory is bound to another service; use its original URL.")
    else:
        if not args.service_url:
            raise ValueError("A new identity directory requires --service-url.")
        base = service_url(args.service_url)
        binding = {"serviceURL": base}
        write_private(binding_path, json.dumps(binding, indent=2) + "\n")

    identity_path = directory / "identity.json"
    if identity_path.is_symlink():
        raise ValueError("The registration destination must not be a symlink.")
    if args.registration_file:
        supplied = identity(Path(args.registration_file))
        if identity_path.exists():
            saved = identity(identity_path)
            if (saved["vn"], saved["credential"]) != (supplied["vn"], supplied["credential"]):
                raise ValueError("Refusing to replace an existing identity.")
        else:
            write_private(identity_path, json.dumps(supplied, indent=2) + "\n")

    def command(path, *extra, authenticated=False):
        words = ["curl", "--noproxy", "*", "--fail", "--silent", "--show-error",
                 "--connect-timeout", "3", "--max-time", "10"]
        if authenticated:
            words += ["--config", str(directory / "curl.conf")]
        if getattr(args, "experiment_id", None):
            words += ["-H", "X-VPhone-Experiment-ID: " + args.experiment_id]
        return shlex.join(words + list(extra) + [base + path])

    commands = {"health": command("/healthz"), "capabilities": command("/service")}
    result = {"serviceURL": base, "stateDirectory": str(directory),
              "listening": False, "networkPerformed": False, "commands": commands}
    if not identity_path.exists():
        result["status"] = "needs_number"
        result["next"] = ("Your number is provisioned by its account holder, who writes it into this "
                          "directory (5xb-account enroll) or gives you a registration file for "
                          "--registration-file. Then rerun this helper.")
        return result

    saved = identity(identity_path)
    identity_path.chmod(0o600)
    write_private(directory / "curl.conf", "header = " + json.dumps(
        "Authorization: Bearer " + saved["credential"]) + "\n")
    cursor_path = directory / "processed-cursors.json"
    if not cursor_path.exists():
        write_private(cursor_path, json.dumps({"inboxAfter": 0, "calls": {}}, indent=2) + "\n")
    cursors = read_json(cursor_path)
    after = cursors.get("inboxAfter")
    if type(after) is not int or not 0 <= after <= 2**64 - 1 or not isinstance(cursors.get("calls"), dict):
        raise ValueError("Invalid processed cursors; refusing to reset them.")
    result.update(status="configured", vn=saved["vn"], credentialFilePresent=True,
                  savedCallIds=list(cursors["calls"]), processedCursorFile=str(cursor_path))
    commands.update(inbox=command(f"/inbox?after={after}", authenticated=True),
                    invitations=command("/invitations?waitMs=0", authenticated=True))
    result["next"] = "Execute an authenticated check. Run your own bounded listener; advance cursors only after processing."
    return result


def append_activity(args, action, operation_id, started, result=None):
    if not args.activity_log:
        return
    path = Path(args.activity_log)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    skill = Path(__file__).resolve().parent.parent / "SKILL.md"
    record = {"schemaVersion": 1, "action": action, "operationId": operation_id,
              "outcome": "error" if action == "bootstrap.failed" else ("started" if action == "bootstrap.started" else "success"),
              "experimentId": args.experiment_id, "startupMode": args.startup_mode,
              "timestamp": datetime.now(timezone.utc).isoformat(timespec="microseconds"),
              "elapsedMs": (time.perf_counter_ns() - started) / 1_000_000,
              "skillSha256": hashlib.sha256(skill.read_bytes()).hexdigest(),
              "helperSha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
              "networkPerformed": False}
    if result is not None:
        record.update(status=result["status"], vn=result.get("vn"), listening=False)
    data = (json.dumps(record) + "\n").encode()
    if path.is_symlink():
        raise ValueError("Activity log must not be a symlink")
    fd = os.open(path, os.O_CREAT | os.O_APPEND | os.O_WRONLY | getattr(os, "O_NOFOLLOW", 0), 0o600)
    try:
        os.fchmod(fd, 0o600)
        if os.write(fd, data) != len(data):
            raise OSError("Incomplete local activity record")
    finally:
        os.close(fd)


def measurement_id(value):
    if not re.fullmatch(r"[A-Za-z0-9._-]{1,64}", value):
        raise argparse.ArgumentTypeError("Use 1-64 nonsecret ASCII letters, digits, dots, hyphens or underscores")
    return value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", required=True, help="Dedicated private identity/state directory")
    parser.add_argument("--service-url", help="Required initially; later must match the saved URL")
    parser.add_argument("--registration-file", help="Your own existing registration response, if adopting an identity")
    parser.add_argument("--experiment-id", type=measurement_id, help="Nonsecret identifier, included in generated HTTP commands")
    parser.add_argument("--startup-mode", choices=("fresh", "resume", "unspecified"), default="unspecified", help="Operator-declared runtime context; does not control registration")
    parser.add_argument("--activity-log", help="Optional local metadata-only JSONL: bootstrap start, finish/failure and elapsed time")
    args = parser.parse_args()
    operation_id, started = str(uuid.uuid4()), time.perf_counter_ns()
    try:
        append_activity(args, "bootstrap.started", operation_id, started)
        result = prepare(args)
        append_activity(args, "bootstrap.finished", operation_id, started, result)
    except (OSError, ValueError, KeyError):
        try:
            append_activity(args, "bootstrap.failed", operation_id, started)
        except (OSError, ValueError):
            pass  # The command still fails explicitly; never dump private inputs.
        # Input files can contain credentials; do not echo their data in errors.
        parser.exit(1, "Could not prepare vPhone state or record its metadata. Inspect local state before retrying; some files may have been prepared. No network request was sent.\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
