// Package local manages detached, per-session runners on Unix.
package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/runner"
)

type Target struct{ Root string }

func New() (Target, error) {
	root := os.Getenv("WISP_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Target{}, err
		}
		root = filepath.Join(home, ".wisp")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return Target{}, err
	}
	return Target{Root: filepath.Join(root, "sessions")}, nil
}

type state struct {
	Spec      app.Spec
	Revision  string
	BoundPort int
}

func (s state) addr() string { return "127.0.0.1:" + strconv.Itoa(s.BoundPort) }

func read(dir string) (state, error) {
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return state{}, err
	}
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return state{}, err
	}
	if s.Spec.Session != filepath.Base(dir) || len(s.Revision) != 16 {
		return state{}, errors.New("invalid session state")
	}
	if _, err := strconv.ParseUint(s.Revision, 16, 64); err != nil {
		return state{}, err
	}
	// Older sessions must still be readable for listing, replacement and cleanup.
	if err := app.Name(s.Spec.Session); err != nil {
		return state{}, err
	}
	return s, nil
}

func save(dir string, s state) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return write(filepath.Join(dir, "state.json"), data)
}

func write(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// A process owns the lock for its lifetime. No saved PID is ever signalled.
func lock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func active(dir string) (bool, error) {
	f, err := lock(filepath.Join(dir, "alive.lock"))
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, f.Close()
}

func stop(ctx context.Context, dir string) error {
	if err := os.Remove(filepath.Join(dir, "run")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		live, err := active(dir)
		if err != nil || !live {
			return err
		}
		if !time.Now().Before(deadline) {
			return errors.New("timed out stopping runner")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func start(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logs, err := os.OpenFile(filepath.Join(dir, "output.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer logs.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	defer func() {
		if w != nil {
			_ = w.Close()
		}
	}()
	if err = write(filepath.Join(dir, "run"), nil); err != nil {
		return err
	}
	cmd := exec.Command(exe, "__local", dir)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = logs, logs
	cmd.ExtraFiles = []*os.File{w}
	if err = cmd.Start(); err != nil {
		return err
	}
	_ = w.Close()
	w = nil
	if err = r.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil || line != "ready\n" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if msg := strings.TrimSpace(line); msg != "" {
			return fmt.Errorf("runner startup: %s", msg)
		}
		return fmt.Errorf("runner startup: %w (see %s/output.log)", err, dir)
	}
	return cmd.Process.Release()
}

// Serve runs in a detached child. The startup pipe is closed after binding.
func Serve(ctx context.Context, dir string) (err error) {
	pipe := os.NewFile(3, "ready")
	defer func() {
		if pipe != nil {
			if err != nil {
				fmt.Fprintln(pipe, err)
			}
			_ = pipe.Close()
		}
	}()
	f, err := lock(filepath.Join(dir, "alive.lock"))
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := read(dir)
	if err != nil {
		return err
	}
	if err = s.Spec.Validate(); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, s.Revision+".wasm"))
	if err != nil {
		return err
	}
	b := app.Bundle{Spec: s.Spec, Wasm: data}
	if b.Revision() != s.Revision {
		return errors.New("snapshot checksum mismatch")
	}
	engine, err := runner.Compile(ctx, b)
	if err != nil {
		return err
	}
	defer engine.Close()
	scratch, err := os.MkdirTemp(dir, "scratch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	dataDir := workspace(dir, s.Spec.Filesystem)
	if !s.Spec.Filesystem.Durable() {
		if err = os.RemoveAll(dataDir); err != nil {
			return err
		}
		defer os.RemoveAll(dataDir)
	}
	if err = engine.Mount(dataDir, scratch); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", s.addr())
	if err != nil {
		return err
	}
	defer ln.Close()
	if s.BoundPort == 0 {
		s.BoundPort = ln.Addr().(*net.TCPAddr).Port
		if err = save(dir, s); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(filepath.Join(dir, "run")); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	if _, err = fmt.Fprintln(pipe, "ready"); err != nil {
		return err
	}
	_ = pipe.Close()
	pipe = nil
	return engine.Run(ctx, ln)
}

func (t Target) Up(ctx context.Context, b app.Bundle) error {
	return t.change(ctx, b.Spec.Session, &b, false, false)
}

func (t Target) Restart(ctx context.Context, name string) error {
	return t.change(ctx, name, nil, true, false)
}

func (t Target) Down(ctx context.Context, name string) error {
	return t.change(ctx, name, nil, false, false)
}

// Serialize changes, keep the last module until a replacement has started,
// and restore the last session if binding or startup fails.
func (t Target) change(ctx context.Context, name string, b *app.Bundle, restart, destroy bool) error {
	if err := app.Name(name); err != nil {
		return err
	}
	if err := os.MkdirAll(t.Root, 0700); err != nil {
		return err
	}
	command, err := lock(filepath.Join(t.Root, "."+name+".lock"))
	if err != nil {
		return fmt.Errorf("locking %s: %w", name, err)
	}
	defer command.Close()
	dir := filepath.Join(t.Root, name)
	previous, err := read(dir)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if b == nil && !restart {
		if exists {
			if err = stop(ctx, dir); err != nil {
				return err
			}
			if err = os.RemoveAll(dir); err != nil {
				return err
			}
		}
		if destroy {
			return dropClaim(dir)
		}
		return nil
	}
	next := previous
	if b != nil {
		next = state{Spec: b.Spec, Revision: b.Revision(), BoundPort: b.Spec.Port}
		if b.Spec.Port == 0 && previous.Spec.Port == 0 {
			next.BoundPort = previous.BoundPort
		}
	} else if !exists {
		return fmt.Errorf("no local session %q", name)
	}
	if err = next.Spec.Validate(); err != nil {
		return err
	}
	if next.Spec.Filesystem.Durable() {
		if err = ensureClaim(dir, next.Spec); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	live, err := active(dir)
	if err != nil {
		return err
	}
	if !restart && previous.Revision == next.Revision && live {
		return nil
	}
	module := filepath.Join(dir, next.Revision+".wasm")
	if b != nil {
		if err = write(module, b.Wasm); err != nil {
			return err
		}
	}
	if err = stop(ctx, dir); err != nil {
		return err
	}
	path := filepath.Join(dir, "state.json")
	err = save(dir, next)
	if err == nil {
		err = start(dir)
	}
	if err != nil {
		if !exists {
			os.Remove(path)
			os.Remove(module)
			return err
		}
		if restore := save(dir, previous); restore != nil {
			return errors.Join(err, restore)
		}
		if live {
			return errors.Join(err, start(dir))
		}
		return err
	}
	if exists && previous.Revision != next.Revision {
		os.Remove(filepath.Join(dir, previous.Revision+".wasm"))
	}
	return nil
}

func (t Target) List(ctx context.Context) ([]app.Status, error) {
	items := []app.Status{}
	dirs, err := os.ReadDir(t.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(t.Root, d.Name())
		s, err := read(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		live, err := active(dir)
		if err != nil {
			return nil, err
		}
		item := app.Status{Session: s.Spec.Session, State: "stopped", Revision: s.Revision, Endpoint: "-"}
		if live {
			item.State = "ready"
			item.Endpoint = "http://" + s.addr()
		}
		items = append(items, item)
	}
	return items, nil
}

func (t Target) Logs(ctx context.Context, name string, n int, follow bool) error {
	args := []string{"-n", strconv.Itoa(n)}
	if follow {
		args = append(args, "-f")
	}
	cmd := exec.CommandContext(ctx, "tail", append(args, filepath.Join(t.Root, name, "output.log"))...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (t Target) Wait(ctx context.Context, name string) error {
	dir := filepath.Join(t.Root, name)
	_, err := read(dir)
	if err != nil {
		return err
	}
	live, err := active(dir)
	if err != nil {
		return err
	}
	if !live {
		return fmt.Errorf("%s is stopped, run wisp restart %s", name, name)
	}
	return nil
}
