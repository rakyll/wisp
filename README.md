# Wisp

**One named session runs one WASI workload, locally or on Kubernetes.**

![One Wisp session on a laptop or in a Kubernetes Pod](docs/targets.svg)

A session is the tenant. Its name selects a private runner, workspace, module snapshot, configuration, logs and HTTP endpoint. Two sessions can use the same Wasm file and evolve independently. Reapplying an unchanged session leaves it running. An update stops its runner before starting the replacement.

Wisp embeds [wazero](https://github.com/tetratelabs/wazero) in the same Go binary on both targets. Each local session gets one process. Each Kubernetes session gets one standalone Pod.

## First two sessions

Install Wisp from the repository root with Go 1.25+ on macOS or Linux. The [starter module](internal/app/example.wat) comes with the CLI.

```sh
go install ./cmd/wisp
bin=$(go env GOBIN)
export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"

wisp init alice
wisp check
wisp up --wait
wisp up bob --wait
wisp ps
```

`init` creates `wisp.yaml` and `hello.wasm` without overwriting files. A session argument overrides the manifest default for that command.

```yaml
session: alice
module: ./hello.wasm
kind: http
```

Use the loopback URLs in `ps` to send HTTP requests. Each session gets a free port by default.

```sh
alice=$(wisp ps | awk '$1 == "alice" {print $4}')
bob=$(wisp ps | awk '$1 == "bob" {print $4}')
curl "$alice/"                 # Hello from Wisp!
wisp restart alice
wisp logs alice
wisp down alice
curl "$bob/"                   # Hello from Wisp!
wisp down bob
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
| `wisp down alice` | Stop the runner and remove deployed revisions. Keep the persistent workspace. |
| `wisp destroy alice` | Stop the named session and delete its local volume or Kubernetes claim. |

## Session filesystems

Every session has its own WASI paths. An HTTP request starts with fresh guest memory and sees the files left by earlier requests.

| Guest path | Access | Lifetime |
|---|---|---|
| `/workspace` | Read and write | Persistent by default. Reused by `restart` and by `up` after `down`. |
| `/tmp` | Read and write | 64 MiB of scratch space. A new local runner or Pod starts empty. |
| `/assets` | Read only | Text files from the manifest, tied to the module revision. |

The [files example](examples/files/main.go) saves POST bodies in `/workspace/message`, reads a greeting from `/assets` and increments a counter in `/tmp`.

```yaml
session: files
module: ./files.wasm
kind: http
filesystem:
  size: 1Gi
  persistent: true
  assets:
    greeting: Hello
```

```sh
GOOS=wasip1 GOARCH=wasm go build -o examples/files/files.wasm ./examples/files
wisp up -F examples/files/wisp.yaml --wait
url=$(wisp ps | awk '$1 == "files" {print $4}')
curl -d "saved" "$url/"               # Hello files #1: saved
wisp cat files:/workspace/message     # saved
wisp restart files
curl "$url/"                          # Hello files #1: saved
wisp down files
```

### Working with files

File commands require a running session. For a stopped session, run `wisp up` with the same session name and storage settings to reconnect. Only `/workspace` is available to these commands.

| Command | Effect |
|---|---|
| `wisp cp ./project alice:/workspace` | Copy the contents of a local directory into Alice's workspace. |
| `wisp cp alice:/workspace/results ./output` | Download a file or directory. |
| `wisp ls alice:/workspace` | List files and directories. |
| `wisp cat alice:/workspace/result.json` | Write a file to stdout. |
| `wisp du alice` | Report logical bytes used and the configured limit. |
| `wisp snapshot alice` | Write the workspace to a new local `alice.tar`. |
| `wisp restore alice.tar bob` | Import a snapshot into an empty running workspace. |
| `wisp clone alice bob` | Copy Alice's workspace into Bob's empty running workspace. Both sessions keep their own modules and settings. |

Snapshots contain regular files and directories. They exclude guest memory, logs, scratch space and assets. Clone uses a temporary local archive. Directory transfers replace matching files one at a time, so an interrupted transfer can leave completed files in place. Wisp rejects links and paths that leave the workspace.

### Storage settings

- `filesystem.size` defaults to `1Gi`. Specify whole bytes or use `Ki`, `Mi`, `Gi` or `Ti`. Wisp checks logical file sizes and limits each writable tree to 16,384 entries. Inline assets share the 64 KiB manifest configuration budget.
- `filesystem.persistent: false` gives the session a disposable workspace. Replacing the runner discards its contents. Switching to disposable storage leaves any existing persistent volume detached.
- Local persistent files live in `$WISP_HOME/volumes/<session>/workspace`. Kubernetes uses a [PersistentVolumeClaim](https://kubernetes.io/docs/concepts/storage/persistent-volumes/) named `wisp-<session>` in the selected namespace. The cluster needs a default StorageClass or a matching volume. The default `filesystem.accessMode` is `ReadWriteOnce`. Use `ReadWriteOncePod` with a compatible CSI driver to restrict the claim to one Pod. Disposable storage uses `emptyDir`.
- Wisp requires the original size and access mode when reusing a claim. To migrate, snapshot the workspace and restore into a new session. **`destroy` also removes retained storage after `down`.** The Kubernetes storage provider's reclaim policy governs the underlying disk. Local and Kubernetes volumes are separate. Use a snapshot to transfer data between targets.

## Kubernetes

Build the shared runner image once per Wisp version for the nodes' architecture. The following example uses an existing [kind](https://kind.sigs.k8s.io/) cluster named `dev` with the same architecture as the laptop. Run it from the repository root after `init`.

```sh
export WISP_IMAGE=wisp:dev
docker build -t "$WISP_IMAGE" .
kind load docker-image "$WISP_IMAGE" --name dev

export WISP_TARGET=kube WISP_CONTEXT=kind-dev WISP_NAMESPACE=default
wisp render alice > resources.json
wisp up alice --wait
wisp up bob --wait
wisp ps
```

The runner image includes the file transfer helper. File commands use `kubectl exec` and require permission to execute in the session Pod. HTTP sessions get a ClusterIP Service. To test `alice` from the laptop, run `kubectl --context kind-dev -n default port-forward service/wisp-alice 7183:http` in another terminal, then `curl http://127.0.0.1:7183/`. Stop the port-forward with Ctrl-C.

```sh
wisp down alice
wisp down bob
unset WISP_TARGET WISP_CONTEXT WISP_NAMESPACE WISP_IMAGE
```

For remote clusters, set `WISP_IMAGE` to a versioned runner image the nodes can pull. Wisp invokes `kubectl` using the current context and the `default` namespace unless configured otherwise. The namespace must already exist. Flags `--target`, `--context`, `--namespace` and `--image` override the corresponding environment variables. The default target is `local`.

## Guest interface

Compile a WASI Preview 1 command exporting `_start()`. The [Go example](examples/echo/main.go) reads stdin and returns the session name, method, path and body.

```sh
GOOS=wasip1 GOARCH=wasm go build -o examples/echo/echo.wasm ./examples/echo
wisp up alice -F examples/echo/wisp.yaml --wait
url=$(wisp ps | awk '$1 == "alice" {print $4}')
curl -d "a message" "$url/inbox"
# [alice] Received POST /inbox
# a message
wisp down alice
```

| Setting | Behavior |
|---|---|
| `session` | Default tenant name. Use 1–36 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit. |
| `kind: http` | One invocation at a time, with fresh guest memory per request. Stdin carries the body, stdout becomes a plain-text response and stderr goes to logs. |
| `kind: worker` | One background command with empty stdin. Both output streams go to logs. Exits trigger a restart after 1–30 seconds of backoff. |
| `args`, `env` | Optional arguments and string map. The runner sets argv[0] and `WISP_SESSION` to the session name. HTTP also sets `WISP_METHOD`, `WISP_PATH` and `WISP_QUERY`. |
| `port` | Optional HTTP port from 1024 to 65535. Omit for automatic local assignment and port 7183 inside each Pod. Explicit local ports must be unique. |

## Isolation and lifecycle

- **Guest access** — Wisp restricts writable guest paths using [Go directory roots](https://go.dev/blog/osroot). Guests receive only the three configured mounts, explicit environment variables and no outbound sockets. Each invocation has up to 256 MiB of linear memory. HTTP requests have a 30-second budget and an 8 MiB limit in each direction.
- **Local** — Runner state and logs live in `$WISP_HOME/sessions/<session>` under `~/.wisp` by default. Run `up` again after a reboot.
- **Kubernetes** — The runner mounts its immutable ConfigMap chunks separately from guest storage and verifies the revision. Modules can be up to 32 MiB. Old chunks remain until `down`. The Pod runs without a service account token. If the Pod is deleted, run `up` again.
- **Trust boundary** — Session names scope execution and lifecycle operations. Operators with access to the same local account or Kubernetes namespace can manage multiple sessions. HTTP endpoints have no built-in authentication. Use separate OS accounts or Kubernetes namespaces, RBAC and network policies for mutually untrusted operators. Keep secrets out of manifests and ConfigMaps.

## Tests

Run these commands from the repository root after installing Wisp.

```sh
go test -race ./...
go vet ./...
./test/smoke.sh local
./test/files.sh local
WISP_CONTEXT=kind-dev WISP_IMAGE=wisp:dev ./test/smoke.sh kube
WISP_CONTEXT=kind-dev WISP_IMAGE=wisp:dev ./test/files.sh kube
```

The [smoke test](test/smoke.sh) starts two sessions from one module, checks their identities and endpoints, restarts one, converts it to a worker and removes it while the other continues serving. The [filesystem test](test/files.sh) covers guest and CLI writes, snapshots, workspace isolation and volume lifetimes. Use a disposable cluster context for Kubernetes tests.
