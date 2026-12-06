"""Checks the Homebrew kit's scripts without Homebrew:

- the viewers' participant colors: per call, initiator white, only when asked
  or on a terminal;
- the viewers' native mode (NUMBER_FIVE_LOGS): direct reads from a log directory
  whose path has spaces, only journal files, partial lines left for later,
  and a file that is replaced read again;
- the viewers finding the switch container without NUMBER_FIVE_CONTAINER: the
  one running Compose 5xb service, else the kit's name, never a guess
  among several;
- the builds embedding no license key;
- the text files published in the public tap and its archives (the formula,
  guides, viewers and skill) naming no person, private host or email address, and the formula downloading only from the tap's
  release.

  python3 -I packaging/homebrew/test_kit.py
"""
import json
import os
import shutil
import re
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
TOOLS = os.path.join(HERE, "..", "beta", "kit", "tools")


def event(seq, message, at):
    return json.dumps({"type": "MESSAGE", "callId": "abc123", "sequence": seq, "sourceVN": "x:11111111", "message": message, "committedAt": at}) + "\n"


class Colors(unittest.TestCase):
    def env(self, **overrides):
        env = {k: v for k, v in os.environ.items() if k not in ("NO_COLOR", "NUMBER_FIVE_COLOR")}
        env["TERM"] = "xterm"
        env.update(overrides)
        return env

    def pp(self, lines, **env):
        return subprocess.run([sys.executable, "-I", os.path.join(TOOLS, "5xb-pp")], input="".join(lines), env=self.env(**env), capture_output=True, text=True, check=True).stdout

    def pp_on_terminal(self, lines, **env):
        """5xb-pp's output as written to a (pseudo) terminal."""
        import pty
        import select
        main, sub = pty.openpty()
        p = subprocess.Popen([sys.executable, "-I", os.path.join(TOOLS, "5xb-pp")], stdin=subprocess.PIPE, env=self.env(**env), stdout=sub)
        os.close(sub)
        p.stdin.write("".join(lines).encode())
        p.stdin.close()
        # Read while it runs: some systems drop a terminal's unread output
        # once the writer exits.
        out = b""
        while True:
            ready, _, _ = select.select([main], [], [], 5)
            if not ready:
                break
            try:
                chunk = os.read(main, 4096)
            except OSError:
                break
            if not chunk:
                break
            out += chunk
        os.close(main)
        p.wait()
        return out.decode()

    def test_each_call_colors_its_initiator_white_then_others_by_appearance(self):
        def ev(call, seq, src, kind="MESSAGE", msg="hi"):
            return json.dumps({"type": kind, "callId": call, "sequence": seq, "sourceVN": "s:" + src, "message": msg, "committedAt": "2026-11-01T00:00:0%dZ" % seq}) + "\n"
        out = self.pp([ev("c1", 1, "aaaaaaaa", "CALL_CREATED", ""), ev("c1", 2, "bbbbbbbb", msg="one\ntwo"), ev("c1", 3, "cccccccc"),
                       ev("c2", 4, "bbbbbbbb", "CALL_CREATED", ""), ev("c2", 5, "aaaaaaaa")], NUMBER_FIVE_COLOR="always")
        lines = out.splitlines()
        self.assertTrue(lines[0].startswith("\x1b[97m") and "aaaaaaaa" in lines[0])
        self.assertTrue(all(l.startswith("\x1b[93m") and l.endswith("\x1b[0m") for l in lines[1:4]), lines[1:4])
        self.assertTrue(lines[4].startswith("\x1b[92m") and "cccccccc" in lines[4])
        # Colors belong to the call: in c2, b started it and a is second.
        self.assertTrue(lines[6].startswith("\x1b[97m") and "bbbbbbbb" in lines[6])
        self.assertTrue(lines[7].startswith("\x1b[93m") and "aaaaaaaa" in lines[7])

    def test_notes_are_italic_and_call_events_are_not(self):
        note = json.dumps({"type": "CONTACT_MESSAGE", "sequence": 1, "sourceVN": "s:aaaaaaaa", "destinationVN": "s:bbbbbbbb", "message": "one\ntwo", "committedAt": "2026-11-01T00:00:01Z"}) + "\n"
        lines = self.pp([note, event(2, "hi", "2026-11-01T00:00:02Z")], NUMBER_FIVE_COLOR="always").splitlines()
        self.assertTrue(all(l.startswith("\x1b[3;97m") for l in lines[:3]), lines)
        self.assertTrue(lines[3].startswith("\x1b[97m"), lines)
        self.assertNotIn("\x1b[", self.pp([note], NUMBER_FIVE_COLOR="never"))

    def test_color_on_a_terminal_unless_turned_off(self):
        line = event(1, "plain", "2026-11-01T00:00:01Z")
        self.assertNotIn("\x1b[", self.pp([line]))  # a pipe
        self.assertIn("\x1b[97m", self.pp_on_terminal([line]))
        self.assertNotIn("\x1b[", self.pp_on_terminal([line], NO_COLOR="1"))
        self.assertNotIn("\x1b[", self.pp_on_terminal([line], NUMBER_FIVE_COLOR="never"))
        self.assertNotIn("\x1b[", self.pp_on_terminal([line], TERM="dumb"))
        # An explicit request wins over NO_COLOR.
        self.assertIn("\x1b[97m", self.pp([line], NUMBER_FIVE_COLOR="always", NO_COLOR="1"))

    def test_holder_names_show_beside_numbers(self):
        dev, rev, other, gone = ("s:aaaaaaaa-0000", "s:bbbbbbbb-0000", "s:cccccccc-0000", "s:dddddddd-0000")
        with tempfile.TemporaryDirectory() as home:
            os.mkdir(os.path.join(home, ".5xb"))
            with open(os.path.join(home, ".5xb", "assignments.json"), "w") as f:
                json.dump({"version": 1, "assignments": [{"vn": dev, "label": "dev", "state": "active"},
                                                         {"vn": rev, "label": "reviewer", "state": "active"},
                                                         {"vn": gone, "label": "old", "state": "removed"}]}, f)
            with open(os.path.join(home, ".5xb", "trust.json"), "w") as f:
                json.dump({"version": 1, "names": {rev: "Reviewer", other: "Codex"}}, f)
            lines = [json.dumps({"type": "MESSAGE", "callId": "c1", "sequence": i, "sourceVN": vn, "message": "m", "committedAt": "2026-11-01T00:00:0%dZ" % i}) + "\n"
                     for i, vn in enumerate((dev, rev, other, gone), 1)]
            out = self.pp(lines, HOME=home)
        self.assertIn("dev (aaaaaaaa)", out)
        self.assertIn("Reviewer (bbbbbbbb)", out)  # a -name wins over the label
        self.assertIn("Codex (cccccccc)", out)
        self.assertNotIn("old", out)  # a removed assignment names nothing
        self.assertIn("dddddddd", out)
        # Without either file, numbers show alone.
        with tempfile.TemporaryDirectory() as home:
            self.assertTrue(self.pp(lines[:1], HOME=home).splitlines()[0].endswith("MESSAGE  aaaaaaaa"))

    def test_watch_colors_by_call_too(self):
        with tempfile.TemporaryDirectory() as logs:
            with open(os.path.join(logs, "blackboard-abc123.jsonl"), "w") as f:
                f.write(json.dumps({"type": "CALL_CREATED", "callId": "abc123", "sequence": 1, "sourceVN": "s:aaaaaaaa", "committedAt": "2026-11-01T00:00:01Z"}) + "\n")
                f.write(json.dumps({"type": "MESSAGE", "callId": "abc123", "sequence": 2, "sourceVN": "s:bbbbbbbb", "message": "hi", "committedAt": "2026-11-01T00:00:02Z"}) + "\n")
            with open(os.path.join(logs, "contact-inbox.jsonl"), "w") as f:
                f.write(json.dumps({"type": "CONTACT_MESSAGE", "sequence": 1, "sourceVN": "s:cccccccc", "destinationVN": "s:aaaaaaaa", "message": "note", "committedAt": "2026-11-01T00:00:03Z"}) + "\n")
            p = subprocess.Popen([sys.executable, "-I", os.path.join(TOOLS, "5xb-watch"), "--all"], env=self.env(NUMBER_FIVE_LOGS=logs, NUMBER_FIVE_COLOR="always", NUMBER_FIVE_CONTAINER="no-such-container"), stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
            lines = [p.stdout.readline() for _ in range(4)]
            p.terminate()
            p.communicate()
        calls = [l for l in lines if " call " in l]
        notes = [l for l in lines if "NOTE" in l]
        self.assertTrue(calls[0].startswith("\x1b[97m") and "aaaaaaaa" in calls[0], lines)
        self.assertTrue(calls[1].startswith("\x1b[93m") and "bbbbbbbb" in calls[1], lines)
        self.assertTrue(len(notes) == 1 and notes[0].startswith("\x1b[3;97m"), lines)


class LocalLogs(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.logs = os.path.join(self.tmp.name, "my logs")
        os.mkdir(self.logs)
        self.journal = os.path.join(self.logs, "blackboard-abc123.jsonl")
        with open(self.journal, "w") as f:
            f.write(event(2, "second", "2026-11-01T00:00:02Z"))
            f.write(event(1, "first", "2026-11-01T00:00:01Z"))
            f.write('{"type":"MESSAGE","message":"partial')
        with open(os.path.join(self.logs, "audit-abc123-0.vsa"), "w") as f:
            f.write(event(9, "audit secret", "2026-11-01T00:00:09Z"))
        with open(os.path.join(self.logs, "notes.txt"), "w") as f:
            f.write(event(8, "stray file", "2026-11-01T00:00:08Z"))
        with open(os.path.join(self.logs, "blackboard-not-a-call.jsonl"), "w") as f:
            f.write(event(7, "stray journal", "2026-11-01T00:00:07Z"))
        self.env = dict(os.environ, NUMBER_FIVE_LOGS=self.logs, NUMBER_FIVE_CONTAINER="no-such-container")

    def tearDown(self):
        self.tmp.cleanup()

    def test_log_reads_journals_in_commit_order(self):
        out = subprocess.run([os.path.join(TOOLS, "5xb-log"), "--raw"], env=self.env, capture_output=True, text=True, check=True).stdout
        self.assertEqual([json.loads(l)["message"] for l in out.splitlines()], ["first", "second"])

    def test_tail_follows_complete_lines_only(self):
        p = subprocess.Popen([sys.executable, "-I", os.path.join(TOOLS, "5xb-tail"), "--raw", "-n", "10"], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        try:
            time.sleep(1)
            with open(self.journal, "a") as f:
                f.write('"}\n')  # the partial line is now complete
                f.write(event(3, "third", "2026-11-01T00:00:03Z"))
            time.sleep(3)
        finally:
            p.terminate()
        out = p.communicate(timeout=5)[0]
        messages = [json.loads(l).get("message") for l in out.splitlines()]
        self.assertEqual(messages, ["first", "second", "partial", "third"])

    def replace_journal(self, size):
        """Replace the journal with another file of the given size."""
        line = event(1, "fresh", "2026-11-01T00:00:05Z")
        padding = max(size - len(line), 0)
        os.replace(self.journal, self.journal + ".old")
        with open(self.journal, "w") as f:
            f.write(line[:-2] + " " * padding + line[-2:])

    def test_replacements_of_any_size_are_read_again(self):
        for tool, args in [("5xb-watch", ["--all"]), ("5xb-tail", ["--raw", "-n", "10"])]:
            for grow in (-40, 0, 50):
                with self.subTest(tool=tool, grow=grow):
                    self.tearDown()  # a fresh log directory for each case
                    self.setUp()
                    p = subprocess.Popen([sys.executable, "-I", os.path.join(TOOLS, tool)] + args, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
                    try:
                        time.sleep(1)
                        self.replace_journal(os.path.getsize(self.journal) + grow)
                        time.sleep(5)  # at least two polls after the replacement
                    finally:
                        p.terminate()
                    self.assertEqual(p.communicate(timeout=5)[0].count("fresh"), 1)

    def test_watch_reads_a_replaced_file_again(self):
        p = subprocess.Popen([sys.executable, "-I", os.path.join(TOOLS, "5xb-watch"), "--all"], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        try:
            time.sleep(1)
            os.replace(self.journal, self.journal + ".old")
            with open(self.journal, "w") as f:
                f.write(event(1, "fresh", "2026-11-01T00:00:05Z"))
            time.sleep(3)
        finally:
            p.terminate()
        out = p.communicate(timeout=5)[0]
        self.assertIn("first", out)
        self.assertIn("fresh", out)
        self.assertNotIn("audit secret", out)
        self.assertNotIn("stray file", out)
        self.assertNotIn("stray journal", out)


class FindContainer(unittest.TestCase):
    """A fake docker answers ps with the given names and records each call."""

    def run_log(self, names, **env):
        with tempfile.TemporaryDirectory() as tmp:
            calls = os.path.join(tmp, "calls")
            with open(os.path.join(tmp, "docker"), "w") as f:
                f.write(f"""#!/bin/sh
echo "$*" >> '{calls}'
[ "$1" = ps ] && printf '%s\\n' {" ".join(names)}
exit 0
""")
            os.chmod(os.path.join(tmp, "docker"), 0o755)
            base = {k: v for k, v in os.environ.items() if k not in ("NUMBER_FIVE_CONTAINER", "NUMBER_FIVE_LOGS", "NUMBER_FIVE_REMOTE")}
            base["PATH"] = tmp + os.pathsep + base["PATH"]
            base.update(env)
            p = subprocess.run([os.path.join(TOOLS, "5xb-log"), "--raw"], env=base, capture_output=True, text=True)
            with open(calls) as f:
                return p, [l.split()[:2] for l in f if l.startswith("exec")]

    def test_one_running_switch_is_used(self):
        p, execs = self.run_log(["5xb-dev-5xb-1"])
        self.assertEqual((p.returncode, execs), (0, [["exec", "5xb-dev-5xb-1"]]), p.stderr)

    def test_none_running_falls_back_to_the_kit_name(self):
        p, execs = self.run_log([])
        self.assertEqual(execs, [["exec", "5xb-5xb-1"]], p.stderr)

    def test_several_running_is_refused(self):
        p, execs = self.run_log(["5xb-5xb-1", "5xb-dev-5xb-1"])
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("set NUMBER_FIVE_CONTAINER", p.stderr)
        self.assertEqual(execs, [])

    def test_explicit_container_wins(self):
        p, execs = self.run_log(["5xb-dev-5xb-1"], NUMBER_FIVE_CONTAINER="mine")
        self.assertEqual(execs, [["exec", "mine"]], p.stderr)

    def test_python_viewers_agree(self):
        with tempfile.TemporaryDirectory() as tmp:
            with open(os.path.join(tmp, "docker"), "w") as f:
                f.write("#!/bin/sh\n[ \"$1\" = ps ] && echo 5xb-dev-5xb-1\nexit 0\n")
            os.chmod(os.path.join(tmp, "docker"), 0o755)
            env = {k: v for k, v in os.environ.items() if k not in ("NUMBER_FIVE_CONTAINER", "NUMBER_FIVE_LOGS", "NUMBER_FIVE_REMOTE")}
            env["PATH"] = tmp + os.pathsep + env["PATH"]
            for tool, banner in (("5xb-tail", "following 5xb-dev-5xb-1"), ("5xb-watch", "Watching 5xb-dev-5xb-1")):
                args = [sys.executable, "-I", os.path.join(TOOLS, tool)] + (["--raw"] if tool == "5xb-tail" else [])
                p = subprocess.Popen(args, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
                time.sleep(1)
                p.terminate()
                self.assertIn(banner, p.communicate(timeout=5)[0], tool)


class Unlicensed(unittest.TestCase):
    def test_packages_embed_no_license_key_and_check_none(self):
        for path in ("homebrew/build.sh", "beta/build.sh", "beta/Dockerfile"):
            with open(os.path.join(HERE, "..", path)) as f:
                text = f.read()
            for word in ("distributed", "licensePublicKey", "LICENSE_PUBLIC_KEY", "license public key"):
                self.assertNotIn(word, text, path)


class DockerMigrate(unittest.TestCase):
    def test_source_and_kit_copies_match(self):
        root = os.path.join(HERE, "..", "..")
        with open(os.path.join(root, "scripts", "5xb-docker-migrate.sh"), "rb") as a, \
                open(os.path.join(root, "packaging", "beta", "kit", "scripts", "5xb-docker-migrate.sh"), "rb") as b:
            self.assertEqual(a.read(), b.read(), "edit both copies of 5xb-docker-migrate.sh together")

    def copy(self, fakes=None, prepare=None):
        """Runs the script's volume copy between two local folders, with
        fake commands in front of PATH. Returns (exit code, new folder)."""
        script = os.path.join(HERE, "..", "..", "scripts", "5xb-docker-migrate.sh")
        tmp = tempfile.mkdtemp()
        self.addCleanup(lambda: (subprocess.run(["chmod", "-R", "u+rwx", tmp]), shutil.rmtree(tmp)))
        old, new, bindir = (os.path.join(tmp, n) for n in ("old", "new", "bin"))
        for d in (old, new, bindir):
            os.mkdir(d)
        os.mkdir(os.path.join(old, "logs"))
        for name, data in (("admin.sqlite", "db"), ("logs/call-1.jsonl", "{}\n"), ("admin.sqlite.lock", "")):
            with open(os.path.join(old, name), "w") as f:
                f.write(data)
        for name, body in (fakes or {}).items():
            path = os.path.join(bindir, name)
            with open(path, "w") as f:
                f.write("#!/bin/bash\n" + body)
            os.chmod(path, 0o755)
        if prepare:
            prepare(old)
        env = dict(os.environ, PATH=bindir + os.pathsep + os.environ["PATH"])
        p = subprocess.run(["bash", script, "__copy", old, new, "stamp"], env=env, capture_output=True, text=True)
        return p.returncode, new

    def test_copy_succeeds_and_leaves_out_locks(self):
        code, new = self.copy()
        self.assertEqual(code, 0)
        self.assertTrue(os.path.exists(os.path.join(new, "logs", "call-1.jsonl")))
        self.assertFalse(os.path.exists(os.path.join(new, "admin.sqlite.lock")))

    def test_every_failure_stops_the_copy(self):
        real_tar = shutil.which("tar")
        cases = {
            # A source read error after a valid archive: extraction succeeds.
            "tar source": {"tar": 'if [ "$3" = -cf ] || [ "$4" = -cf ] || [[ " $* " == *" -cf "* ]]; then "%s" -cf - -T /dev/null; echo fail >&2; exit 1; fi; exec "%s" "$@"\n' % (real_tar, real_tar)},
            "checksum": {"sha256sum": "echo fail >&2; exit 1\n"},
            "sort": {"sort": "cat >/dev/null; exit 1\n"},
            "different copy": {"tar": '[[ " $* " == *" -xpf "* ]] && { cat >/dev/null; exit 0; }; exec "%s" "$@"\n' % real_tar},
        }
        for name, fakes in cases.items():
            with self.subTest(name):
                code, _ = self.copy(fakes)
                self.assertNotEqual(code, 0)
        with self.subTest("unreadable folder"):
            if os.geteuid() != 0:
                code, _ = self.copy(prepare=lambda old: os.chmod(os.path.join(old, "logs"), 0))
                self.assertNotEqual(code, 0)


class PublicFiles(unittest.TestCase):
    def published(self):
        """Every text file build.sh puts in the tap or the release archives."""
        root = os.path.join(HERE, "..", "..")
        files = [os.path.join(HERE, n) for n in ("START-HERE.md", "README.md", "PROMPTS.md", "number-five.rb.in", "5xb.json")]
        files += [os.path.join(TOOLS, n) for n in os.listdir(TOOLS) if os.path.isfile(os.path.join(TOOLS, n))]
        skill = os.path.join(root, "skills", "vphone")
        for d, dirs, names in os.walk(skill):
            dirs[:] = [x for x in dirs if not (d == skill and x == "tests")]
            files += [os.path.join(d, n) for n in names if not (d == skill and n == "resources.go")]
        return files

    def test_no_person_host_or_email_is_published(self):
        email = re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9][A-Za-z0-9-]*\.[A-Za-z]{2,}\b")
        # The maintainers' own names and hosts stay in a file that is itself
        # never published; without it only generic local paths are refused.
        words = ["/Users/", "/home/"]
        listed = os.path.join(HERE, "..", "private-words.txt")
        if os.path.exists(listed):
            with open(listed) as f:
                words += [re.escape(w) for w in f.read().split()]
        private = re.compile("|".join(words), re.I)
        files = self.published()
        self.assertGreater(len(files), 15)
        for path in files:
            with open(path, errors="replace") as f:
                text = f.read()
            self.assertIsNone(email.search(text), path)
            self.assertIsNone(private.search(text), path)

    def test_formula_downloads_only_from_the_tap_release(self):
        with open(os.path.join(HERE, "number-five.rb.in")) as f:
            urls = re.findall(r'^\s*url "([^"]+)"', f.read(), re.M)
        self.assertEqual(len(urls), 4)
        for url in urls:
            self.assertTrue(url.startswith("@RELEASE@/number-five-@VERSION@-"), url)
        with open(os.path.join(HERE, "build.sh")) as f:
            self.assertIn("@RELEASE@/https://github.com/alpenlogic/homebrew-number-five/releases/download/v$version}", f.read())



class Doctor(unittest.TestCase):
    """5xb-doctor's report is meant to be emailed: it must name the
    problem without carrying credentials, account details or note text."""

    def test_report_finds_an_unassigned_number_and_leaks_no_secret(self):
        with tempfile.TemporaryDirectory() as home:
            root = os.path.join(home, ".5xb")
            for name, vn, secret in (("dev", "sw1:aaaa-1", "devsecret0123456789abcdef"), ("reviewer", "sw1:bbbb-2", "revsecret0123456789abcdef")):
                d = os.path.join(root, name)
                os.makedirs(d)
                with open(os.path.join(d, "identity.json"), "w") as f:
                    json.dump({"vn": vn, "credential": secret, "name": name}, f)
                with open(os.path.join(d, "curl.conf"), "w") as f:
                    f.write('header = "Authorization: Bearer %s"\n' % secret)
            os.makedirs(os.path.join(root, "account"))
            with open(os.path.join(root, "account", "account.json"), "w") as f:
                json.dump({"email": "someone@example.org", "credential": "acctsecret0123456789"}, f)
            env = {"HOME": home, "PATH": "/usr/bin:/bin", "NUMBER_FIVE_ROOT": root}
            report = subprocess.run([sys.executable, "-I", os.path.join(TOOLS, "5xb-doctor")], env=env, capture_output=True, text=True, timeout=60).stdout
        for secret in ("devsecret", "revsecret", "acctsecret", "someone@example.org", home):
            self.assertNotIn(secret, report)
        self.assertIn("dev (sw1:aaaa-1) is not assigned to any project", report)


class DoctorDamagedAndHostile(unittest.TestCase):
    """Review regressions (Codex, PR #113): late-found credentials and
    -session= tokens never reach the report, a credential is never sent over
    remote plain HTTP, a quoted hook path is found, and a damaged file is a
    finding rather than a crash. Synthetic homes; helpers and HTTP mocked."""

    SECRET = "synthetic-review-secret-113"

    def report(self, process_text="", service="http://127.0.0.1:8087", hook=False, identity=None, settings=None, log=None, trust=None, items=None):
        import contextlib, io, runpy
        from pathlib import Path
        from unittest.mock import MagicMock, patch
        with tempfile.TemporaryDirectory(prefix="doctor-review-") as tmp:
            home = Path(tmp)
            number = home / ".5xb" / "review"
            number.mkdir(parents=True)
            (number / "identity.json").write_text(json.dumps(identity if identity is not None else {"vn": "sw:review", "credential": self.SECRET}))
            (number / "curl.conf").write_text('header = "Authorization: Bearer ' + self.SECRET + '"\n')
            (number / "service.json").write_text(json.dumps({"serviceURL": service}))
            (home / "brew").mkdir()
            if log is not None:
                (home / "brew" / "var" / "log").mkdir(parents=True)
                (home / "brew" / "var" / "log" / "5xb.log").write_text(log)
            if trust is not None:
                (home / ".5xb" / "trust.json").write_text(json.dumps(trust))
            if settings is not None:
                (home / ".claude").mkdir()
                (home / ".claude" / "settings.json").write_text(json.dumps(settings))
            items = items or []
            if hook:
                project = home / "project with space"
                (project / ".claude").mkdir(parents=True)
                exe = home / "tools with space" / "5xb-vn-hook"
                exe.parent.mkdir()
                exe.write_text("#!/bin/sh\nexit 0\n")
                exe.chmod(0o700)
                command = "'" + str(exe) + "' claude start"
                (project / ".claude" / "settings.local.json").write_text(json.dumps({"hooks": {ev: [{"hooks": [{"command": command}]}] for ev in ("SessionStart", "SessionEnd")}}))
                items = [{"id": "review", "generation": 1, "vn": "sw:review", "label": "Reviewer", "app": "claude", "state": "active", "project": str(project), "fragments": [{"key": "5xb"}]}]

            def helper(cmd, **kwargs):
                value = {"brew": str(home / "brew"), "ps": process_text, "5xb-vn-list": json.dumps(items)}.get(os.path.basename(cmd[0]), "")
                return subprocess.CompletedProcess(cmd, 0, value, "")

            requests = []

            def http(req, **kwargs):
                requests.append(req)
                response = MagicMock()
                response.__enter__.return_value = response
                response.status = 200
                response.read.return_value = json.dumps({"messages": []} if "/inbox" in req.full_url else {"switchId": "review"}).encode()
                return response

            real_open = open

            def private_open(path, *args, **kwargs):
                if not str(path).startswith(tmp + os.sep):
                    raise FileNotFoundError("outside synthetic home")
                return real_open(path, *args, **kwargs)

            output = io.StringIO()
            with patch.dict(os.environ, {"HOME": tmp, "NUMBER_FIVE_ROOT": str(home / ".5xb")}), \
                    patch("platform.mac_ver", return_value=("test", (), "test")), \
                    patch("subprocess.run", side_effect=helper), \
                    patch("shutil.which", side_effect=lambda tool: "/synthetic/bin/" + tool), \
                    patch("urllib.request.OpenerDirector.open", side_effect=http), \
                    patch("builtins.open", side_effect=private_open), \
                    contextlib.redirect_stdout(output):
                runpy.run_path(os.path.join(TOOLS, "5xb-doctor"), run_name="__main__")
            return output.getvalue(), requests

    def test_credential_in_early_process_output_is_redacted(self):
        report, _ = self.report(process_text="1 0 00:01 5xb-mcp -state-dir /x -credential " + self.SECRET)
        self.assertNotIn(self.SECRET, report)

    def test_equals_session_token_is_redacted(self):
        report, _ = self.report(process_text="1 0 00:01 5xb-wait -session=synthetic-session-token")
        self.assertNotIn("synthetic-session-token", report)

    def test_credential_not_sent_to_remote_plain_http(self):
        report, requests = self.report(service="http://203.0.113.113:8087")
        self.assertFalse([r for r in requests if r.get_header("Authorization")])
        self.assertIn("only sent over HTTPS or to this computer", report)

    def test_quoted_existing_hook_is_found(self):
        report, _ = self.report(hook=True)
        self.assertNotIn("which doesn't exist", report)

    def test_damaged_identity_is_a_finding(self):
        report, _ = self.report(identity=["malformed"])
        self.assertIn("is damaged", report)

    def test_log_message_text_is_not_shown(self):
        report, _ = self.report(log="5XB listening on 127.0.0.1:8087\n19:00:00.000Z call c1 #3 MESSAGE sw:a -> sw:b: \"synthetic private words\"\n")
        self.assertNotIn("synthetic private words", report)
        self.assertIn("5XB listening on 127.0.0.1:8087", report)

    def test_explicit_distrust_beats_own_numbers(self):
        both = [{"id": n, "generation": 1, "vn": "sw:" + n, "label": n, "app": "claude", "state": "active", "project": "/nonexistent/" + n} for n in ("one", "two")]
        report, _ = self.report(items=both, trust={"version": 1, "ownNumbers": True, "assignments": {"one": {"distrusted": ["sw:two"]}}})
        self.assertIn("one does not trust two (it was removed", report)

    def test_wrong_typed_assignment_is_a_finding(self):
        report, _ = self.report(items=[{"id": "x", "vn": [], "label": "x", "project": "/p", "state": "active"}])
        self.assertIn("An assignment record is damaged", report)

    def test_bedrock_in_settings_is_found(self):
        report, _ = self.report(settings={"env": {"CLAUDE_CODE_USE_BEDROCK": "1"}})
        self.assertIn("Claude Code uses CLAUDE_CODE_USE_BEDROCK", report)


if __name__ == "__main__":
    unittest.main()
