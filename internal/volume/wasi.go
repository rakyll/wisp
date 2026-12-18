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
	for mask, bit := range map[x.Oflag]int{x.O_CREAT: os.O_CREATE, x.O_TRUNC: os.O_TRUNC, x.O_EXCL: os.O_EXCL, x.O_APPEND: os.O_APPEND, x.O_DIRECTORY: unix.O_DIRECTORY, x.O_SYNC: os.O_SYNC} {
		if flag&mask != 0 {
			flags |= bit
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
		if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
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

func (f *file) Write(p []byte) (n int, errno x.Errno) {
	errno = f.grow(-1, int64(len(p)), func() error { var err error; n, err = f.f.Write(p); return err })
	return
}
func (f *file) Pwrite(p []byte, off int64) (n int, errno x.Errno) {
	if off < 0 || f.appendMode {
		return 0, x.EINVAL
	}
	errno = f.grow(off, int64(len(p)), func() error { var err error; n, err = f.f.WriteAt(p, off); return err })
	return
}
func (f *file) Truncate(size int64) x.Errno {
	return f.grow(0, size, func() error { return f.f.Truncate(size) })
}
