# dirstral-cli

Terminal orchestrator/client UX for Dirstral MCP servers.

## Scope

`dirstral-cli` is a standalone client/orchestrator. It may:
- start/probe/manage compatible MCP servers
- connect over stdio/HTTP
- provide chat/voice workflows and settings UX

It must not import `dir2mcp` implementation internals.
Composition is over MCP protocol boundaries only.

## Federated search

Use the `federate` command with publishers that implement
[Dirstral search shares v1](https://github.com/dirstral/dirstral-spec/tree/main/spec/shares/v1).
Every publisher receives the terms of a search that includes it. Only select
trusted peers and keep the peer configuration under operator control.
Use the loopback UI on a trusted single-user machine. Local processes can
spend your grants. Do not expose it through a public proxy. The browser API
requires an explicit, nonempty list of peer IDs in `across`.

### Try three archives

With this checkout and a sibling dir2mcp checkout supporting search shares v1,
Go 1.26.12+ and Python 3.8+, run from this directory:

```sh
mkdir -p ../bin
(cd ../dir2mcp && go build -o ../bin/dir2mcp ./cmd/dir2mcp)
go build -o ../bin/dirstral ./cmd/dirstral
export PATH="$PWD/../bin:$PATH"
python3 examples/federation/run.py --check
python3 examples/federation/run.py
```

The `--check` run exits with a nonzero status on failure or interruption.
Run without `--check` to leave the demo running for interactive use.

Open [the local coordinator](http://127.0.0.1:8090). Search for **North Sea
offshore wind**. Expand **Winter construction pause** to compare the same
bulletin from two publishers. Deselect a publisher and repeat. A selected
peer that cannot respond produces an explicit partial result.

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
dirstral federate --peers peers.json --json 'port expansion hearing'
dirstral federate --peers peers.json --across wire,port --k 5 'winter construction pause'
dirstral federate --peers peers.json --listen 127.0.0.1:8090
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
