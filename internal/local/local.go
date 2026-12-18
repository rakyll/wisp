// Package local manages detached, per-session runners on Unix.
package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	Spec       app.Spec
	Revision   string
	BoundPorts map[string]int
}

func (s state) endpoints() map[string]string {
	out := make(map[string]string, len(s.BoundPorts))
	for name, p := range s.BoundPorts {
		out[name] = "http://127.0.0.1:" + strconv.Itoa(p)
	}
	return out
}

func volumeDir(sessionDir string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(sessionDir)), "volumes", filepath.Base(sessionDir))
}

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
	return writeFileAtomic(filepath.Join(dir, "state.json"), data)
}

func writeFileAtomic(path string, data []byte) error {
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

func lock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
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
		_ = f.Close()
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
	if f, err := os.OpenFile(filepath.Join(dir, "stop"), os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
		_, _ = f.Write([]byte{1})
		_ = f.Close()
	}
	if err := os.Remove(filepath.Join(dir, "run")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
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
	logs, err := os.OpenFile(filepath.Join(dir, "output.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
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
	if err = engine.Mount(filepath.Join(volumeDir(dir), "workspace"), scratch); err != nil {
		return err
	}
	stopPath := filepath.Join(dir, "stop")
	_ = os.Remove(stopPath)
	if err = unix.Mkfifo(stopPath, 0o600); err != nil {
		return err
	}
	defer os.Remove(stopPath)
	stopFIFO, err := os.OpenFile(stopPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer stopFIFO.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	unblock := context.AfterFunc(ctx, func() {
		_, _ = stopFIFO.Write([]byte{0})
	})
	defer unblock()
	go func() {
		var buf [1]byte
		_, _ = stopFIFO.Read(buf[:])
		cancel()
	}()
	return engine.Run(ctx, "127.0.0.1", s.BoundPorts, func(ports map[string]int) error {
		if !maps.Equal(s.BoundPorts, ports) {
			s.BoundPorts = ports
			if err := save(dir, s); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(pipe, "ready"); err != nil {
			return err
		}
		_ = pipe.Close()
		pipe = nil
		return nil
	})
}

func (t Target) Up(ctx context.Context, b app.Bundle) error {
	name := b.Spec.Session
	if err := b.Spec.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(t.Root, 0o700); err != nil {
		return err
	}
	cmdLock, err := lock(filepath.Join(t.Root, "."+name+".lock"))
	if err != nil {
		return fmt.Errorf("locking %s: %w", name, err)
	}
	defer cmdLock.Close()

	dir := filepath.Join(t.Root, name)
	previous, err := read(dir)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &syntaxErr) && !errors.As(err, &typeErr) {
			return err
		}
	}
	next := state{Spec: b.Spec, Revision: b.Revision(), BoundPorts: maps.Clone(b.Spec.Ports)}
	if len(b.Spec.Ports) == 0 && len(previous.Spec.Ports) == 0 && previous.BoundPorts["http"] != 0 {
		next.BoundPorts = map[string]int{"http": previous.BoundPorts["http"]}
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	live, err := active(dir)
	if err != nil {
		return err
	}
	if previous.Revision == next.Revision && live {
		return nil
	}
	module := filepath.Join(dir, next.Revision+".wasm")
	if err = writeFileAtomic(module, b.Wasm); err != nil {
		return err
	}
	if err = stop(ctx, dir); err != nil {
		return err
	}
	err = save(dir, next)
	if err == nil {
		err = start(dir)
	}
	if err != nil {
		if !exists {
			_ = os.Remove(filepath.Join(dir, "state.json"))
			_ = os.Remove(module)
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
		_ = os.Remove(filepath.Join(dir, previous.Revision+".wasm"))
	}
	return nil
}

func (t Target) Down(ctx context.Context, name string) error {
	return t.remove(ctx, name, false)
}

func (t Target) Destroy(ctx context.Context, name string) error {
	return t.remove(ctx, name, true)
}

func (t Target) remove(ctx context.Context, name string, purge bool) error {
	if err := app.Name(name); err != nil {
		return err
	}
	if err := os.MkdirAll(t.Root, 0o700); err != nil {
		return err
	}
	cmdLock, err := lock(filepath.Join(t.Root, "."+name+".lock"))
	if err != nil {
		return fmt.Errorf("locking %s: %w", name, err)
	}
	defer cmdLock.Close()

	dir := filepath.Join(t.Root, name)
	if _, err := os.Stat(dir); err == nil {
		if err = stop(ctx, dir); err != nil {
			return err
		}
		if err = os.RemoveAll(dir); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if purge {
		return os.RemoveAll(volumeDir(dir))
	}
	return nil
}

func (t Target) Get(_ context.Context, name, p string, out io.Writer) error {
	if err := app.Name(name); err != nil {
		return err
	}
	ws := filepath.Join(volumeDir(filepath.Join(t.Root, name)), "workspace")
	if _, err := os.Stat(ws); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no workspace for session %q", name)
	} else if err != nil {
		return err
	}
	return app.Pack(ws, p, out)
}

func (t Target) Put(_ context.Context, name, p string, in io.Reader, emptyOnly bool) error {
	if err := app.Name(name); err != nil {
		return err
	}
	ws := filepath.Join(volumeDir(filepath.Join(t.Root, name)), "workspace")
	return app.Unpack(ws, p, in, emptyOnly)
}

func (t Target) List(_ context.Context) ([]app.Status, error) {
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
		live, liveErr := active(dir)
		if liveErr != nil {
			return nil, liveErr
		}
		if err != nil {
			if app.Name(d.Name()) != nil {
				continue
			}
			st := "stopped"
			if live {
				st = "ready"
			}
			items = append(items, app.Status{Session: d.Name(), State: st, Revision: "-"})
			continue
		}
		item := app.Status{Session: s.Spec.Session, State: "stopped", Revision: s.Revision}
		if live {
			item.State = "ready"
			item.Ports = maps.Clone(s.BoundPorts)
			item.Endpoints = s.endpoints()
		}
		items = append(items, item)
	}
	return items, nil
}

func (t Target) Logs(ctx context.Context, name string, n int, follow bool) error {
	if err := app.Name(name); err != nil {
		return err
	}
	args := []string{"-n", strconv.Itoa(n)}
	if follow {
		args = append(args, "-f")
	}
	cmd := exec.CommandContext(ctx, "tail", append(args, filepath.Join(t.Root, name, "output.log"))...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (t Target) Wait(_ context.Context, name string) error {
	if err := app.Name(name); err != nil {
		return err
	}
	dir := filepath.Join(t.Root, name)
	if _, err := read(dir); err != nil {
		return err
	}
	live, err := active(dir)
	if err != nil {
		return err
	}
	if !live {
		return fmt.Errorf("%s is stopped, run wisp up %s", name, name)
	}
	return nil
}
