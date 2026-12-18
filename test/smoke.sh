#!/bin/sh
# Run from the repo root after installing wisp. Use a disposable kube context.
set -eu
target=${1:-local}
case "$target" in
  local) ;;
  kube) : "${WISP_CONTEXT:?set a test context}" "${WISP_IMAGE:?set the image}" ;;
  *) exit 2 ;;
esac

export WISP_TARGET="$target"
WISP_HOME="$(mktemp -d)"
export WISP_HOME
a="first-$$"
b="second-$$"
f="files-$$"
cleanup() {
  wisp destroy "$a" || true
  wisp destroy "$b" || true
  wisp destroy "$f" || true
  rm -rf "$WISP_HOME"
}
trap cleanup EXIT

endpoints() {
  wisp ps | awk -v session="$1" '$1 == session && $2 == "ready" {print $3}'
}
post() {
  if [ "$target" = kube ]; then
    port_name=${4:-http}
    proxy="/api/v1/namespaces/${WISP_NAMESPACE:-default}/services/wisp-$1:$port_name/proxy/$2"
    printf %s "$3" | kubectl --context "$WISP_CONTEXT" create --raw "$proxy" -f -
  else
    curl -fsS -d "$3" "$1/$2"
  fi
}

# Build both examples.
GOOS=wasip1 GOARCH=wasm go build -o "$WISP_HOME/echo.wasm" ./examples/echo
GOOS=wasip1 GOARCH=wasm go build -o "$WISP_HOME/files.wasm" ./examples/files
cp examples/echo/wisp.yaml "$WISP_HOME/echo.yaml"
cp examples/files/wisp.yaml "$WISP_HOME/files.yaml"

# Validate and start two independent sessions from one module.
wisp validate "$a" -F "$WISP_HOME/echo.yaml"
wisp up "$a" -F "$WISP_HOME/echo.yaml" --wait
wisp up "$b" -F "$WISP_HOME/echo.yaml"
wisp wait "$b"
wisp ps
ep_a=$(endpoints "$a")
ep_b=$(endpoints "$b")
test "$ep_a" != "$ep_b"
if [ "$target" = local ]; then
  test "$(post "$ep_a" inbox first)" = "$(printf '[%s] Received POST /inbox\nfirst' "$a")"
  test "$(post "$ep_b" inbox second)" = "$(printf '[%s] Received POST /inbox\nsecond' "$b")"
else
  test "$(post "$a" inbox first)" = "$(printf '[%s] Received POST /inbox\nfirst' "$a")"
  test "$(post "$b" inbox second)" = "$(printf '[%s] Received POST /inbox\nsecond' "$b")"
fi
wisp logs "$a" | grep 'POST'

# Update session a to serve on two ports simultaneously.
p1=$((20000 + ($$ % 10000) * 2))
p2=$((p1 + 1))
printf 'ports: [%d, %d]\n' "$p1" "$p2" >> "$WISP_HOME/echo.yaml"
wisp up "$a" -F "$WISP_HOME/echo.yaml" --wait
if [ "$target" = local ]; then
  test "$(endpoints "$a")" = "http://127.0.0.1:$p1,http://127.0.0.1:$p2"
  test "$(post "http://127.0.0.1:$p1" one p1)" = "$(printf '[%s] Received POST /one\np1' "$a")"
  test "$(post "http://127.0.0.1:$p2" two p2)" = "$(printf '[%s] Received POST /two\np2' "$a")"
else
  test "$(post "$a" one p1 http)" = "$(printf '[%s] Received POST /one\np1' "$a")"
  test "$(post "$a" two p2 http-1)" = "$(printf '[%s] Received POST /two\np2' "$a")"
fi

# Verify invalid port leaves session a running.
printf 'session: %s\nmodule: ./echo.wasm\nports: [80]\n' "$a" > "$WISP_HOME/bad.yaml"
if wisp up "$a" -F "$WISP_HOME/bad.yaml"; then
  echo "accepted invalid port" >&2
  exit 1
fi
if [ "$target" = local ]; then
  test "$(post "http://127.0.0.1:$p1" still ok)" = "$(printf '[%s] Received POST /still\nok' "$a")"
fi

# Stop a while b keeps serving.
wisp destroy "$a"
if [ "$target" = local ]; then
  test "$(endpoints "$b")" = "$ep_b"
  test "$(post "$ep_b" inbox alive)" = "$(printf '[%s] Received POST /inbox\nalive' "$b")"
fi

# Exercise persistent /workspace, cp, snapshot, destroy, and restore.
wisp up "$f" -F "$WISP_HOME/files.yaml" --wait
ep_f=$(endpoints "$f")
if [ "$target" = local ]; then
  curl -fsS -X PUT -d "saved" "$ep_f/hello.txt"
  test "$(curl -fsS "$ep_f/hello.txt")" = "saved"
  mkdir -p "$WISP_HOME/upload/sub"
  printf 'from-cp' > "$WISP_HOME/upload/sub/data.txt"
  wisp cp "$WISP_HOME/upload" "$f:/workspace"
  test "$(curl -fsS "$ep_f/sub/data.txt")" = "from-cp"
  wisp cp "$f:/workspace/hello.txt" "$WISP_HOME/downloaded.txt"
  test "$(cat "$WISP_HOME/downloaded.txt")" = "saved"
  wisp snapshot "$f" "$WISP_HOME/backup.tar"
  tar -tf "$WISP_HOME/backup.tar" | grep '^hello.txt$'
  tar -tf "$WISP_HOME/backup.tar" | grep '^sub/data.txt$'
  wisp down "$f"
  wisp up "$f" -F "$WISP_HOME/files.yaml" --wait
  ep_f=$(endpoints "$f")
  test "$(curl -fsS "$ep_f/hello.txt")" = "saved"
  wisp destroy "$f"
  wisp up "$f" -F "$WISP_HOME/files.yaml" --wait
  ep_f=$(endpoints "$f")
  if curl -fsS "$ep_f/hello.txt" >/dev/null 2>&1; then
    echo "workspace survived destroy" >&2
    exit 1
  fi
  wisp restore "$WISP_HOME/backup.tar" "$f"
  test "$(curl -fsS "$ep_f/hello.txt")" = "saved"
  test "$(curl -fsS "$ep_f/sub/data.txt")" = "from-cp"
  if wisp restore "$WISP_HOME/backup.tar" "$f"; then
    echo "restored over non-empty workspace" >&2
    exit 1
  fi
fi
