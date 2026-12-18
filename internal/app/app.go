// Package app defines the portable workload manifest and target contract.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	MaxModule = 32 << 20
	ChunkSize = 768 << 10
	MaxPorts  = 16
)

type Spec struct {
	Session string            `json:"session" yaml:"session"`
	Module  string            `json:"module" yaml:"module"`
	Ports   map[string]int    `json:"ports,omitempty" yaml:"ports"`
	Env     map[string]string `json:"env,omitempty" yaml:"env"`
}

type Bundle struct {
	Spec Spec
	Wasm []byte
}

// Revision covers the deployed code and configuration.
func (b Bundle) Revision() string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode(b.Spec)
	h.Write(b.Wasm)
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

var (
	namePattern = regexp.MustCompile("^[a-z]([a-z0-9-]*[a-z0-9])?$")
	envPattern  = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
)

func Name(name string) error {
	if len(name) > 36 || !namePattern.MatchString(name) {
		return fmt.Errorf("invalid session %q (use 1–36 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit)", name)
	}
	return nil
}

func (s Spec) Validate() error {
	if err := Name(s.Session); err != nil {
		return err
	}
	if s.Module == "" {
		return errors.New("module path is required")
	}
	if len(s.Ports) > MaxPorts {
		return fmt.Errorf("at most %d ports are supported", MaxPorts)
	}
	seen := make(map[int]string, len(s.Ports))
	for name, p := range s.Ports {
		if len(name) > 15 || !namePattern.MatchString(name) {
			return fmt.Errorf("invalid port name %q (use 1–15 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit)", name)
		}
		if p < 1024 || p > 65535 {
			return fmt.Errorf("port %q (%d) must be between 1024 and 65535", name, p)
		}
		if other, dup := seen[p]; dup {
			return fmt.Errorf("ports %q and %q cannot share %d", other, name, p)
		}
		seen[p] = name
	}
	for k, v := range s.Env {
		if !envPattern.MatchString(k) || strings.ContainsRune(v, 0) || strings.HasPrefix(k, "WISP_") {
			return fmt.Errorf("invalid environment entry %q (WISP_ is reserved)", k)
		}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(data) > 64<<10 {
		return errors.New("configuration exceeds 64 KiB")
	}
	return nil
}

func ReadSpec(path string) (Spec, error) {
	f, err := os.Open(path)
	if err != nil {
		return Spec{}, err
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	var s Spec
	if err := d.Decode(&s); err != nil {
		return Spec{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Spec{}, errors.New("expected one YAML document")
	}
	if err := s.Validate(); err != nil {
		return Spec{}, err
	}
	return s, nil
}

func (s Spec) ModulePath(path string) string {
	if filepath.IsAbs(s.Module) {
		return s.Module
	}
	return filepath.Join(filepath.Dir(path), s.Module)
}

func Load(path string) (Bundle, error) {
	s, err := ReadSpec(path)
	if err != nil {
		return Bundle{}, err
	}
	f, err := os.Open(s.ModulePath(path))
	if err != nil {
		return Bundle{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxModule+1))
	if err != nil {
		return Bundle{}, err
	}
	if len(data) > MaxModule {
		return Bundle{}, errors.New("module exceeds 32 MiB")
	}
	return Bundle{Spec: s, Wasm: data}, nil
}

// PortEnvVar returns the WASI environment variable name for a named port's
// pre-opened listener file descriptor (e.g. "http" -> "WISP_PORT_HTTP_FD").
func PortEnvVar(name string) string {
	return "WISP_PORT_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_FD"
}

type Status struct {
	Session   string            `json:"session"`
	State     string            `json:"state"`
	Ports     map[string]int    `json:"ports,omitempty"`
	Endpoints map[string]string `json:"endpoints,omitempty"`
	Revision  string            `json:"revision"`
}

type Target interface {
	Up(context.Context, Bundle) error
	List(context.Context) ([]Status, error)
	Wait(context.Context, string) error
	Down(context.Context, string) error
	Destroy(context.Context, string) error
	Get(ctx context.Context, name, path string, out io.Writer) error
	Put(ctx context.Context, name, path string, in io.Reader, emptyOnly bool) error
	Logs(ctx context.Context, name string, tail int, follow bool) error
}
