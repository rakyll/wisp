package app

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

type writerOnly struct{ io.Writer }

func copyN(dst io.Writer, src io.Reader, n int64, buf []byte) error {
	if n == 0 {
		return nil
	}
	written, err := io.CopyBuffer(writerOnly{dst}, io.LimitReader(src, n), buf)
	if err != nil {
		return err
	}
	if written != n {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func cleanWorkspacePath(name string) (string, error) {
	if name == "" || name == "." {
		return ".", nil
	}
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
		return "", fmt.Errorf("invalid path %q", name)
	}
	return name, nil
}

// Pack writes a regular file or directory tree under dir as a tar archive.
func Pack(dir, name string, out io.Writer) error {
	name, err := cleanWorkspacePath(name)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return packRoot(root, name, out)
}

// PackLocal packs a local file or directory as a tar archive.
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
	return packRoot(root, filepath.Base(src), out)
}

func packRoot(root *os.Root, name string, out io.Writer) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("cannot copy link %q", name)
	}
	tw := tar.NewWriter(out)
	buf := make([]byte, 64<<10)
	err = fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("cannot copy link or special file %q", p)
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
		h := &tar.Header{
			Name:     rel,
			Mode:     0o600,
			Size:     info.Size(),
			Typeflag: tar.TypeReg,
			ModTime:  info.ModTime(),
		}
		if info.IsDir() {
			h.Typeflag = tar.TypeDir
			h.Size = 0
			h.Mode = 0o700
		}
		if err := tw.WriteHeader(h); err != nil {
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
		return copyN(tw, f, info.Size(), buf)
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// Unpack extracts a tar archive into dest under dir. When emptyOnly is true,
// dir must be empty before extraction.
func Unpack(dir, dest string, in io.Reader, emptyOnly bool) error {
	dest, err := cleanWorkspacePath(dest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if emptyOnly {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return errors.New("destination workspace is not empty")
		}
	}
	return unpackRoot(root, dest, in, emptyOnly)
}

// UnpackLocal extracts a tar archive into a local file or directory path.
func UnpackLocal(dest string, in io.Reader) error {
	dest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	dir, base := filepath.Dir(dest), filepath.Base(dest)
	if st, err := os.Lstat(dest); err == nil && st.IsDir() {
		dir, base = dest, "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return unpackRoot(root, base, in, false)
}

func unpackRoot(root *os.Root, dest string, in io.Reader, direct bool) error {
	tr := tar.NewReader(in)
	buf := make([]byte, 64<<10)
	seenDirs := map[string]struct{}{".": {}}
	ensureDir := func(dir string) error {
		if _, ok := seenDirs[dir]; ok {
			return nil
		}
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		seenDirs[dir] = struct{}{}
		return nil
	}

	directory := false
	for i := 0; ; i++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if i == 0 {
				return errors.New("empty archive")
			}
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
				if st, err := root.Lstat(dest); err == nil && st.IsDir() {
					target = path.Join(dest, h.Name)
				}
			}
		} else {
			if !directory || h.Name == "." {
				return errors.New("unexpected archive entry")
			}
			target = path.Join(dest, h.Name)
		}
		if h.Typeflag == tar.TypeDir {
			if err := ensureDir(target); err != nil {
				return err
			}
			continue
		}
		if err := ensureDir(path.Dir(target)); err != nil {
			return err
		}
		if direct {
			err = writeRootFileDirect(root, target, h.Size, tr, buf)
		} else {
			err = writeRootFileAtomic(root, target, h.Size, tr, buf)
		}
		if err != nil {
			return err
		}
	}
}

func writeRootFileDirect(root *os.Root, name string, size int64, r io.Reader, buf []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = copyN(f, r, size, buf)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func writeRootFileAtomic(root *os.Root, name string, size int64, r io.Reader, buf []byte) error {
	if st, err := root.Lstat(name); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace %q", name)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp := path.Join(path.Dir(name), ".wisp-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	err = copyN(f, r, size, buf)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
