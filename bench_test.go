package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/local"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "__local" {
		if err := local.Serve(context.Background(), os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func buildBenchBundle(b *testing.B) app.Bundle {
	b.Helper()
	wasmPath := filepath.Join(b.TempDir(), "echo.wasm")
	cmd := exec.Command("go", "build", "-o", wasmPath, "./examples/echo")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if msg, err := cmd.CombinedOutput(); err != nil {
		b.Fatalf("build echo.wasm: %v\n%s", err, msg)
	}
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		b.Fatal(err)
	}
	return app.Bundle{
		Spec: app.Spec{Session: "bench", Module: "echo.wasm"},
		Wasm: wasm,
	}
}

func BenchmarkLocalUp(b *testing.B) {
	bundle := buildBenchBundle(b)
	target := local.Target{Root: filepath.Join(b.TempDir(), "sessions")}
	b.ResetTimer()
	for b.Loop() {
		if err := target.Up(b.Context(), bundle); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		if err := target.Destroy(b.Context(), "bench"); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

func BenchmarkLocalDown(b *testing.B) {
	bundle := buildBenchBundle(b)
	target := local.Target{Root: filepath.Join(b.TempDir(), "sessions")}
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		if err := target.Up(b.Context(), bundle); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := target.Down(b.Context(), "bench"); err != nil {
			b.Fatal(err)
		}
	}
}
