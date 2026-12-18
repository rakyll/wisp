package runner

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakyll/wisp/internal/app"
)

func buildEchoWasm(t *testing.T) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "echo.wasm")
	cmd := exec.Command("go", "build", "-o", out, "../../examples/echo")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build echo.wasm: %v\n%s", err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMultiPortHTTP(t *testing.T) {
	wasm := buildEchoWasm(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	bundle := app.Bundle{
		Spec: app.Spec{
			Session: "demo",
			Env:     map[string]string{"GREETING": "Hi"},
		},
		Wasm: wasm,
	}
	engine, err := Compile(ctx, bundle)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	ready := make(chan map[string]int, 1)
	done := make(chan error, 1)
	go func() {
		done <- engine.Run(ctx, "127.0.0.1", map[string]int{"http": 0, "health": 0}, func(ports map[string]int) error {
			ready <- ports
			return nil
		})
	}()

	var ports map[string]int
	select {
	case ports = <-ready:
	case err := <-done:
		t.Fatalf("runner exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runner")
	}
	if len(ports) != 2 || ports["http"] == 0 || ports["health"] == 0 || ports["http"] == ports["health"] {
		t.Fatalf("expected 2 distinct named ports, got %v", ports)
	}

	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   5 * time.Second,
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			url := fmt.Sprintf("http://127.0.0.1:%d/greet", ports["http"])
			resp, err := client.Post(url, "text/plain", strings.NewReader("test"))
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Error(err)
				return
			}
			want := "[demo] Hi POST /greet\ntest"
			if resp.StatusCode != http.StatusOK || string(body) != want {
				t.Errorf("http port: got %d %q, want %q", resp.StatusCode, body, want)
			}
		})
		wg.Go(func() {
			url := fmt.Sprintf("http://127.0.0.1:%d/", ports["health"])
			resp, err := client.Get(url)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Error(err)
				return
			}
			if resp.StatusCode != http.StatusOK || string(body) != "ok\n" {
				t.Errorf("health port: got %d %q, want %q", resp.StatusCode, body, "ok\n")
			}
		})
	}
	wg.Wait()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runner returned error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runner shutdown")
	}
}

func TestCompileRejectsInvalidModules(t *testing.T) {
	for _, data := range [][]byte{[]byte("bad"), {0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}} {
		if e, err := Compile(t.Context(), app.Bundle{Wasm: data}); err == nil {
			e.Close()
			t.Fatalf("accepted %x", data)
		}
	}
}
