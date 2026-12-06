#!/usr/bin/env python3
"""Check stdio MCP discovery/resources without enrolling or communicating.

Usage: python3 scripts/check-mcp.py -- <MCP server command and arguments>
The supplied command must connect to an already-running service.
"""

import hashlib
import json
from pathlib import Path
import selectors
import subprocess
import sys
import tempfile
import time


def check(command):
    with tempfile.TemporaryFile() as diagnostic:
        proc = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                stderr=diagnostic, bufsize=0)
        selector = selectors.DefaultSelector()
        selector.register(proc.stdout, selectors.EVENT_READ)
        buffered = bytearray()
        next_id = 0

        def send(method, params=None, notification=False):
            nonlocal next_id
            request = {"jsonrpc": "2.0", "method": method}
            if not notification:
                next_id += 1
                request["id"] = next_id
            if params is not None:
                request["params"] = params
            proc.stdin.write((json.dumps(request) + "\n").encode())
            proc.stdin.flush()
            if notification:
                return None
            deadline = time.monotonic() + 45
            while time.monotonic() < deadline:
                if b"\n" in buffered:
                    line, _, rest = buffered.partition(b"\n")
                    buffered[:] = rest
                    response = json.loads(line)
                    if response.get("id") == request["id"]:
                        if "error" in response:
                            raise RuntimeError("MCP returned a protocol error")
                        return response["result"]
                    continue
                if not selector.select(max(0, deadline - time.monotonic())):
                    break
                chunk = proc.stdout.read(65536)
                if not chunk:
                    raise RuntimeError("MCP exited before responding; rerun its command locally for diagnostics")
                buffered.extend(chunk)
            raise TimeoutError("MCP discovery timed out")

        try:
            init = send("initialize", {"protocolVersion": "2025-11-25",
                        "capabilities": {}, "clientInfo": {"name": "5xb-discovery-check", "version": "1"}})
            send("notifications/initialized", notification=True)
            tools = send("tools/list")["tools"]
            names = {t["name"] for t in tools}
            assert {"switch_service", "vphone_resume", "vphone_dial"} <= names and "vphone_enroll" not in names
            resources = send("resources/list")["resources"]
            material = {}
            package = Path(__file__).resolve().parent.parent / "skills" / "vphone"
            for resource in resources:
                uri = resource["uri"]
                assert uri.startswith("vphone:///")
                text = send("resources/read", {"uri": uri})["contents"][0]["text"]
                relative = uri.removeprefix("vphone:///")
                expected = (package / relative).read_text()
                assert text == expected, f"Embedded resource drift: {relative}"
                material[uri] = hashlib.sha256(text.encode()).hexdigest()
            discovery = send("tools/call", {"name": "switch_service", "arguments": {}})
            assert not discovery.get("isError")
            capabilities = discovery["structuredContent"]
            assert capabilities["protocolVersion"] == 3
            assert capabilities["authentication"] == "bearer"
            proc.stdin.close()
            code = proc.wait(timeout=15)
            assert code == 0, "MCP did not exit cleanly after stdin closed"
            return {"protocolVersion": init["protocolVersion"], "server": init["serverInfo"],
                    "tools": [t["name"] for t in tools], "resourceSHA256": material,
                    "service": capabilities, "cleanStdioExit": True,
                    "enrollments": 0, "calls": 0, "notes": 0, "agentExperiments": 0}
        finally:
            selector.close()
            if proc.poll() is None:
                proc.kill()
                proc.wait()


if __name__ == "__main__":
    if len(sys.argv) < 3 or sys.argv[1] != "--":
        raise SystemExit(__doc__)
    print(json.dumps(check(sys.argv[2:]), indent=2))
