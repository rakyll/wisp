package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rakyll/wisp/internal/app"
)

func TestWatch(t *testing.T) {
	o := options{file: filepath.Join(t.TempDir(), "wisp.yaml")}
	if err := app.Init(o.file, "demo"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	n := 0
	err := o.watch(ctx, time.Millisecond, func(b app.Bundle) error {
		n++
		switch n {
		case 1:
			return os.WriteFile(o.file, []byte("session: demo\nmodule: hello.wasm\nport: 7311\n"), 0600)
		case 2:
			if b.Spec.Port != 7311 {
				t.Fatal("missing manifest change")
			}
			// Append a custom section named x to change only the module.
			modified := slices.Concat(app.Example, []byte{0, 3, 1, 'x', 1})
			return os.WriteFile(b.Spec.ModulePath(o.file), modified, 0600)
		case 3:
			if len(b.Wasm) != len(app.Example)+5 {
				t.Fatal("missing wasm change")
			}
			cancel()
		}
		return nil
	})
	if err != nil || n != 3 {
		t.Fatal(n, err)
	}
}
