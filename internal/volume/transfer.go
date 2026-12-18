package volume

import (
	"archive/tar"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Run is shared by the local CLI and the runner image's kubectl exec entry
// point. The wire format is a tar stream of directories and regular files.
func (v *Volume) Run(op, name string, in io.Reader, out io.Writer) error {
	name, err := clean(name)
	if err != nil {
		return err
	}
	return v.exclusive(func() error {
		switch op {
		case "du":
			size, _, err := v.usage()
			if err == nil {
				_, err = fmt.Fprintf(out, "%d / %d bytes\n", size, v.limit)
			}
			return err
		case "ls":
			entries, err := fs.ReadDir(v.root.FS(), name)
			if err != nil {
				return err
			}
			for _, e := range entries {
				suffix := ""
				if e.IsDir() {
					suffix = "/"
				}
				if _, err = fmt.Fprintln(out, e.Name()+suffix); err != nil {
					return err
				}
			}
			return nil
		case "cat":
			f, err := v.open(name, os.O_RDONLY)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(out, f)
			return err
		case "get":
			return pack(v.root, name, out)
		case "seed":
			entries, err := fs.ReadDir(v.root.FS(), ".")
			if err != nil {
				return err
			}
			if len(entries) != 0 {
				return errors.New("destination workspace is not empty")
			}
			return unpack(v.root, ".", in, v.reserve)
		case "put":
			return unpack(v.root, name, in, v.reserve)
		default:
			return fmt.Errorf("unknown file operation %q", op)
		}
	})
}

func PackLocal(src string, out io.Writer) error {
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer root.Close()
	return pack(root, filepath.Base(src), out)
}

func pack(root *os.Root, name string, out io.Writer) error {
	// WalkDir follows a symlink at its starting path. Reject the link
	// itself before traversal just as we reject nested links below.
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("cannot copy link %q", name)
	}
	tw := tar.NewWriter(out)
	err = fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("cannot copy links or special files: %q", p)
		}
		rel := p
		if p == name {
			rel = path.Base(name)
			if info.IsDir() {
				rel = "."
			}
		} else if name != "." {
			rel = strings.TrimPrefix(p, name+"/")
		}
		h := &tar.Header{Name: rel, Mode: 0600, Size: info.Size(), Typeflag: tar.TypeReg, ModTime: info.ModTime()}
		if info.IsDir() {
			h.Typeflag = tar.TypeDir
			h.Size = 0
			h.Mode = 0700
		}
		if err = tw.WriteHeader(h); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.CopyN(tw, f, info.Size())
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// The caller selects the host destination. Even a malformed remote stream
// cannot select a sibling of that destination, or install links.
func UnpackLocal(dest string, in io.Reader) error {
	dest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	dir, base := filepath.Dir(dest), filepath.Base(dest)
	if st, e := os.Lstat(dest); e == nil && st.IsDir() {
		dir, base = dest, "."
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return unpack(root, base, in, func(int64, bool) error { return nil })
}

type reservation func(int64, bool) error

func unpack(root *os.Root, dest string, in io.Reader, reserve reservation) error {
	tr := tar.NewReader(in)
	directory := false
	for i := 0; ; i++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) && i > 0 {
			return nil
		}
		if err != nil {
			return err
		}
		if !fs.ValidPath(h.Name) || strings.ContainsAny(h.Name, "\\\x00") || (h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg) {
			return fmt.Errorf("invalid archive entry %q", h.Name)
		}
		target := dest
		if i == 0 {
			directory = h.Typeflag == tar.TypeDir
			if directory && h.Name != "." || !directory && (h.Name == "." || path.Base(h.Name) != h.Name) {
				return errors.New("invalid archive root")
			}
			if !directory {
				if st, e := root.Lstat(dest); e == nil && st.IsDir() {
					target = path.Join(dest, h.Name)
				}
			}
		} else {
			if !directory || h.Name == "." {
				return errors.New("unexpected archive entry")
			}
			target = path.Join(dest, h.Name)
		}
		parent := path.Dir(target)
		if h.Typeflag == tar.TypeDir {
			parent = target
		}
		if err = mkdirs(root, parent, reserve); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if err = put(root, target, h.Size, tr, reserve); err != nil {
				return err
			}
		}
	}
}

func mkdirs(root *os.Root, name string, reserve reservation) error {
	dir := "."
	for part := range strings.SplitSeq(name, "/") {
		dir = path.Join(dir, part)
		st, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			if err = reserve(0, true); err != nil {
				return err
			}
			if err = root.Mkdir(dir, 0700); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if !st.IsDir() {
			return fmt.Errorf("%q is not a directory", dir)
		}
	}
	return nil
}

// Publish each complete file with one rename. Failed uploads preserve the
// previous contents, including when an advertised size exceeds the quota.
func put(root *os.Root, name string, size int64, r io.Reader, reserve reservation) error {
	var old int64
	st, err := root.Lstat(name)
	missing := errors.Is(err, fs.ErrNotExist)
	if !missing {
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("refusing to replace %q", name)
		}
		old = st.Size()
	}
	if err = reserve(size-old, missing); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(name), ".wisp-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = io.CopyN(f, r, size)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
