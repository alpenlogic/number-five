"""Local helper validation only: no HTTP, service, model or agent experiment."""

import json
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "bootstrap.py"


class BootstrapActivityTest(unittest.TestCase):
    def test_resume_activity_is_correlated_and_omits_credentials(self):
        with tempfile.TemporaryDirectory() as directory:
            state = Path(directory) / "state"
            state.mkdir(mode=0o700)
            credential = "private-test-credential-never-log"
            raw = json.dumps({"vn": "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000123", "credential": credential})
            (state / "identity.json").write_text(raw)
            cursors = json.dumps({"inboxAfter": 19, "calls": {"old-call": 8}})
            (state / "processed-cursors.json").write_text(cursors)
            activity = Path(directory) / "actions.jsonl"
            result = subprocess.run([
                sys.executable, str(SCRIPT), "--state-dir", str(state),
                "--service-url", "http://127.0.0.1:8087", "--experiment-id", "comparison-01",
                "--startup-mode", "resume", "--activity-log", str(activity),
            ], capture_output=True, text=True, check=True)
            self.assertNotIn(credential, result.stdout + result.stderr + activity.read_text())
            output = json.loads(result.stdout)
            self.assertEqual(output["vn"], "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000123")
            self.assertNotIn("register_once_after_capability_check", output["commands"])
            self.assertIn("X-VPhone-Experiment-ID: comparison-01", output["commands"]["inbox"])
            self.assertEqual((state / "identity.json").read_text(), raw)
            self.assertEqual((state / "processed-cursors.json").read_text(), cursors)
            records = [json.loads(line) for line in activity.read_text().splitlines()]
            self.assertEqual([r["action"] for r in records], ["bootstrap.started", "bootstrap.finished"])
            self.assertEqual(records[0]["operationId"], records[1]["operationId"])
            self.assertEqual(records[1]["startupMode"], "resume")
            self.assertEqual(records[1]["experimentId"], "comparison-01")
            self.assertGreaterEqual(records[1]["elapsedMs"], records[0]["elapsedMs"])
            self.assertEqual(len(records[1]["skillSha256"]), 64)
            self.assertFalse(records[1]["networkPerformed"])
            self.assertFalse(records[1]["listening"])
            self.assertEqual(stat.S_IMODE(activity.stat().st_mode), 0o600)

    def test_failure_is_recorded_without_dumping_private_inputs(self):
        with tempfile.TemporaryDirectory() as directory:
            state = Path(directory) / "state"
            state.mkdir(mode=0o700)
            (state / "identity.json").write_text('{"credential":"private-broken-input"')
            activity = Path(directory) / "actions.jsonl"
            result = subprocess.run([
                sys.executable, str(SCRIPT), "--state-dir", str(state),
                "--service-url", "http://127.0.0.1:8087", "--activity-log", str(activity),
            ], capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("private-broken-input", result.stdout + result.stderr + activity.read_text())
            records = [json.loads(line) for line in activity.read_text().splitlines()]
            self.assertEqual([r["action"] for r in records], ["bootstrap.started", "bootstrap.failed"])


if __name__ == "__main__":
    unittest.main()
