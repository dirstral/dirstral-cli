# Elsefind CLI

Search independently hosted archives from one terminal. Each publisher runs
`dir2mcp`, controls which files are searchable and sets its own access limits.
Elsefind combines the permitted excerpts and keeps their citations.

The CLI also supports chat, voice, server management and settings. It talks
to servers over MCP using stdio or HTTP. The standalone client must keep
server implementation internals out of its dependencies.

## Try it locally

On macOS or Linux with Homebrew, install the CLI, server and Python together.

```sh
brew install elsefind/tap/elsefind
elsefind demo
```

If Homebrew asks you to trust the tap, review
[the formulas](https://github.com/elsefind/homebrew-tap), run
`brew trust elsefind/tap` and repeat the install command.

Open [127.0.0.1:8090](http://127.0.0.1:8090) and search for **North Sea
offshore wind**. Choose **Winter construction pause** to compare sources.
Press Ctrl-C to stop the three local servers and clear the demo data.
No API keys, model downloads or archive credentials are needed.

For a manual install, extract the [CLI archive](https://github.com/elsefind/elsefind-cli/releases/latest)
for your OS and architecture. Put `elsefind` on your PATH. The archive also
includes the legacy `dirstral` executable. For the demo, install Python 3.8+
as `python3` and put [dir2mcp v0.12.0 or newer](https://github.com/elsefind/dir2mcp/releases/latest)
beside `elsefind` or on your PATH. Check the installed CLI with `elsefind version`.

## Build from source

From this checkout, build both command names with Go 1.24.2 or newer.

```sh
mkdir -p bin
go build -o ./bin/ ./cmd/elsefind ./cmd/dirstral
export PATH="$PWD/bin:$PATH"
elsefind --help
```

Run `elsefind` to open the interactive menu. Existing scripts can keep using
`dirstral`. Both names use the same commands, `DIRSTRAL_*` environment
variables, and `dirstral` directory under the OS user configuration directory
(typically `~/.config/dirstral` on Linux). Leave existing configuration and
credentials in place. The server command remains `dir2mcp`.

## Federated search

Use the `federate` command with publishers that implement
[Elsefind search shares v1](https://github.com/elsefind/elsefind-spec/tree/main/spec/shares/v1).
Every publisher receives the terms of a search that includes it. Only select
trusted peers and keep the peer configuration under operator control.
Use the loopback UI on a trusted single-user machine. Local processes can
spend your grants. Do not expose it through a public proxy. The browser API
requires an explicit, nonempty list of peer IDs in `across`.

### Test the three archives

Run `elsefind demo --check` to test search, citations and access controls.
It exits with a nonzero status on failure or interruption. Use
`--dir2mcp PATH` for a specific server build and `--port 8091` if port
8090 is in use. Run `elsefind demo` without `--check` to explore the UI.
Deselect a publisher and repeat your search. A selected peer that cannot
respond produces an explicit partial result.

Three real servers index separate synthetic collections. They have separate
state, credentials and local test embedding services. The embedding function
uses hashed words, so this demo tests the network, permissions and ranking
pipeline without model downloads. It does not measure semantic model quality.
The demo erases its temporary archives, keys and counters on exit.

The runner prints the path of a control file. In another terminal, write
one command to that file and wait for confirmation before the next change:

```sh
echo 'port revoked' > "$CONTROL"
echo 'marine offline' > "$CONTROL"
echo 'reset' > "$CONTROL"
```

Set `CONTROL` to the printed path first. Try `wire limited` after a successful
search to exercise its one-request monthly limit.

### Host publishers separately

Copy the runner and archives.json to three hosts with the matching dir2mcp
binary and a valid TLS certificate for each host. Generate a distinct random
token for each publisher, provision it to that host and the coordinator via
the corresponding environment variable, and restrict file and network access.
On the first host with WIRE_TOKEN set, run:

```sh
python3 examples/federation/run.py --node wire --port 8443 \
    --tls-cert /path/to/chain.pem --tls-key /path/to/key.pem
```

Use `port` with PORT_TOKEN and `marine` with MARINE_TOKEN on the other two
hosts. The fixture runner is for demonstration. For a permanent archive, run
dir2mcp directly with a persistent state directory and a share policy.
Expose only the share endpoint to partners. Never distribute the admin token.

Copy [peers.example.json](examples/federation/peers.example.json) to
`peers.json` on the consumer. Set each HTTPS origin and port to match the
publisher's certificate and listener. Provide the three secrets through the
environment. The coordinator accepts up to 32 publishers.

```sh
elsefind federate --peers peers.json --json 'port expansion hearing'
elsefind federate --peers peers.json --across wire,port --k 5 'winter construction pause'
elsefind federate --peers peers.json --listen 127.0.0.1:8090
```

The coordinator requests candidates in parallel with a five-second timeout
per publisher by default (adjust with `--timeout`). It merges identical
excerpts after whitespace normalization while preserving every citation,
then ranks the combined pool with BM25. An optional local Text Embeddings
Inference reranker can be selected with `--tei http://127.0.0.1:8080/rerank`.
This sends the query and approved titles and excerpts to that service. Check
`ranking` in JSON for the actual method, including BM25 fallback. Inspect
`partial` and every entry of `peers` before drawing conclusions about missing
material. A citation identifies an asset and a publisher-supplied share
revision. It does not confer any further rights.
