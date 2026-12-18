// Package volume confines guest and operator file operations to a single
// session directory. It never resolves guest paths against the process CWD.
package volume

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const ScratchLimit = 64 << 20
const maxEntries = 16384

type Volume struct {
	root  *os.Root
	limit int64
	mu    sync.Mutex
	lock  *os.File
}

func Open(dir string, limit int64) (*Volume, error) {
	if limit <= 0 {
		return nil, errors.New("invalid volume quota")
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, errors.New("volume root must be a directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	lock, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	return &Volume{root: root, limit: limit, lock: lock}, nil
}

func (v *Volume) Close() {
	_ = v.lock.Close()
	_ = v.root.Close()
}

// Guests and kubectl exec run in different processes. Serialize mutations
// against the directory inode, keeping the lock outside the guest namespace.
func (v *Volume) exclusive(fn func() error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	fd := int(v.lock.Fd())
	for {
		err := unix.Flock(fd, unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			if err != nil {
				return err
			}
			break
		}
	}
	defer func() { _ = unix.Flock(fd, unix.LOCK_UN) }()
	return fn()
}

func clean(name string) (string, error) {
	if name == "" {
		return ".", nil
	}
	if strings.ContainsAny(name, "\\\x00") || path.IsAbs(name) {
		return "", fs.ErrPermission
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == ".." {
			return "", fs.ErrPermission
		}
	}
	return path.Clean(name), nil
}

func (v *Volume) usage() (int64, int, error) {
	var size int64
	var entries int
	err := fs.WalkDir(v.root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		entries++
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported file %q", name)
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if st.Size() > v.limit-size {
			return errors.New("workspace exceeds quota")
		}
		size += st.Size()
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return size, entries, nil
}

// Check logical file length, including sparse extensions. Host filesystem
// allocation and metadata are additionally constrained by the PVC on Kubernetes.
func (v *Volume) reserve(growth int64, create bool) error {
	if growth <= 0 && !create {
		return nil
	}
	used, count, err := v.usage()
	if err != nil {
		return err
	}
	if growth > v.limit-used || (create && count >= maxEntries) {
		return fmt.Errorf("workspace quota exceeded (%d bytes, %d entries)", v.limit, maxEntries)
	}
	return nil
}

func (v *Volume) mkdir(name string) error {
	return v.exclusive(func() error {
		if err := v.reserve(0, true); err != nil {
			return err
		}
		return v.root.Mkdir(name, 0700)
	})
}

func (v *Volume) open(name string, flags int) (*os.File, error) {
	var f *os.File
	run := func() error {
		st, err := v.root.Lstat(name)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) || flags&os.O_CREATE == 0 {
				return err
			}
			if err = v.reserve(0, true); err != nil {
				return err
			}
		} else if !st.IsDir() {
			stat, ok := st.Sys().(*syscall.Stat_t)
			if !st.Mode().IsRegular() || !ok || stat.Nlink != 1 {
				return fs.ErrPermission
			}
		}
		f, err = v.root.OpenFile(name, flags|unix.O_NOFOLLOW, 0600)
		return err
	}
	var err error
	if flags&(os.O_CREATE|os.O_TRUNC) != 0 {
		err = v.exclusive(run)
	} else {
		err = run()
	}
	return f, err
}
