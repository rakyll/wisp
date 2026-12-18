// Package runner hosts WASI Preview 1 HTTP servers locally and in pods.
package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"maps"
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

func (e *Engine) Mount(workspace, scratch string) error {
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return err
	}
	e.fs = wazero.NewFSConfig().
		WithDirMount(workspace, "/workspace").
		WithDirMount(scratch, "/tmp")
	e.preopens = 2
	return nil
}

func (e *Engine) Close() {
	_ = e.rt.Close(context.Background())
}

func (e *Engine) moduleConfig(ctx context.Context, names []string) wazero.ModuleConfig {
	// wazero's poll_oneoff sleeps for the full clock timeout even when a
	// non-blocking socket subscription is present. Cap individual sleeps so
	// Go's WASI netpoller wakes promptly for incoming connections while still
	// respecting timers via SysNanotime and avoiding busy spinning.
	const maxPollSleep = 5 * time.Millisecond

	cfg := wazero.NewModuleConfig().
		WithName("").
		WithStartFunctions().
		WithEnv("WISP_SESSION", e.spec.Session).
		WithArgs(e.spec.Session).
		WithStdout(os.Stdout).
		WithStderr(os.Stderr).
		WithRandSource(rand.Reader).
		WithSysWalltime().
		WithSysNanotime().
		WithNanosleep(func(ns int64) {
			if ns <= 0 {
				return
			}
			timer := time.NewTimer(min(time.Duration(ns), maxPollSleep))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
		})
	for i, name := range names {
		cfg = cfg.WithEnv(app.PortEnvVar(name), strconv.Itoa(3+e.preopens+i))
	}
	if e.fs != nil {
		cfg = cfg.WithFSConfig(e.fs).WithEnv("PWD", "/workspace").WithEnv("TMPDIR", "/tmp")
	}
	for k, v := range e.spec.Env {
		cfg = cfg.WithEnv(k, v)
	}
	return cfg
}

func freePorts(host string, names []string, requested map[string]int) (map[string]int, error) {
	bound := make(map[string]int, len(names))
	var opened []net.Listener
	defer func() {
		for _, ln := range opened {
			_ = ln.Close()
		}
	}()
	for _, name := range names {
		if p := requested[name]; p != 0 {
			bound[name] = p
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			return nil, err
		}
		opened = append(opened, ln)
		bound[name] = ln.Addr().(*net.TCPAddr).Port
	}
	return bound, nil
}

func (e *Engine) instantiate(ctx context.Context, host string, ports map[string]int) (api.Module, map[string]int, error) {
	if len(ports) == 0 {
		ports = map[string]int{"http": 0}
	}
	names := slices.Sorted(maps.Keys(ports))
	hasAuto := false
	for _, p := range ports {
		if p == 0 {
			hasAuto = true
			break
		}
	}
	attempts := 1
	if hasAuto {
		attempts = 8
	}
	cfg := e.moduleConfig(ctx, names)
	var lastErr error
	for range attempts {
		bound, err := freePorts(host, names, ports)
		if err != nil {
			return nil, nil, err
		}
		sockCfg := sock.NewConfig()
		for _, name := range names {
			sockCfg = sockCfg.WithTCPListener(host, bound[name])
		}
		mod, err := e.rt.InstantiateModule(sock.WithConfig(ctx, sockCfg), e.code, cfg)
		if err == nil {
			return mod, bound, nil
		}
		lastErr = err
		if !hasAuto || !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
	}
	return nil, nil, lastErr
}

// Run pre-opens one TCP listener per named port on host, notifies onReady with
// the bound ports, and runs the guest server until ctx is cancelled or it exits.
func (e *Engine) Run(ctx context.Context, host string, ports map[string]int, onReady func(map[string]int) error) error {
	log.Printf("starting session %s", e.spec.Session)
	mod, bound, err := e.instantiate(ctx, host, ports)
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
