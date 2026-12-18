package runner

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"wasm-kube/internal/app"
)

func TestConcurrentHTTP(t *testing.T) {
	engine, err := Compile(t.Context(), app.Bundle{Spec: app.Spec{Session: "demo"}, Wasm: app.Example})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	h := engine.handler()
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			r := httptest.NewRequest("POST", "/greet?lang=en", strings.NewReader("test"))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Body.String() != "Hello from Wisp!\n" {
				t.Errorf("%d: %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
}

func TestCompileRejectsUnsupportedModules(t *testing.T) {
	for _, data := range [][]byte{[]byte("bad"), app.Example[:8], bytes.Replace(app.Example, []byte("fd_write"), []byte("fd_other"), 1)} {
		if e, err := Compile(t.Context(), app.Bundle{Wasm: data}); err == nil {
			e.Close()
			t.Fatalf("accepted %x", data)
		}
	}
}

func TestStopWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine, err := Compile(ctx, app.Bundle{Spec: app.Spec{Session: "jobs", Kind: "worker"}, Wasm: app.Example})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx, nil) }()
	time.AfterFunc(50*time.Millisecond, cancel)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not stop during backoff")
	}
}
