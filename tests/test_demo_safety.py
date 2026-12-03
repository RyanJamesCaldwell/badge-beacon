import datetime
import json
from pathlib import Path
import os
import shutil
import sys
import subprocess
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = Path(__file__).resolve().parents[1]
COMMAND = "cd scratch-demo && printf 'badge-demo-ok\\n' > .beacon-demo-result && cat .beacon-demo-result"


class DemoSafetyTests(unittest.TestCase):
    def test_shared_daemon_watcher_never_submits_an_automatic_decision(self):
        observed = threading.Event()
        posts = []
        now = datetime.datetime.now(datetime.timezone.utc).isoformat()

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                state = {"catalog":{"pages":1,"sessions":[{"key":"fixture-key","pending":1,"request_id":"fixture-request"}]}, "agent": "copilot", "session_id": "another-session",
                         "state": "needs-approval", "request_id": "fixture-request",
                         "started_at": now, "summary": COMMAND}
                body = state if self.path.startswith("/state") else {"badge": {
                    "state": "needs-approval", "request_id": "fixture-request"}}
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
                if self.path == "/health":
                    observed.set()

            def do_POST(self):
                posts.append(self.path)
                self.send_response(200)
                self.end_headers()

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            with tempfile.TemporaryDirectory() as directory:
                binding=Path(directory) / "session.json"
                binding.write_text(json.dumps({"agent":"copilot","session_id":"another-session","key":"fixture-key"}))
                process = subprocess.Popen(
                    [str(ROOT / "scripts/demo-approve"), "copilot",
                     "--log", str(Path(directory) / "events.jsonl")],
                    env=dict(os.environ, BEACON_URL=f"http://127.0.0.1:{server.server_port}", BEACON_DEMO_SESSION_FILE=str(binding)),
                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                )
                try:
                    self.assertTrue(observed.wait(5), "watcher did not observe the fixture request")
                    time.sleep(0.3)
                    self.assertEqual(posts, [], "watcher approved a shared-daemon request")
                finally:
                    process.terminate()
                    process.wait(timeout=5)
        finally:
            server.shutdown()
            server.server_close()

    def test_expected_denial_requires_the_exact_verdict_and_no_output(self):
        for verdict, marker, success in (
            ("denied", False, True),
            ("denied", True, False),
            ("approved", False, False),
        ):
            with self.subTest(verdict=verdict, marker=marker):
                with tempfile.TemporaryDirectory() as directory:
                    demo_root = Path(directory)
                    (demo_root / "scripts").mkdir()
                    (demo_root / "scratch-demo").mkdir()
                    observer = demo_root / "scripts/demo-approve"
                    observer.write_bytes((ROOT / "scripts/demo-approve").read_bytes())
                    observer.chmod(0o755)
                    if marker:
                        (demo_root / "scratch-demo/.beacon-demo-result").write_text("badge-demo-ok\n")
                    binding = demo_root / "session.json"
                    binding.write_text(json.dumps({"agent": "copilot", "session_id": "demo-session", "key": "demo-key"}))
                    posts = []

                    class Handler(BaseHTTPRequestHandler):
                        def log_message(self, *args):
                            pass

                        def do_GET(self):
                            if "request_id=" in self.path:
                                body = {"state": verdict, "session_id": "demo-session", "request_id": "demo-request"}
                            elif self.path.startswith("/state"):
                                body = {"catalog": {"pages": 1, "sessions": [
                                    {"key": "demo-key", "pending": 1, "request_id": "demo-request"}]}}
                            else:
                                body = {"badge": {"state": "idle"}}
                            data = json.dumps(body).encode()
                            self.send_response(200)
                            self.send_header("Content-Length", str(len(data)))
                            self.end_headers()
                            self.wfile.write(data)

                        def do_POST(self):
                            posts.append(self.path)
                            self.send_response(405)
                            self.end_headers()

                    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
                    threading.Thread(target=server.serve_forever, daemon=True).start()
                    try:
                        result = subprocess.run(
                            [str(observer), "copilot", "--expect", "deny", "--log", str(demo_root / "events.jsonl")],
                            env=dict(os.environ, BEACON_URL=f"http://127.0.0.1:{server.server_port}",
                                     BEACON_DEMO_SESSION_FILE=str(binding)),
                            capture_output=True, text=True, timeout=5,
                        )
                        self.assertEqual(result.returncode == 0, success, result.stdout + result.stderr)
                        self.assertEqual(posts, [])
                    finally:
                        server.shutdown()
                        server.server_close()

    def test_cli_demos_leave_folder_trust_to_the_user(self):
        with tempfile.TemporaryDirectory() as directory:
            demo_root = Path(directory)
            (demo_root / "scripts").mkdir()
            (demo_root / "scratch-demo").mkdir()
            commands = demo_root / "commands"
            commands.mkdir()
            for name in ("badge-beacon", "demo-codex", "demo-copilot"):
                shutil.copy2(ROOT / "scripts" / name, demo_root / "scripts" / name)
            arguments = demo_root / "arguments.json"
            response = demo_root / "trust-response.txt"
            for cli in ("codex", "copilot"):
                executable = commands / cli
                executable.write_text(
                    "#!" + sys.executable + "\n"
                    "import json, os, pathlib, sys\n"
                    "pathlib.Path(os.environ['TEST_ARGUMENTS']).write_text(json.dumps(sys.argv[1:]))\n"
                    "if pathlib.Path(sys.argv[0]).name == 'codex':\n"
                    "    pathlib.Path(os.environ['TEST_TRUST_RESPONSE']).write_text(sys.stdin.readline())\n"
                )
                executable.chmod(0o755)
                completed = subprocess.run(
                    [str(demo_root / "scripts" / ("demo-" + cli)), "--expect", "deny"],
                    input="reviewed manually\n", text=True, capture_output=True, timeout=5,
                    env=dict(os.environ, PATH=str(commands) + os.pathsep + os.environ.get("PATH", ""),
                             TEST_ARGUMENTS=str(arguments), TEST_TRUST_RESPONSE=str(response)),
                )
                self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
                args = json.loads(arguments.read_text())
                self.assertNotIn("--trust-folder", args)
                self.assertFalse(any("trust_level" in arg for arg in args))
            self.assertEqual(response.read_text(), "reviewed manually\n")
