#!/usr/bin/env python3
"""A fake Dokploy API for scripts/import-dokploy-test.sh.

It answers the GET requests the importer makes from dokploy.json, which has the answers of Dokploy
v0.31 for one made-up project; internal/server/dokploy_test.go reads the same file. A request without
the key "fake" gets 401, anything else 404, and GET /_state says what was asked for.

Usage: fake-dokploy.py PORT
"""
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "dokploy.json"), encoding="utf-8") as f:
    ANSWERS = json.load(f)
ASKED = []


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        name = self.path.removeprefix("/api/").rstrip("?")
        if self.path == "/_state":
            code, data = 200, ASKED
        elif self.headers.get("x-api-key") != "fake":
            code, data = 401, {"message": "Unauthorized"}
        elif name in ANSWERS:
            ASKED.append(name)
            code, data = 200, ANSWERS[name]
        else:
            code, data = 404, {"message": "Not found"}
        out = json.dumps(data).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)


HTTPServer(("0.0.0.0", int(sys.argv[1])), Handler).serve_forever()
