package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakyll/wisp/internal/app"
)

func TestConcurrentHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	engine, err := Compile(ctx, app.Bundle{Spec: app.Spec{Session: "demo"}, Wasm: app.Example})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	ready := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		done <- engine.Run(ctx, "127.0.0.1", 0, func(port int) error {
			ready <- port
			return nil
		})
	}()

	var port int
	select {
	case port = <-ready:
	case err := <-done:
		t.Fatalf("runner exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runner")
	}

	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   5 * time.Second,
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/greet?lang=en", port)

	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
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
			if resp.StatusCode != http.StatusOK || string(body) != "Hello from Wisp!\n" {
				t.Errorf("%d: %q", resp.StatusCode, body)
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

func TestCompileRejectsUnsupportedModules(t *testing.T) {
	for _, data := range [][]byte{[]byte("bad"), app.Example[:8], bytes.Replace(app.Example, []byte("fd_write"), []byte("fd_other"), 1)} {
		if e, err := Compile(t.Context(), app.Bundle{Wasm: data}); err == nil {
			e.Close()
			t.Fatalf("accepted %x", data)
		}
	}
}
