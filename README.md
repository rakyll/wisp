# Wisp

**One named session runs one WASI workload, locally or on Kubernetes.**

![One Wisp session on a laptop or in a Kubernetes Pod](docs/targets.svg)

A session is the tenant. Its name selects a private runner, module snapshot, configuration, logs and HTTP endpoint. Two sessions can use the same Wasm file and evolve independently. Reapplying an unchanged session leaves it running. An update stops its runner before starting the replacement.

Wisp embeds [wazero](https://github.com/tetratelabs/wazero) in the same Go binary on both targets. Each local session gets one process. Each Kubernetes session gets one standalone Pod.

## First two sessions

Build with Go 1.25+ on macOS or Linux. The [starter module](internal/app/example.wat) comes with the CLI.

```sh
go build -o wisp ./cmd/wisp
./wisp init alice
./wisp check
./wisp up --wait
./wisp up bob --wait
./wisp ps
```

`init` creates `wisp.yaml` and `hello.wasm` without overwriting files. A session argument overrides the manifest default for that command.

```yaml
session: alice
module: ./hello.wasm
kind: http
```

Use the loopback URLs in `ps` to send HTTP requests. Each session gets a free port by default.

```sh
alice=$(./wisp ps | awk '$1 == "alice" {print $4}')
bob=$(./wisp ps | awk '$1 == "bob" {print $4}')
curl "$alice/"                 # Hello from Wisp!
./wisp restart alice
./wisp logs alice
./wisp down alice
curl "$bob/"                   # Hello from Wisp!
./wisp down bob
```

## Everyday commands

Use `-F path/to/wisp.yaml` to select a manifest. Module paths resolve relative to that file. Pass a session name to manage a running session from any directory.

| Command | Effect |
|---|---|
| `wisp check alice` | Validate the manifest and compile the module offline. |
| `wisp up alice --wait` | Start or update `alice` and wait up to two minutes for readiness. |
| `wisp up alice --watch` | Watch the manifest and compiled module. Ctrl-C stops watching and leaves `alice` running. |
| `wisp ps -o json` | List sessions, states, endpoints and revisions. Omit `-o json` for a table. |
| `wisp logs alice -f` | Follow output from the runner for `alice`. |
| `wisp restart alice` | Restart `alice` from its stored module and settings. |
| `wisp wait alice` | Check the local runner or wait for Pod readiness. |
| `wisp render alice --image wisp:dev` | Print Kubernetes JSON including the module bytes, offline. |
| `wisp down alice` | Stop `alice` and remove its stored revisions. |

## Kubernetes

Build the shared runner image once per Wisp version for the nodes' architecture. The following example uses an existing [kind](https://kind.sigs.k8s.io/) cluster named `dev` with the same architecture as the laptop. Run it from the repository root after `init`.

```sh
export WISP_IMAGE=wisp:dev
docker build -t "$WISP_IMAGE" .
kind load docker-image "$WISP_IMAGE" --name dev

export WISP_TARGET=kube WISP_CONTEXT=kind-dev WISP_NAMESPACE=default
./wisp render alice > resources.json
./wisp up alice --wait
./wisp up bob --wait
./wisp ps
```

HTTP sessions get a ClusterIP Service. To test `alice` from the laptop, run `kubectl --context kind-dev -n default port-forward service/wisp-alice 7183:http` in another terminal, then `curl http://127.0.0.1:7183/`. Stop the port-forward with Ctrl-C.

```sh
./wisp down alice
./wisp down bob
unset WISP_TARGET WISP_CONTEXT WISP_NAMESPACE WISP_IMAGE
```

For remote clusters, set `WISP_IMAGE` to a versioned runner image the nodes can pull. Wisp invokes `kubectl` using the current context and the `default` namespace unless configured otherwise. The namespace must already exist. Flags `--target`, `--context`, `--namespace` and `--image` override the corresponding environment variables. The default target is `local`.

## Guest interface

Compile a WASI Preview 1 command exporting `_start()`. The [Go example](examples/echo/main.go) reads stdin and returns the session name, method, path and body.

```sh
GOOS=wasip1 GOARCH=wasm go build -o examples/echo/echo.wasm ./examples/echo
./wisp up alice -F examples/echo/wisp.yaml --wait
url=$(./wisp ps | awk '$1 == "alice" {print $4}')
curl -d "a message" "$url/inbox"
# [alice] Received POST /inbox
# a message
./wisp down alice
```

| Setting | Behavior |
|---|---|
| `session` | Default tenant name. Use 1–36 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit. |
| `kind: http` | One invocation at a time, with fresh guest memory per request. Stdin carries the body, stdout becomes a plain-text response and stderr goes to logs. |
| `kind: worker` | One background command with empty stdin. Both output streams go to logs. Exits trigger a restart after 1–30 seconds of backoff. |
| `args`, `env` | Optional arguments and string map. The runner sets argv[0] and `WISP_SESSION` to the session name. HTTP also sets `WISP_METHOD`, `WISP_PATH` and `WISP_QUERY`. |
| `port` | Optional HTTP port from 1024 to 65535. Omit for automatic local assignment and port 7183 inside each Pod. Explicit local ports must be unique. |

## Isolation and lifecycle

- **Guest access** — Guests have no host filesystem mounts, inherited environment or outbound sockets. Each invocation has up to 256 MiB of linear memory. HTTP requests have a 30-second budget and an 8 MiB limit in each direction.
- **Local** — Session files live in `$WISP_HOME/sessions/<session>` under `~/.wisp` by default. Run `up` again after a reboot.
- **Kubernetes** — The runner mounts only its session's immutable ConfigMap chunks and verifies the revision. Modules can be up to 32 MiB. Old chunks remain until `down`. The Pod runs without a service account token. If the Pod is deleted, run `up` again.
- **Trust boundary** — Session names scope execution and lifecycle operations. Operators with access to the same local account or Kubernetes namespace can manage multiple sessions. HTTP endpoints have no built-in authentication. Use separate OS accounts or Kubernetes namespaces, RBAC and network policies for mutually untrusted operators. Keep secrets out of manifests and ConfigMaps.

## Tests

```sh
go test -race ./...
go vet ./...
./test/smoke.sh local
WISP_CONTEXT=kind-dev WISP_IMAGE=wisp:dev ./test/smoke.sh kube
```

The [smoke test](test/smoke.sh) starts two sessions from one module, checks their identities and endpoints, restarts one, converts it to a worker and removes it while the other continues serving. Use a disposable cluster context for the Kubernetes test.
