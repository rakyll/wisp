package runner

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rakyll/wisp/internal/app"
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
