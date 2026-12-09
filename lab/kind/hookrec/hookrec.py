"""Lab-only Flagger webhook recorder: logs every call as one JSON line.

The answer for each path is read from /tmp/codes/<path> so experiments can flip
a gate with `kubectl exec`. `rollback` defaults to 403 because a 2xx there makes
Flagger roll back.
"""
import json
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DEFAULTS = {"rollback": 403}


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        name = self.path.strip("/")
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        try:
            with open(f"/tmp/codes/{name}") as f:
                code = int(f.read().strip())
        except (OSError, ValueError):
            code = DEFAULTS.get(name, 200)
        try:
            payload = json.loads(body)
        except ValueError:
            payload = body.decode(errors="replace")
        print(json.dumps({"ts": time.time(), "hook": name, "code": code, "body": payload}), flush=True)
        self.send_response(code)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *args):
        pass


ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
