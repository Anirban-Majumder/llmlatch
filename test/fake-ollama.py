"""A stand-in for Ollama, for machines where the real one is too slow to install."""
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ANSWERS = {
    "/api/version": {"version": "0.0.0"},
    "/api/tags": {"models": [{"name": "smollm2:135m"}]},
    "/v1/models": {"object": "list", "data": [{"id": "smollm2:135m"}]},
    "/api/pull": {"status": "THIS MUST NOT BE REACHABLE"},
}


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        body = json.dumps(ANSWERS.get(self.path, {})).encode()
        self.send_response(200 if self.path in ANSWERS or self.path == "/" else 404)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_POST = do_GET

    def log_message(self, *args):
        pass


ThreadingHTTPServer(("127.0.0.1", 11434), Handler).serve_forever()
