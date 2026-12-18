package volume

import (
	"io"
	"io/fs"
	"os"
	"syscall"

	x "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/sys"
	"golang.org/x/sys/unix"
)

// Keep unsupported operations (particularly links) disabled. All path
// mutations go through os.Root, and descriptor writes go through grow.
type guestFS struct {
	x.UnimplementedFS
	v *Volume
}

func (v *Volume) WASI() x.FS { return &guestFS{v: v} }

var openFlags = [...]struct {
	mask x.Oflag
	bit  int
}{
	{mask: x.O_CREAT, bit: os.O_CREATE},
	{mask: x.O_TRUNC, bit: os.O_TRUNC},
	{mask: x.O_EXCL, bit: os.O_EXCL},
	{mask: x.O_APPEND, bit: os.O_APPEND},
	{mask: x.O_DIRECTORY, bit: unix.O_DIRECTORY},
	{mask: x.O_SYNC, bit: os.O_SYNC},
}

func (g *guestFS) OpenFile(name string, flag x.Oflag, _ fs.FileMode) (x.File, x.Errno) {
	name, err := clean(name)
	if err != nil {
		return nil, x.EPERM
	}
	var flags int
	switch flag & 3 {
	case x.O_WRONLY:
		flags = os.O_WRONLY
	case x.O_RDWR:
		flags = os.O_RDWR
	case x.O_RDONLY:
		if flag&x.O_TRUNC != 0 {
			return nil, x.EINVAL
		}
	default:
		return nil, x.EINVAL
	}
	for _, m := range openFlags {
		if flag&m.mask != 0 {
			flags |= m.bit
		}
	}
	opened := &opener{v: g.v, flags: flags}
	base, errno := (&sysfs.AdaptFS{FS: opened}).OpenFile(name, flag, 0)
	if errno != 0 {
		return nil, errno
	}
	return &file{File: base, f: opened.f, v: g.v, appendMode: flags&os.O_APPEND != 0}, 0
}

// AdaptFS implements WASI descriptor reads, seek and directory iteration.
// Supply the requested open flags through its fs.FS and wrap all writes.
type opener struct {
	v     *Volume
	flags int
	f     *os.File
}

func (o *opener) Open(name string) (fs.File, error) {
	f, err := o.v.open(name, o.flags)
	if err != nil {
		return nil, err
	}
	o.f = f
	return f, nil
}

func (g *guestFS) Stat(name string) (sys.Stat_t, x.Errno) {
	name, err := clean(name)
	if err != nil {
		return sys.Stat_t{}, x.EPERM
	}
	info, err := g.v.root.Lstat(name)
	if err != nil {
		return sys.Stat_t{}, x.UnwrapOSError(err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return sys.Stat_t{}, x.EPERM
	}
	return sys.NewStat_t(info), 0
}
func (g *guestFS) Lstat(name string) (sys.Stat_t, x.Errno) { return g.Stat(name) }

func (g *guestFS) Mkdir(name string, _ fs.FileMode) x.Errno {
	name, err := clean(name)
	if err != nil {
		return x.EPERM
	}
	return x.UnwrapOSError(g.v.mkdir(name))
}

func (g *guestFS) Rename(a, b string) x.Errno {
	a, err := clean(a)
	if err != nil || a == "." {
		return x.EPERM
	}
	b, err = clean(b)
	if err != nil || b == "." {
		return x.EPERM
	}
	return x.UnwrapOSError(g.v.exclusive(func() error { return g.v.root.Rename(a, b) }))
}

func (g *guestFS) remove(name string, dir bool) x.Errno {
	name, err := clean(name)
	if err != nil || name == "." {
		return x.EPERM
	}
	return x.UnwrapOSError(g.v.exclusive(func() error {
		info, err := g.v.root.Lstat(name)
		if err != nil {
			return err
		}
		if info.IsDir() != dir {
			if dir {
				return syscall.ENOTDIR
			}
			return syscall.EISDIR
		}
		return g.v.root.Remove(name)
	}))
}

func (g *guestFS) Rmdir(name string) x.Errno  { return g.remove(name, true) }
func (g *guestFS) Unlink(name string) x.Errno { return g.remove(name, false) }

type file struct {
	x.File
	f          *os.File
	v          *Volume
	appendMode bool
}

func (f *file) IsAppend() bool { return f.appendMode }

func (f *file) grow(offset, length int64, fn func() error) x.Errno {
	err := f.v.exclusive(func() error {
		st, e := f.f.Stat()
		if e != nil {
			return e
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !st.Mode().IsRegular() || !ok || stat.Nlink != 1 {
			return fs.ErrPermission
		}
		if offset == -1 {
			if f.appendMode {
				offset = st.Size()
			} else {
				offset, e = f.f.Seek(0, io.SeekCurrent)
				if e != nil {
					return e
				}
			}
		}
		if offset < 0 || length < 0 || offset > f.v.limit-length {
			return fs.ErrPermission
		}
		if e = f.v.reserve(offset+length-st.Size(), false); e != nil {
			return e
		}
		return fn()
	})
	return x.UnwrapOSError(err)
}

func (f *file) Write(p []byte) (int, x.Errno) {
	var n int
	errno := f.grow(-1, int64(len(p)), func() error {
		var err error
		n, err = f.f.Write(p)
		return err
	})
	return n, errno
}

func (f *file) Pwrite(p []byte, off int64) (int, x.Errno) {
	if off < 0 || f.appendMode {
		return 0, x.EINVAL
	}
	var n int
	errno := f.grow(off, int64(len(p)), func() error {
		var err error
		n, err = f.f.WriteAt(p, off)
		return err
	})
	return n, errno
}

func (f *file) Truncate(size int64) x.Errno {
	return f.grow(0, size, func() error { return f.f.Truncate(size) })
}
