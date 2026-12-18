package volume

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	x "github.com/tetratelabs/wazero/experimental/sys"
)

func testVolume(t *testing.T, dir string, limit int64) *Volume {
	t.Helper()
	v, err := Open(dir, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	return v
}

func TestGuestPaths(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "private"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	v := testVolume(t, dir, 128)
	g := v.WASI()
	for _, p := range []string{"/etc/passwd", "../private", "other/private", "sub/../../private"} {
		if f, e := g.OpenFile(p, x.O_RDONLY, 0); e == 0 {
			f.Close()
			t.Fatalf("read %q", p)
		}
		if f, e := g.OpenFile(p, x.O_WRONLY|x.O_TRUNC, 0); e == 0 {
			f.Close()
			t.Fatalf("wrote %q", p)
		}
		if err := v.Run("cat", p, nil, io.Discard); err == nil {
			t.Fatalf("cli read %q", p)
		}
	}
	if g.Symlink("../private", "escape") == 0 || g.Link("other/private", "escape") == 0 {
		t.Fatal("created link")
	}
	data, err := os.ReadFile(filepath.Join(outside, "private"))
	if err != nil || string(data) != "secret" {
		t.Fatal("changed outside file")
	}
}

func TestGuestQuota(t *testing.T) {
	v := testVolume(t, t.TempDir(), 8)
	g := v.WASI()
	f, errno := g.OpenFile("x", x.O_CREAT|x.O_RDWR, 0600)
	if errno != 0 {
		t.Fatal(errno)
	}
	defer f.Close()
	if n, e := f.Write([]byte("abcd")); n != 4 || e != 0 {
		t.Fatal(n, e)
	}
	if _, e := f.Pwrite([]byte("a"), 8); e == 0 {
		t.Fatal("sparse extension exceeded quota")
	}
	if e := f.Truncate(9); e == 0 {
		t.Fatal("truncate exceeded quota")
	}
	if _, e := f.Write([]byte("efgh")); e != 0 {
		t.Fatal(e)
	}
	if _, e := f.Write([]byte("i")); e == 0 {
		t.Fatal("write exceeded quota")
	}
	if _, e := f.Pwrite([]byte("AB"), 0); e != 0 {
		t.Fatal(e)
	}
	if e := g.Rename("x", "y"); e != 0 {
		t.Fatal(e)
	}
	if e := g.Unlink("y"); e != 0 {
		t.Fatal(e)
	}
	if e := f.Truncate(2); e == 0 {
		t.Fatal("wrote unlinked file")
	}
}

func TestConcurrentQuota(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 8 {
		v := testVolume(t, dir, 10)
		wg.Go(func() {
			f, errno := v.WASI().OpenFile(fmt.Sprint(i), x.O_CREAT|x.O_WRONLY, 0600)
			if errno != 0 {
				t.Error(errno)
				return
			}
			defer f.Close()
			_, _ = f.Write([]byte("012345"))
		})
	}
	wg.Wait()
	n, _, err := testVolume(t, dir, 10).usage()
	if err != nil || n != 6 {
		t.Fatal(n, err)
	}
}

func archive(t *testing.T, name, data string, typ byte) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func TestTransfers(t *testing.T) {
	dir := t.TempDir()
	v := testVolume(t, dir, 8)
	for _, name := range []string{"../escape", "/absolute", "bad/../path"} {
		if err := v.Run("put", ".", archive(t, name, "ab", tar.TypeReg), nil); err == nil {
			t.Fatal(name)
		}
	}
	if err := v.Run("put", ".", archive(t, "link", "", tar.TypeSymlink), nil); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := v.Run("put", ".", archive(t, "x", "1234", tar.TypeReg), nil); err != nil {
		t.Fatal(err)
	}
	if err := v.Run("put", "x", archive(t, "second", "123456789", tar.TypeReg), nil); err == nil {
		t.Fatal("accepted oversize replacement")
	}
	if err := v.Run("put", ".", archive(t, "new", "12345", tar.TypeReg), nil); err == nil {
		t.Fatal("accepted oversize total")
	}
	var buf bytes.Buffer
	if err := v.Run("cat", "x", nil, &buf); err != nil || buf.String() != "1234" {
		t.Fatal(buf.String(), err)
	}
}

func TestLinkAtCopyRoot(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	if err := PackLocal(link, io.Discard); err == nil {
		t.Fatal("followed source link")
	}
	if err := os.Link(src, filepath.Join(dir, "hard")); err != nil {
		t.Fatal(err)
	}
	v := testVolume(t, dir, 1024)
	if f, errno := v.WASI().OpenFile("hard", x.O_TRUNC|x.O_WRONLY, 0600); errno == 0 {
		f.Close()
		t.Fatal("opened hard link")
	}
}
