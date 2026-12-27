"""Exercise a packaged verge-tapd against a loopback-only origin."""

from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler
import json
from pathlib import Path
from socketserver import TCPServer
import subprocess
import tempfile
import threading
import time


class Origin(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(b"tap-smoke")


def request(address, path, token=None, expected=200, method="GET", payload=None):
    conn = HTTPConnection(address, timeout=5)
    try:
        headers = {"X-Tap-Token": token} if token else {}
        if payload is not None:
            headers["Content-Type"] = "application/json"
        conn.request(method, path, body=payload, headers=headers)
        response = conn.getresponse()
        if response.status != expected:
            raise RuntimeError(f"{method} {path}: expected {expected}, got {response.status}")
        return response.read()
    finally:
        conn.close()


def capture(ready, temporary):
    proxy, api, token = ready["proxy_addr"], ready["api_addr"], ready["ui_token"]
    request(api, "/api/status", expected=401)
    status = json.loads(request(api, "/api/status", token))
    if temporary:
        if not ready.get("temporary_capture") or not status.get("temporary_capture"):
            raise RuntimeError("daemon did not enter temporary capture mode")
        if ready.get("mcp_token") or status["capture_count"] != 0:
            raise RuntimeError("temporary session exposed MCP credentials or existing flows")
        request(api, "/mcp", token, expected=401, method="POST",
                payload=b'{"jsonrpc":"2.0","id":1,"method":"ping"}')
    else:
        init = request(api, "/mcp", ready["mcp_token"], method="POST",
                       payload=b'{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}')
        if json.loads(init)["result"]["serverInfo"]["version"] != ready["version"]:
            raise RuntimeError("MCP and Sidecar versions differ")
    if request(proxy, "http://tap.local/ca.pem") != Path(ready["ca_cert_path"]).read_bytes():
        raise RuntimeError("CA download mismatch")
    # HTTPServer reverse-resolves the bind address, which can outlast the smoke timeout.
    with TCPServer(("127.0.0.1", 0), Origin) as server:
        thread = threading.Thread(target=server.serve_forever, args=(0.05,))
        thread.start()
        try:
            body = request(proxy, f"http://127.0.0.1:{server.server_address[1]}/smoke")
            if body != b"tap-smoke":
                raise RuntimeError("unexpected proxy response")
        finally:
            server.shutdown()
            thread.join()
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        flows = json.loads(request(api, "/api/flows", token))["flows"]
        if flows:
            break
        time.sleep(0.05)
    else:
        raise RuntimeError("captured flow never appeared")
    flow = flows[0]
    detail = request(api, f"/api/flows/{flow['id']}/body?side=response", token)
    if flow["path"] != "/smoke" or json.loads(detail)["data"] != "tap-smoke":
        raise RuntimeError("captured response mismatch")
    if flow.get("timing", {}).get("first_body_byte_ms") is None:
        raise RuntimeError("missing first body byte observation")
    selection = {"id": flow["id"], "include_response_body": True}
    response = json.loads(request(api, "/api/inspect", token, method="POST",
                                  payload=json.dumps(selection).encode()))
    if response["response_body"]["text"] != "tap-smoke" or "path" in response:
        raise RuntimeError("unexpected inspection selection")
    if temporary:
        # Leave the captured body on disk so shutdown must clean up a nonempty session.
        return
    call = {"jsonrpc": "2.0", "id": 2, "method": "tools/call",
            "params": {"name": "tap_inspect_flow", "arguments": selection}}
    denied = json.loads(request(api, "/mcp", ready["mcp_token"], method="POST",
                                payload=json.dumps(call).encode()))
    if denied.get("error", {}).get("code") != -32003:
        raise RuntimeError("metadata token permitted content inspection")
    call["params"] = {"name": "tap_wait_events", "arguments": {
        "flow_id": flow["id"], "until": "completed", "timeout_ms": 500}}
    waited = json.loads(request(api, "/mcp", ready["mcp_token"], method="POST",
                                payload=json.dumps(call).encode()))
    snapshot = waited["result"]["structuredContent"]["flow_snapshot"]
    if snapshot["capture_active"] or "path" in snapshot or snapshot["id"] != flow["id"]:
        raise RuntimeError("unexpected wait snapshot")
    request(api, "/api/flows/clear", token, 204, "POST")
    if json.loads(request(api, "/api/flows", token))["flows"]:
        raise RuntimeError("flow was not cleared")


def smoke(exe, version):
    if subprocess.check_output([exe, "--version"], timeout=10).strip() != f"verge-tapd {version}".encode():
        raise RuntimeError("version mismatch")
    smoke_session(exe, version, temporary=False)
    smoke_session(exe, version, temporary=True)


def smoke_session(exe, version, temporary):
    with tempfile.TemporaryDirectory() as tmp:
        args = [exe, "--data-dir", tmp, "--proxy-port", "0", "--api-port", "0",
                "--upstream", "direct", "--ready-json", "--exit-on-stdin-eof"]
        if temporary:
            args.extend(["--temporary-capture", "--no-runtime-file"])
        with subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as proc:
            timer = threading.Timer(30, proc.kill)  # Also bound the initial pipe read on Windows.
            timer.start()
            try:
                line = proc.stdout.readline()
                if not line:
                    raise RuntimeError("daemon exited or timed out before ready")
                ready = json.loads(line)
                if (ready["type"], ready["version"], ready["pid"]) != ("ready", version, proc.pid):
                    raise RuntimeError("invalid ready handshake")
                capture(ready, temporary)
                proc.stdin.close()
                if proc.wait(timeout=10) != 0:
                    raise RuntimeError("unclean exit after stdin EOF")
            finally:
                timer.cancel()
                if proc.poll() is None:
                    proc.kill()
        if any((Path(tmp) / name).exists() for name in ("runtime.json", "tokens.json")):
            raise RuntimeError("session files leaked after exit")
        if temporary and any(Path(tmp).glob(".temporary-capture-*")):
            raise RuntimeError("temporary capture data leaked after exit")
