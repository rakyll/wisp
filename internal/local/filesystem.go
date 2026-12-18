package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/volume"
)

func workspace(dir string, f app.Filesystem) string {
	if !f.Durable() {
		return filepath.Join(dir, "workspace")
	}
	return filepath.Join(filepath.Dir(filepath.Dir(dir)), "volumes", filepath.Base(dir), "workspace")
}

func (t Target) Destroy(ctx context.Context, name string) error {
	return t.change(ctx, name, nil, false, true)
}

func (t Target) Files(ctx context.Context, name, op, p string, in io.Reader, out io.Writer) error {
	if err := app.Name(name); err != nil {
		return err
	}
	dir := filepath.Join(t.Root, name)
	s, err := read(dir)
	if err != nil {
		return err
	}
	live, err := active(dir)
	if err != nil {
		return err
	}
	if !live {
		return fmt.Errorf("session %s is stopped", name)
	}
	limit, err := s.Spec.Filesystem.Bytes()
	if err != nil {
		return err
	}
	v, err := volume.Open(workspace(dir, s.Spec.Filesystem), limit)
	if err != nil {
		return err
	}
	defer v.Close()
	return v.Run(op, p, in, out)
}

// Keep ownership metadata outside the guest's writable tree. A retained
// volume must match the requested storage settings, just like a bound PVC.
type claim struct {
	Session    string
	Size       string
	AccessMode string
}

func claimDir(dir string) string { return filepath.Dir(workspace(dir, app.Filesystem{})) }

func existingClaim(dir string) (claim, error) {
	base := claimDir(dir)
	info, err := os.Lstat(base)
	if err != nil {
		return claim{}, err
	}
	if !info.IsDir() {
		return claim{}, errors.New("invalid volume directory")
	}
	data, err := os.ReadFile(filepath.Join(base, "claim.json"))
	var c claim
	if err != nil || json.Unmarshal(data, &c) != nil || c.Session != filepath.Base(dir) {
		return claim{}, fmt.Errorf("unrecognized volume %q", base)
	}
	return c, nil
}

func ensureClaim(dir string, s app.Spec) error {
	want := claim{
		Session:    s.Session,
		Size:       s.Filesystem.Capacity(),
		AccessMode: s.Filesystem.Mode(),
	}
	got, err := existingClaim(dir)
	if err == nil {
		if got != want {
			return fmt.Errorf("session %s already has a different volume size or access mode", s.Session)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	base := claimDir(dir)
	if err = os.MkdirAll(filepath.Dir(base), 0700); err != nil {
		return err
	}
	if err = os.Mkdir(base, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(want)
	if err != nil {
		_ = os.Remove(base)
		return err
	}
	if err = write(filepath.Join(base, "claim.json"), data); err != nil {
		_ = os.Remove(base)
		return err
	}
	return nil
}

func dropClaim(dir string) error {
	if _, err := existingClaim(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.RemoveAll(claimDir(dir))
}
