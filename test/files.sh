#!/bin/sh
# Exercise the same WASI guest and file operations on either target.
set -eu
export WISP_TARGET=${1:-local}
case "$WISP_TARGET" in
  local) ;;
  kube) : "${WISP_CONTEXT:?set a test context}" "${WISP_IMAGE:?set the image}" ;;
  *) exit 2 ;;
esac

WISP_HOME=$(mktemp -d)
export WISP_HOME
a=fs-a-$$
b=fs-b-$$
cleanup() {
  wisp destroy "$a"
  wisp destroy "$b"
  rm -rf "$WISP_HOME"
}
trap cleanup EXIT
cp examples/files/wisp.yaml "$WISP_HOME/"
GOOS=wasip1 GOARCH=wasm go build -o "$WISP_HOME/files.wasm" ./examples/files
cd "$WISP_HOME"
request() {
  if [ "$WISP_TARGET" = kube ]; then
    proxy="/api/v1/namespaces/${WISP_NAMESPACE:-default}/services/wisp-$1:http/proxy/"
    if [ "$#" = 1 ]; then
      kubectl --context "$WISP_CONTEXT" get --raw "$proxy"
    else
      printf %s "$2" | kubectl --context "$WISP_CONTEXT" create --raw "$proxy" -f -
    fi
  else
    url=$(wisp ps | awk -v id="$1" '$1==id {print $3}')
    if [ "$#" = 1 ]; then curl -fsS "$url/"; else curl -fsS -d "$2" "$url/"; fi
  fi
}
wisp up "$a" --wait
wisp up "$b" --wait
test "$(request "$a" from-guest)" = "Hello $a #1: from-guest"
test "$(wisp cat "$a:/workspace/message")" = from-guest
listing=$(wisp ls "$b:/workspace")
test -z "$listing"
mkdir -p project/sub
printf from-cli > project/message
printf 'a\000b' > project/sub/binary
wisp cp project "$a:/workspace"
wisp ls "$a:/workspace" | grep '^sub/$'
wisp du "$a" | grep '^11 / 1073741824 bytes$'
wisp cp "$a:/workspace" output
diff -r project output
wisp snapshot "$a"
tar -tf "$a.tar" | grep '^sub/binary$'
wisp clone "$a" "$b"
test "$(wisp cat "$b:/workspace/message")" = from-cli
if wisp clone "$a" "$b"; then exit 1; fi
test "$(request "$b" independent)" = "Hello $b #1: independent"
test "$(request "$a")" = "Hello $a #2: from-cli"
wisp restart "$a"
wisp wait "$a"
test "$(request "$a")" = "Hello $a #1: from-cli"
wisp down "$a"
wisp up "$a" --wait
test "$(wisp cat "$a:/workspace/message")" = from-cli
wisp destroy "$a"
wisp up "$a" --wait
listing=$(wisp ls "$a:/workspace")
test -z "$listing"
wisp restore "$a.tar" "$a"
test "$(wisp cat "$a:/workspace/message")" = from-cli
sed 's/persistent: true/persistent: false/'  wisp.yaml > ephemeral.yaml
wisp up "$b" -F ephemeral.yaml --wait
wisp cp project/message "$b:/workspace/test"
test "$(wisp cat "$b:/workspace/test")" = from-cli
wisp restart "$b"
wisp wait "$b"
listing=$(wisp ls "$b:/workspace")
test -z "$listing"
