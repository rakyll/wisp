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
manifest="$WISP_HOME/wisp.yaml"
wisp() { command wisp --file "$manifest" "$@"; }
cleanup() {
  wisp destroy "$a"
  wisp destroy "$b"
  rm -rf "$WISP_HOME"
}
trap cleanup EXIT

endpoint() {
  wisp ps | awk -v session="$1" '$1 == session && $2 == "ready" {print $3}'
}
request() {
  if [ "$target" = kube ]; then
    proxy="/api/v1/namespaces/${WISP_NAMESPACE:-default}/services/wisp-$1:http/proxy"
    if [ "$#" = 1 ]; then
      kubectl --context "$WISP_CONTEXT" get --raw "$proxy/"
    else
      printf %s "$2" | kubectl --context "$WISP_CONTEXT" create --raw "$proxy/inbox" -f -
    fi
  elif [ "$#" = 1 ]; then
    curl -fsS "$(endpoint "$1")/"
  else
    curl -fsS -d "$2" "$(endpoint "$1")/inbox"
  fi
}
wisp init "$a"
wisp validate
wisp up --wait
test "$(request "$a")" = 'Hello from Wisp!'

# Start two independent sessions from the same multi-chunk module.
GOOS=wasip1 GOARCH=wasm go build -o "$WISP_HOME/echo.wasm" ./examples/echo
cp examples/echo/wisp.yaml "$manifest"
wisp up "$a" --wait
wisp up "$b" --wait
wisp ps
test "$(endpoint "$a")" != "$(endpoint "$b")"
test "$(request "$a" first)" = "$(printf '[%s] Received POST /inbox\nfirst' "$a")"
test "$(request "$b" second)" = "$(printf '[%s] Received POST /inbox\nsecond' "$b")"
wisp logs "$a" | grep 'POST'
other=$(endpoint "$b")
wisp restart "$a"
wisp wait "$a"
test "$(request "$a" restarted)" = "$(printf '[%s] Received POST /inbox\nrestarted' "$a")"
printf '\nport: 80\n' >> "$manifest"
if wisp up "$a" --wait; then
  echo "accepted an invalid port" >&2
  exit 1
fi
test "$(request "$a" unchanged)" = "$(printf '[%s] Received POST /inbox\nunchanged' "$a")"
wisp down "$a"
test "$(endpoint "$b")" = "$other"
test "$(request "$b" alive)" = "$(printf '[%s] Received POST /inbox\nalive' "$b")"
