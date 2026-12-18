// Package runner hosts WASI Preview 1 HTTP servers locally and in pods.
package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental/sock"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"github.com/rakyll/wisp/internal/app"
)

type Engine struct {
	fs       wazero.FSConfig
	preopens int
	unmount  func()
	spec     app.Spec
	rt       wazero.Runtime
	code     wazero.CompiledModule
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

func (e *Engine) moduleConfig(ctx context.Context) wazero.ModuleConfig {
	// wazero's poll_oneoff sleeps for the full clock timeout even when a
	// non-blocking socket subscription is present. Cap individual sleeps so
	// Go's WASI netpoller wakes promptly for incoming connections while still
	// respecting timers via SysNanotime and avoiding busy spinning.
	const maxPollSleep = 5 * time.Millisecond

	cfg := wazero.NewModuleConfig().
		WithName("").
		WithStartFunctions().
		WithEnv("WISP_SESSION", e.spec.Session).
		WithEnv("WISP_LISTEN_FD", strconv.Itoa(3+e.preopens)).
		WithArgs(append([]string{e.spec.Session}, e.spec.Args...)...).
		WithStdout(os.Stdout).
		WithStderr(os.Stderr).
		WithRandSource(rand.Reader).
		WithSysWalltime().
		WithSysNanotime().
		WithNanosleep(func(ns int64) {
			if ns <= 0 {
				return
			}
			d := min(time.Duration(ns), maxPollSleep)
			timer := time.NewTimer(d)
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
	return cfg
}

func freePort(host string) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

func (e *Engine) instantiate(ctx context.Context, host string, port int) (api.Module, int, error) {
	attempts := 1
	if port == 0 {
		attempts = 8
	}
	cfg := e.moduleConfig(ctx)
	var lastErr error
	for range attempts {
		bound := port
		if port == 0 {
			var err error
			bound, err = freePort(host)
			if err != nil {
				return nil, 0, err
			}
		}
		sockCtx := sock.WithConfig(ctx, sock.NewConfig().WithTCPListener(host, bound))
		mod, err := e.rt.InstantiateModule(sockCtx, e.code, cfg)
		if err == nil {
			return mod, bound, nil
		}
		lastErr = err
		if port != 0 || !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
	}
	return nil, 0, lastErr
}

// Run pre-opens a TCP listener on host:port, notifies onReady with the bound
// port, and runs the guest server until ctx is cancelled or the module exits.
func (e *Engine) Run(ctx context.Context, host string, port int, onReady func(int) error) error {
	log.Printf("starting session %s", e.spec.Session)
	mod, bound, err := e.instantiate(ctx, host, port)
	if err != nil {
		return err
	}
	defer func() { _ = mod.Close(context.Background()) }()

	if onReady != nil {
		if err := onReady(bound); err != nil {
			return err
		}
	}

	_, err = mod.ExportedFunction("_start").Call(ctx)
	if ctx.Err() != nil {
		return nil
	}
	var exit *sys.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 0 {
		return nil
	}
	return err
}
