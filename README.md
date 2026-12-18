# Wisp

**Run isolated WASI HTTP servers locally or on Kubernetes.**

![One Wisp session on a laptop or in a Kubernetes Pod](docs/targets.svg)

Each named session runs one WASI module with its own process (locally) or standalone Pod (on Kubernetes), persistent `/workspace`, ephemeral `/tmp`, logs, and named HTTP endpoints. Multiple sessions can run the same Wasm file independently.

## Quick start

Requires Go 1.25+ on macOS or Linux.

```sh
go install github.com/rakyll/wisp

GOOS=wasip1 GOARCH=wasm go build -o examples/echo/echo.wasm ./examples/echo
wisp up alice -F examples/echo/wisp.yaml
wisp up bob -F examples/echo/wisp.yaml
wisp ps
wisp status alice
```

```sh
url=$(wisp ps | awk '$1 == "alice" {print $3}')
curl -d "hello" "$url/"
wisp logs alice
wisp down alice          # stop runner, keep /workspace
wisp destroy bob         # stop runner and delete /workspace
```

## Manifest

Configure a session in `wisp.yaml`:

```yaml
session: echo
module: ./echo.wasm
ports:
  http: 8080
  health: 9090
env:
  GREETING: Received
```

- `session` — tenant name (`a-z`, `0-9`, `-`, 1–36 chars).
- `module` — WASI Preview 1 module path (up to 32 MiB), relative to the manifest.
- `ports` — optional map of named ports (`1024`–`65535`). Omit for one `http` port (auto-assigned locally, `7183` on Kubernetes).
- `env` — optional environment map. Wisp also sets `WISP_SESSION` and `WISP_PORT_<NAME>_FD` for each pre-opened TCP listener descriptor (see [examples/echo/main.go](examples/echo/main.go)).

## Workspace

Each session mounts `/workspace` (persistent in `$WISP_HOME/volumes/<session>/workspace` locally, `1Gi` PVC on Kubernetes) and `/tmp` (ephemeral scratch space).

```sh
wisp cp ./notes.txt alice:/workspace/notes.txt
wisp cp alice:/workspace/notes.txt ./copy.txt
wisp snapshot alice
wisp restore alice.tar bob
```

## Commands

Use `-F path/to/wisp.yaml` to select a manifest.

| Command | Effect |
|---|---|
| `wisp validate [SESSION]` | Validate manifest and compile module offline. |
| `wisp up [SESSION] [--wait]` | Start or update a session. |
| `wisp wait [SESSION]` | Wait for readiness. |
| `wisp ps [-o json]` | List sessions and endpoints. |
| `wisp status [SESSION] [-o json]` | Show state, ports, endpoints, and revision. |
| `wisp logs [SESSION] [-f]` | Print or follow runner logs. |
| `wisp down [SESSION]` | Stop session and keep `/workspace`. |
| `wisp destroy SESSION` | Stop session and delete `/workspace`. |
| `wisp cp SOURCE DEST` | Copy files between host and `SESSION:/workspace`. |
| `wisp snapshot SESSION [FILE]` | Save `/workspace` to a tar archive. |
| `wisp restore FILE SESSION` | Restore a tar archive into an empty `/workspace`. |

## Kubernetes

```sh
export WISP_IMAGE=wisp:dev
docker build -t "$WISP_IMAGE" .
kind load docker-image "$WISP_IMAGE" --name dev

export WISP_TARGET=kube WISP_CONTEXT=kind-dev WISP_NAMESPACE=default
wisp up alice -F examples/echo/wisp.yaml --wait
kubectl --context kind-dev -n default port-forward service/wisp-alice 7183:http
wisp destroy alice
```

Flags `--target`, `--context`, `--namespace`, and `--image` override the corresponding `WISP_*` environment variables.

## Tests

```sh
go test -race ./...
go vet ./...
./test/smoke.sh local
WISP_CONTEXT=kind-dev WISP_IMAGE=wisp:dev ./test/smoke.sh kube
```
