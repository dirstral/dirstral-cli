#!/usr/bin/env python3
"""Run three independent dir2mcp servers and an Elsefind search UI on loopback.

Use --check for an end-to-end acceptance run. To host one publisher separately,
set its WIRE_TOKEN, PORT_TOKEN or MARINE_TOKEN and pass --node, --tls-cert and
--tls-key. These fixtures are synthetic. State is temporary and deleted on exit.
"""
import argparse
import contextlib
import hashlib
import http.server
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

if sys.version_info < (3, 8):
    raise SystemExit("Install Python 3.8 or newer to run the Elsefind demo.")

ARCHIVES = json.loads(Path(__file__).with_name("archives.json").read_text(encoding="utf-8"))
CANARY = "zirconmarigold"
HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def token_env(node_id):
    return node_id.upper() + "_TOKEN"


def policy(parent, node_id, mode="online"):
    archive = ARCHIVES[node_id]
    assets = {
        f"shared/{key}.txt": dict(id=key, title=asset["title"], owner=archive["name"],
                                 license=archive["license"])
        for key, asset in archive["assets"].items()
    }
    grant = dict(id="demo", token_env=token_env(node_id), scopes=["search"],
                 expires_at="2035-01-01T00:00:00Z", per_minute=250,
                 monthly=1 if mode == "limited" else 10000, monthly_chars=5000000)
    share = dict(id="public", revision="v1", path_prefix="shared/", assets=assets,
                 consumers=[] if mode == "revoked" else [grant])
    tmp = parent / "shares.tmp"
    tmp.write_text(json.dumps(dict(publisher=node_id, shares=[share])), encoding="utf-8")
    tmp.chmod(0o600)
    tmp.replace(parent / "shares.json")


def write_fixture(parent, node_id):
    parent = Path(parent)
    shared = parent / "corpus" / "shared"
    shared.mkdir(parents=True, exist_ok=True)
    for key, asset in ARCHIVES[node_id]["assets"].items():
        (shared / (key + ".txt")).write_text(asset["text"] + "\n", encoding="utf-8")
    # Index this file under the same prefix but never include it in the share.
    (shared / "private.txt").write_text(f"Internal staff draft {CANARY}.\n", encoding="utf-8")
    policy(parent, node_id)


def embed(text):
    """Deterministic lexical vectors for this demo only. No external model."""
    vector = [0] * 2048
    for word in re.findall(r"\w+", text.casefold()) or [""]:
        slot = int.from_bytes(hashlib.blake2s(word.encode(), digest_size=4).digest(), "big")
        vector[slot % len(vector)] += 1
    return vector


class Embedder(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        if self.path != "/v1/embeddings":
            return self.send_error(404)
        length = int(self.headers.get("Content-Length", 0))
        if not 0 < length <= 1024 * 1024:
            return self.send_error(413)
        try:
            texts = json.loads(self.rfile.read(length))["input"]
            if isinstance(texts, str):
                texts = [texts]
            if not isinstance(texts, list) or len(texts) > 256 or not all(isinstance(t, str) for t in texts):
                raise ValueError()
        except (ValueError, KeyError, TypeError):
            return self.send_error(400)
        data = [dict(index=i, embedding=embed(text)) for i, text in enumerate(texts)]
        body = json.dumps(dict(data=data)).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def clean_env(home):
    return dict(PATH=os.environ["PATH"], HOME=str(home), TERM="dumb")


def stop(proc):
    if proc is not None and proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def local_addr(index):
    with socket.socket() as sock:
        try:
            sock.bind((f"127.0.0.{index + 2}", 0))
        except OSError:  # macOS generally has only one loopback address configured.
            sock.bind(("127.0.0.1", 0))
        return "%s:%d" % sock.getsockname()


class Publisher:
    def __init__(self, base, node_id, args, index):
        self.id = node_id
        self.root = base / node_id
        self.proc = None
        self.addr = local_addr(index)
        tls = []
        if args.node:
            self.addr = f"127.0.0.1:{args.port}"
            if args.tls_cert:
                self.addr = f"0.0.0.0:{args.port}"
                tls = ["--public", "--tls-cert", str(args.tls_cert.resolve()),
                       "--tls-key", str(args.tls_key.resolve())]
        write_fixture(self.root, self.id)
        self.token = os.environ[token_env(node_id)] if args.node else secrets.token_urlsafe(32)
        self.env = clean_env(self.root)
        self.env.update({token_env(node_id): self.token,
                         "DIR2MCP_SHARES_FILE": str(self.root / "shares.json"),
                         "DIR2MCP_AUTH_TOKEN": secrets.token_urlsafe(32)})
        self.embedder = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Embedder)
        threading.Thread(target=self.embedder.serve_forever, daemon=True).start()
        config = self.root / "demo.yaml"
        config.write_text(f"""providers:
  local:
    kind: openai
    base_url: http://127.0.0.1:{self.embedder.server_port}/v1
    embed_text_model: demo-word-hash
    embed_code_model: demo-word-hash
model:
  embed: {{provider: local}}
""", encoding="utf-8")
        self.cli = [args.dir2mcp, "--dir", str(self.root / "corpus"),
                    "--config", str(config), "--state-dir", str(self.root / "state"),
                    "--non-interactive", "--json"]
        self.command = self.cli + ["up", "--foreground", "--listen", self.addr] + tls
        # The local demo already reports readiness and errors for each publisher.
        # Keep low-level indexing logs available to standalone node operators.
        self.stderr = None if args.node else subprocess.DEVNULL

    def close(self):
        stop(self.proc)
        self.embedder.shutdown()
        self.embedder.server_close()

    def start(self):
        # A previous process may have left a fully indexed status snapshot.
        # Wait for the new process to publish its own state before serving.
        status = self.root / "state" / "corpus.json"
        self.last_snapshot = status.stat().st_mtime_ns if status.exists() else None
        self.proc = subprocess.Popen(self.command, cwd=self.root, env=self.env,
                                     stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=self.stderr)

    def wait_ready(self):
        end = time.monotonic() + 60
        while time.monotonic() < end:
            if self.proc.poll() is not None:
                raise RuntimeError(f"{self.id} publisher exited ({self.proc.returncode}). Check that dir2mcp supports search shares.")
            snapshot = self.root / "state" / "corpus.json"
            if not snapshot.exists() or snapshot.stat().st_mtime_ns == self.last_snapshot:
                time.sleep(.2)
                continue
            result = subprocess.run(self.cli + ["status"], cwd=self.root, env=self.env,
                                    capture_output=True, timeout=10)
            if result.returncode == 0:
                state = (json.loads(result.stdout).get("snapshot") or {}).get("indexing") or {}
                n = state.get("chunks_total", 0)
                if (state.get("running") is False and state.get("errors") == 0
                        and n >= len(ARCHIVES[self.id]["assets"]) + 1 and state.get("embedded_ok") == n):
                    print(f"{self.id} ready at {self.addr} (pid {self.proc.pid}, {n} indexed chunks)", flush=True)
                    return
            time.sleep(.2)
        raise TimeoutError(f"{self.id} did not finish indexing")

    def change(self, mode):
        if mode == "offline":
            stop(self.proc)
        else:
            policy(self.root, self.id, mode)
            if self.proc.poll() is not None:
                self.start()
                self.wait_ready()
        print(self.id, mode, flush=True)


def launch_coordinator(args, root, nodes, cleanup):
    env = clean_env(root)
    peers = []
    for node in nodes.values():
        key = token_env(node.id)
        env[key] = node.token
        peers.append(dict(id=node.id, publisher=node.id, share="public", token_env=key,
                          name=ARCHIVES[node.id]["name"], endpoint=f"http://{node.addr}/shares/public/mcp"))
    config = root / "peers.json"
    config.write_text(json.dumps(dict(peers=peers)), encoding="utf-8")
    addr = f"127.0.0.1:{args.port}"
    url = f"http://{addr}"
    proc = subprocess.Popen([args.elsefind, "federate", "--peers", str(config), "--listen", addr],
                            env=env, cwd=root, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL)
    cleanup.callback(stop, proc)
    end = time.monotonic() + 15
    while time.monotonic() < end:
        if proc.poll() is not None:
            raise RuntimeError("coordinator exited during startup")
        try:
            with HTTP.open(url + "/api/peers", timeout=1) as resp:
                if {p["id"] for p in json.load(resp)["peers"]} == set(nodes):
                    print("Search at", url, flush=True)
                    return proc, url
        except OSError:
            pass
        time.sleep(.1)
    raise TimeoutError("coordinator did not become ready")


def check(url, nodes):
    def search(query, expected=None, across=None):
        selected = across or list(nodes)
        data = json.dumps(dict(query=query, k=20, across=selected)).encode()
        req = urllib.request.Request(url + "/api/search", data, {"Content-Type": "application/json"})
        with HTTP.open(req, timeout=15) as resp:
            body = json.load(resp)
        actual = {peer["id"]: peer["status"] for peer in body["peers"]}
        wanted = {key: (expected or {}).get(key, "ok") for key in selected}
        if actual != wanted or body["partial"] != bool(expected):
            raise RuntimeError(f"expected {wanted}, received {actual}, partial={body['partial']}")
        if CANARY in json.dumps(body) or "private.txt" in json.dumps(body):
            raise RuntimeError("unshared content returned")
        sources = [s for hit in body["hits"] for s in hit["sources"]]
        for s in sources:
            archive = ARCHIVES[s["peer"]]
            if (s["publisher"] != s["peer"] or s["asset_id"] not in archive["assets"]
                    or s["title"] != archive["assets"][s["asset_id"]]["title"]
                    or s["license"] != archive["license"] or s["owner"] != archive["name"]
                    or s["revision"] != "v1" or s["share"] != "public"):
                raise RuntimeError("incorrect provenance")
        if query != CANARY and {s["peer"] for s in sources} != set(selected) - set(expected or {}):
            raise RuntimeError("missing sources or evidence from an unavailable publisher")
        print("PASS", query, actual, flush=True)
        return body["hits"]

    wind = "North Sea offshore wind"
    search(wind)
    hits = search("porpoise monitoring", across=["marine"])
    if not hits or hits[0]["sources"][0]["asset_id"] != "monitoring":
        raise RuntimeError("unexpected top hit for the porpoise query")
    search(CANARY)
    hits = search("winter construction pause")
    if not any({s["peer"] for s in h["sources"] if s["asset_id"] == "bulletin"} == {"port", "wire"}
               for h in hits):
        raise RuntimeError("duplicate bulletin should carry both citations")
    for key, mode in [("wire", "revoked"), ("marine", "limited"), ("port", "offline")]:
        nodes[key].change(mode)
        search(wind, {key: mode})
        if mode == "limited":
            nodes[key].change("offline")
            nodes[key].change("limited")
            search(wind, {key: mode})  # Debits survive a publisher restart.
        nodes[key].change("online")
        search(wind)
    print("PASS provenance, scope, deduplication, revocation, quotas, outage and recovery")


def run(args, root, cleanup):
    nodes = {}
    for i, key in enumerate([args.node] if args.node else ARCHIVES):
        node = Publisher(root, key, args, i)
        nodes[key] = node
        cleanup.callback(node.close)
        node.start()
    for node in nodes.values():
        node.wait_ready()
    if args.node:
        if node.proc.wait() != 0:
            raise RuntimeError(f"{node.id} exited unexpectedly")
        return
    proc, url = launch_coordinator(args, root, nodes, cleanup)
    if args.check:
        return check(url, nodes)
    print('Try searching for "North Sea offshore wind" and open "Winter construction pause" to compare sources.', flush=True)
    control = args.control or root / "control"
    control.touch(mode=0o600, exist_ok=False)
    print(f"Write 'wire revoked', 'port offline', 'marine limited' or 'reset' to {control}", flush=True)
    print("Search a node once before lowering its monthly quota to one. Ctrl-C stops the demo.", flush=True)
    last = ""
    while proc.poll() is None:
        cmd = control.read_text(encoding="utf-8").strip()
        if cmd and cmd != last:
            if cmd == "reset":
                for node in nodes.values():
                    node.change("online")
            else:
                key, _, mode = cmd.partition(" ")
                if key in nodes and mode in {"online", "revoked", "limited", "offline"}:
                    nodes[key].change(mode)
                else:
                    print("Unknown control command", flush=True)
            last = cmd
        time.sleep(.2)
    raise RuntimeError("coordinator exited unexpectedly")


def interrupt_demo(*_):
    # A terminal interrupt may reach both this process and its CLI wrapper.
    # A second signal during cleanup must not strand any publisher.
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="run acceptance checks and stop")
    parser.add_argument("--control", type=Path, help="path for new local control file")
    parser.add_argument("--dir2mcp", default="dir2mcp")
    parser.add_argument("--elsefind", "--dirstral", metavar="PATH",
                        help="coordinator binary (default: elsefind, then dirstral)")
    parser.add_argument("--node", choices=ARCHIVES, help="host a single archive using its *_TOKEN")
    parser.add_argument("--port", type=int, default=8090)
    parser.add_argument("--tls-cert", type=Path)
    parser.add_argument("--tls-key", type=Path)
    args = parser.parse_args()
    if args.node and (args.check or args.control or not os.getenv(token_env(args.node))):
        parser.error(f"--node requires {token_env(args.node)} and is incompatible with --check and --control")
    if args.node and not re.fullmatch(r"[!-~]{16,}", os.environ[token_env(args.node)]):
        parser.error("the publisher token requires at least 16 printable non-space ASCII characters")
    if bool(args.tls_cert) != bool(args.tls_key) or (args.tls_cert and not args.node):
        parser.error("use --tls-cert and --tls-key together, only with --node")
    if not 1 <= args.port <= 65535:
        parser.error("port must be 1..65535")
    if not args.node and args.elsefind is None:
        args.elsefind = shutil.which("elsefind") or "dirstral"
    for name in (["dir2mcp"] if args.node else ["dir2mcp", "elsefind"]):
        binary = shutil.which(getattr(args, name))
        if not binary:
            parser.error(f"provide a {name} build with federation support using --{name}")
        setattr(args, name, str(Path(binary).resolve()))
    if not args.node:
        try:
            socket.create_server(("127.0.0.1", args.port)).close()
        except OSError:
            parser.error(f"Cannot bind 127.0.0.1:{args.port}. Choose another port with --port.")
        print("Starting three synthetic archives on this computer...", flush=True)
    signal.signal(signal.SIGINT, interrupt_demo)
    signal.signal(signal.SIGTERM, interrupt_demo)
    try:
        with tempfile.TemporaryDirectory(prefix="elsefind-") as work, contextlib.ExitStack() as cleanup:
            run(args, Path(work).resolve(), cleanup)
    except KeyboardInterrupt:
        if args.check:
            raise SystemExit(130) from None
    except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
        raise SystemExit(f"Could not run the demo: {exc}") from None


if __name__ == "__main__":
    main()
