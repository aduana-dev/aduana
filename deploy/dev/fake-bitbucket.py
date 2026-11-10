#!/usr/bin/env python3
"""A development stand-in for Bitbucket Data Center: the REST calls aduana makes, and real
Git over HTTP through git http-backend. Not a test of real Bitbucket behaviour.

Usage: fake-bitbucket.py <directory> [port]. Serves project DEMO, repo app, branch main,
from <directory>/demo/app.git. The token is dev-token.
"""
import base64, json, os, subprocess, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = sys.argv[1]
PORT = int(sys.argv[2]) if len(sys.argv) > 2 else 7990
TOKEN = "dev-token"
BARE = os.path.join(ROOT, "demo", "app.git")


def git(*args):
    return subprocess.run(["git", "-C", BARE, *args], capture_output=True, text=True)


class Handler(BaseHTTPRequestHandler):
    def authorized(self):
        header = self.headers.get("Authorization", "")
        if header == "Bearer " + TOKEN:
            return True
        if header.startswith("Basic "):
            return base64.b64decode(header[6:]).decode().endswith(":" + TOKEN)
        return False

    def reply(self, status, body=b"", headers=()):
        self.send_response(status)
        for k, v in headers:
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def handle_any(self):
        if not self.authorized():
            body = json.dumps({"errors": [{"message": "Authentication failed. Please check your credentials and try again."}]}).encode()
            return self.reply(401, body, headers=[("WWW-Authenticate", 'Basic realm="git"')])
        path, _, query = self.path.partition("?")
        if path.startswith("/scm/"):
            return self.git_http(path[4:], query)
        # Project keys are case-insensitive, as in Bitbucket.
        if path.lower().startswith("/rest/api/latest/projects/demo/"):
            path = "/rest/api/latest/projects/DEMO/" + path[len("/rest/api/latest/projects/demo/"):]
        api, repo = "/rest/api/latest", "/rest/api/latest/projects/DEMO/repos/app"
        if path == api + "/application-properties":
            return self.reply(200, json.dumps({"displayName": "Bitbucket (stand-in)", "version": "9.4.0"}).encode())
        if path == api + "/projects":
            return self.reply(200, json.dumps({"values": [{"key": "DEMO"}], "isLastPage": True}).encode())
        if path == repo:
            host = self.headers.get("Host", f"localhost:{PORT}")
            return self.reply(200, json.dumps({"slug": "app", "links": {"clone": [{"name": "http", "href": f"http://{host}/scm/demo/app.git"}]}}).encode())
        if path == repo + "/default-branch":
            return self.reply(200, json.dumps({"id": "refs/heads/main", "displayId": "main", "type": "BRANCH"}).encode())
        if path == repo + "/commits":
            sha = git("rev-parse", "refs/heads/main").stdout.strip()
            return self.reply(200, json.dumps({"values": [{"id": sha}]}).encode())
        if path.startswith(repo + "/browse/"):
            name = path.rsplit("/browse/", 1)[1]
            found = git("cat-file", "-e", "refs/heads/main:" + name).returncode == 0
            body = {"type": "FILE"} if found else {"errors": [{"message": "The path does not exist"}]}
            return self.reply(200 if found else 404, json.dumps(body).encode())
        self.reply(404)

    def git_http(self, path, query):
        length = int(self.headers.get("Content-Length") or 0)
        env = dict(os.environ, GIT_PROJECT_ROOT=ROOT, GIT_HTTP_EXPORT_ALL="1", PATH_INFO=path, QUERY_STRING=query,
                   REQUEST_METHOD=self.command, CONTENT_TYPE=self.headers.get("Content-Type", ""), REMOTE_USER="dev")
        out = subprocess.run(["git", "http-backend"], input=self.rfile.read(length), env=env, capture_output=True).stdout
        head, _, body = out.partition(b"\r\n\r\n")
        status, headers = 200, []
        for line in head.decode().split("\r\n"):
            k, _, v = line.partition(": ")
            if k == "Status":
                status = int(v.split()[0])
            elif k:
                headers.append((k, v))
        self.reply(status, body, headers)

    do_GET = do_POST = handle_any

    def log_message(self, *args):
        pass


ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
