# Wisp

**Run isolated WASI HTTP servers locally or on Kubernetes.**

![One Wisp session on a laptop or in a Kubernetes Pod](docs/targets.svg)

A session is the tenant. Its name selects a private runner, persistent `/workspace`, ephemeral `/tmp`, configuration, logs and HTTP endpoints. Two sessions can run the same Wasm module independently. Reapplying an unchanged session leaves it running; an update stops its runner before starting the replacement.

Wisp runs the same Go binary on both targets. Each local session gets one process. Each Kubernetes session gets one standalone Pod.

## Quick start

Install Wisp with Go 1.25+ on macOS or Linux, build the [echo example](examples/echo/main.go), and start two sessions from it.

```sh
go install github.com/rakyll/wisp
bin=$(go env GOBIN)
export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"

GOOS=wasip1 GOARCH=wasm go build -o examples/echo/echo.wasm ./examples/echo
wisp up alice -F examples/echo/wisp.yaml
wisp up bob -F examples/echo/wisp.yaml
wisp ps
```

Use the loopback URLs in `ps` to send HTTP requests.

```sh
alice=$(wisp ps | awk '$1 == "alice" {print $3}')
bob=$(wisp ps | awk '$1 == "bob" {print $3}')
curl -d "hello" "$alice/inbox"     # [alice] Received POST /inbox\nhello
wisp logs alice
wisp down alice
curl -d "still up" "$bob/inbox"    # [bob] Received POST /inbox\nstill up
wisp destroy bob
```

## Commands

Use `-F path/to/wisp.yaml` to select a manifest. Module paths resolve relative to that file.

| Command | Effect |
|---|---|
| `wisp validate [SESSION]` | Validate the manifest and compile the module offline. |
| `wisp up [SESSION] [--wait]` | Compile the module and start or update the session (`--wait` waits up to 2 minutes for readiness). |
| `wisp wait [SESSION]` | Check the local runner or wait for Pod readiness. |
| `wisp ps` | List sessions on the current target with state, endpoints and revision (`-o json` for JSON). |
| `wisp logs [SESSION] [-f]` | Show or follow output from the session runner. |
| `wisp down [SESSION]` | Stop and remove the session runner. Keep `/workspace`. |
| `wisp destroy SESSION` | Stop the session and permanently delete `/workspace` (local volume or Kubernetes PVC). |
| `wisp cp SOURCE DEST` | Copy files or directories between this machine and `SESSION:/workspace`. |
| `wisp snapshot SESSION [FILE]` | Save `/workspace` to `SESSION.tar` (or `FILE`). |
| `wisp restore FILE SESSION` | Restore a tar snapshot into an empty `/workspace`. |

## Manifest

Each Wisp app runs as a server inside its session, accepting connections on pre-opened TCP sockets and writing output to the session logs.

```yaml
session: echo
module: ./echo.wasm
ports: [8080, 9090]
env:
  GREETING: Received
```

| Setting | Behavior |
|---|---|
| `session` | Default tenant name. Use 1–36 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit. |
| `module` | Path to the compiled WASI Preview 1 module (up to 32 MiB), resolved relative to the manifest. |
| `ports` | Optional list of up to 16 distinct ports (`1024`–`65535`). Omit for one port (auto-assigned locally, `7183` in Kubernetes). |
| `env` | Optional string map. The runner sets `WISP_SESSION` to the session name and `WISP_LISTEN_FDS` to the comma-separated pre-opened TCP listener descriptors in port order. |

## Session filesystems

Every session mounts two WASI directories:

| Guest path | Lifetime |
|---|---|
| `/workspace` | Persistent across updates and `down`. Lives in `$WISP_HOME/volumes/<session>/workspace` locally and a `1Gi` PVC on Kubernetes. Deleted by `wisp destroy`. |
| `/tmp` | Ephemeral scratch space (`64Mi` on Kubernetes). Starts empty with each local runner or Pod. |

The [files example](examples/files/main.go) serves files from `/workspace` (`GET`, `PUT`, `POST`, `DELETE`) and tracks request counts in `/tmp/count`.

```sh
GOOS=wasip1 GOARCH=wasm go build -o examples/files/files.wasm ./examples/files
wisp up -F examples/files/wisp.yaml
url=$(wisp ps | awk '$1 == "files" {print $3}')
curl -X PUT -d "saved" "$url/hello.txt"
curl "$url/hello.txt"                   # saved
wisp cp files:/workspace/hello.txt ./hello.txt
wisp snapshot files
wisp destroy files
wisp up -F examples/files/wisp.yaml
wisp restore files.tar files
curl "$url/hello.txt"                   # saved
wisp destroy files
```

## Kubernetes

Build the shared runner image once per Wisp version for the nodes' architecture. The example below uses a [kind](https://kind.sigs.k8s.io/) cluster named `dev`.

```sh
export WISP_IMAGE=wisp:dev
docker build -t "$WISP_IMAGE" .
kind load docker-image "$WISP_IMAGE" --name dev

export WISP_TARGET=kube WISP_CONTEXT=kind-dev WISP_NAMESPACE=default
wisp up alice -F examples/echo/wisp.yaml --wait
wisp ps
```

Each session gets a ClusterIP Service exposing its configured ports (`http`, `http-1`, …). Forward a port to test locally:

```sh
kubectl --context kind-dev -n default port-forward service/wisp-alice 7183:http
curl -d "hello" http://127.0.0.1:7183/inbox
wisp destroy alice
unset WISP_TARGET WISP_CONTEXT WISP_NAMESPACE WISP_IMAGE
```

Flags `--target`, `--context`, `--namespace` and `--image` override `WISP_TARGET`, `WISP_CONTEXT`, `WISP_NAMESPACE` and `WISP_IMAGE`. The default target is `local`.

## Tests

```sh
go test -race ./...
go vet ./...
./test/smoke.sh local
WISP_CONTEXT=kind-dev WISP_IMAGE=wisp:dev ./test/smoke.sh kube
```
