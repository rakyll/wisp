package local

import (
	"os"
	"path/filepath"
	"testing"

	"wasm-kube/internal/app"
)

func TestSessions(t *testing.T) {
	target := Target{Root: t.TempDir()}
	ctx := t.Context()
	for _, name := range []string{"alice", "bob"} {
		s := state{Spec: app.Spec{Session: name, Kind: "worker", Module: "demo.wasm"}, Revision: "aabbccddeeff1234"}
		dir := filepath.Join(target.Root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := save(dir, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := target.Down(ctx, "../alice"); err == nil {
		t.Fatal("accepted invalid session")
	}
	for range 2 {
		if err := target.Down(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	items, err := target.List(ctx)
	if err != nil || len(items) != 1 || items[0].Session != "bob" || items[0].State != "stopped" {
		t.Fatal(items, err)
	}
}
