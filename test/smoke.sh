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

# Build the echo example.
GOOS=wasip1 GOARCH=wasm go build -o "$WISP_HOME/echo.wasm" ./examples/echo
cp examples/echo/wisp.yaml "$WISP_HOME/echo.yaml"
cp examples/echo/wisp.yaml "$WISP_HOME/storage.yaml"

# Validate and start two independent sessions from one module.
wisp validate "$a" -F "$WISP_HOME/echo.yaml"
wisp up "$a" -F "$WISP_HOME/echo.yaml" --wait
wisp up "$b" -F "$WISP_HOME/echo.yaml"
wisp wait "$b"
wisp ps
wisp status "$a" | grep '^state:.*ready$'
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

# Update session a to serve on two named ports simultaneously (http + health).
p1=$((20000 + ($$ % 10000) * 2))
p2=$((p1 + 1))
printf 'ports:\n  http: %d\n  health: %d\n' "$p1" "$p2" >> "$WISP_HOME/echo.yaml"
wisp up "$a" -F "$WISP_HOME/echo.yaml" --wait
if [ "$target" = local ]; then
  wisp status "$a" | grep "^ports:.*health=$p2, http=$p1$"
  test "$(endpoints "$a")" = "health=http://127.0.0.1:$p2,http=http://127.0.0.1:$p1"
  test "$(post "http://127.0.0.1:$p1" one p1)" = "$(printf '[%s] Received POST /one\np1' "$a")"
  test "$(curl -fsS "http://127.0.0.1:$p2/")" = "ok"
else
  test "$(post "$a" one p1 http)" = "$(printf '[%s] Received POST /one\np1' "$a")"
  test "$(kubectl --context "$WISP_CONTEXT" get --raw "/api/v1/namespaces/${WISP_NAMESPACE:-default}/services/wisp-$a:health/proxy/")" = "ok"
fi

# Verify invalid port leaves session a running.
printf 'session: %s\nmodule: ./echo.wasm\nports:\n  http: 80\n' "$a" > "$WISP_HOME/bad.yaml"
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
wisp up "$f" -F "$WISP_HOME/storage.yaml" --wait
if [ "$target" = local ]; then
  mkdir -p "$WISP_HOME/upload/sub"
  printf 'saved' > "$WISP_HOME/upload/hello.txt"
  printf 'from-cp' > "$WISP_HOME/upload/sub/data.txt"
  wisp cp "$WISP_HOME/upload" "$f:/workspace"
  wisp cp "$f:/workspace/hello.txt" "$WISP_HOME/downloaded.txt"
  test "$(cat "$WISP_HOME/downloaded.txt")" = "saved"
  wisp snapshot "$f" "$WISP_HOME/backup.tar"
  tar -tf "$WISP_HOME/backup.tar" | grep '^hello.txt$'
  tar -tf "$WISP_HOME/backup.tar" | grep '^sub/data.txt$'
  wisp down "$f"
  wisp up "$f" -F "$WISP_HOME/storage.yaml" --wait
  wisp cp "$f:/workspace/sub/data.txt" "$WISP_HOME/after-down.txt"
  test "$(cat "$WISP_HOME/after-down.txt")" = "from-cp"
  wisp destroy "$f"
  wisp up "$f" -F "$WISP_HOME/storage.yaml" --wait
  if wisp cp "$f:/workspace/hello.txt" "$WISP_HOME/should-fail.txt" 2>/dev/null; then
    echo "workspace survived destroy" >&2
    exit 1
  fi
  wisp restore "$WISP_HOME/backup.tar" "$f"
  wisp cp "$f:/workspace/hello.txt" "$WISP_HOME/restored.txt"
  test "$(cat "$WISP_HOME/restored.txt")" = "saved"
  if wisp restore "$WISP_HOME/backup.tar" "$f"; then
    echo "restored over non-empty workspace" >&2
    exit 1
  fi
fi
