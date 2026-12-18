// Package runner hosts the same WASI Preview 1 commands locally and in pods.
package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"github.com/rakyll/wisp/internal/app"
)

type Engine struct {
	fs      wazero.FSConfig
	unmount func()
	spec    app.Spec
	rt      wazero.Runtime
	code    wazero.CompiledModule
}

func Compile(ctx context.Context, b app.Bundle) (*Engine, error) {
	cfg := wazero.NewRuntimeConfig().WithCloseOnContextDone(true).WithMemoryLimitPages(4096)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	e := &Engine{spec: b.Spec, rt: rt}
	if err := e.compile(ctx, b.Wasm); err != nil {
		e.Close()
		return nil, fmt.Errorf("invalid WASI module: %w", err)
	}
	return e, nil
}

func (e *Engine) compile(ctx context.Context, data []byte) error {
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, e.rt); err != nil {
		return err
	}
	code, err := e.rt.CompileModule(ctx, data)
	if err != nil {
		return err
	}
	start := code.ExportedFunctions()["_start"]
	if start == nil || len(start.ParamTypes())+len(start.ResultTypes()) != 0 {
		return errors.New("expected an exported _start() with no results")
	}
	if len(code.ImportedMemories()) != 0 {
		return errors.New("imported memories are unsupported")
	}
	host := e.rt.Module(wasi_snapshot_preview1.ModuleName).ExportedFunctionDefinitions()
	for _, f := range code.ImportedFunctions() {
		m, n, _ := f.Import()
		h := host[n]
		if m != wasi_snapshot_preview1.ModuleName || h == nil || !slices.Equal(h.ParamTypes(), f.ParamTypes()) || !slices.Equal(h.ResultTypes(), f.ResultTypes()) {
			return fmt.Errorf("unsupported import or signature %s.%s", m, n)
		}
	}
	e.code = code
	return nil
}

func (e *Engine) Close() {
	_ = e.rt.Close(context.Background())
	if e.unmount != nil {
		e.unmount()
	}
}

func (e *Engine) invoke(ctx context.Context, in io.Reader, out io.Writer, request *http.Request) error {
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithEnv("WISP_SESSION", e.spec.Session).
		WithArgs(append([]string{e.spec.Session}, e.spec.Args...)...).
		WithStdin(in).
		WithStdout(out).
		WithStderr(os.Stderr).
		WithRandSource(rand.Reader).
		WithSysWalltime().
		WithSysNanotime().
		WithNanosleep(func(ns int64) {
			if ns <= 0 {
				return
			}
			timer := time.NewTimer(time.Duration(ns))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
		})
	if e.fs != nil {
		cfg = cfg.WithFSConfig(e.fs).WithEnv("PWD", "/workspace").WithEnv("TMPDIR", "/tmp")
	}
	for k, v := range e.spec.Env {
		cfg = cfg.WithEnv(k, v)
	}
	cfg = cfg.
		WithEnv("WISP_METHOD", request.Method).
		WithEnv("WISP_PATH", request.URL.EscapedPath()).
		WithEnv("WISP_QUERY", request.URL.RawQuery)
	instance, err := e.rt.InstantiateModule(ctx, e.code, cfg)
	if instance != nil {
		_ = instance.Close(context.Background())
	}
	var exit *sys.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 0 {
		return nil
	}
	return err
}

const maxIO = 8 << 20

type output struct {
	buf      bytes.Buffer
	overflow bool
}

func (o *output) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > maxIO {
		o.overflow = true
		return 0, errors.New("response exceeds 8 MiB")
	}
	return o.buf.Write(p)
}

// Each session admits one invocation at a time with private memory and descriptors.
func (e *Engine) handler() http.Handler {
	slots := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		in, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIO))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "request body exceeds 8 MiB", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "invalid request body", http.StatusBadRequest)
			}
			return
		}
		var out output
		err = e.invoke(ctx, bytes.NewReader(in), &out, r)
		if err != nil || out.overflow {
			log.Printf("%s %q failed: %v (output overflow=%t)", r.Method, r.URL.EscapedPath(), err, out.overflow)
			http.Error(w, "wasm invocation failed", http.StatusBadGateway)
			return
		}
		log.Printf("%s %q 200 %d bytes", r.Method, r.URL.EscapedPath(), out.buf.Len())
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if _, err := w.Write(out.buf.Bytes()); err != nil {
			log.Printf("%s %q write failed: %v", r.Method, r.URL.EscapedPath(), err)
		}
	})
}

func (e *Engine) Run(ctx context.Context, ln net.Listener) error {
	log.Printf("starting session %s", e.spec.Session)
	srv := http.Server{
		Handler:      e.handler(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 35 * time.Second,
		IdleTimeout:  60 * time.Second,
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
