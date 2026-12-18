package runner

import (
	"os"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental/sysfs"

	"github.com/rakyll/wisp/internal/volume"
)

// Mount once per runner. Each fresh guest gets its own descriptor table
// backed by the same session roots. Offline compilation never touches them.
func (e *Engine) Mount(workspace, scratch string) error {
	limit, err := e.spec.Filesystem.Bytes()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(workspace, 0700); err != nil {
		return err
	}
	work, err := volume.Open(workspace, limit)
	if err != nil {
		return err
	}
	tmp, err := volume.Open(scratch, volume.ScratchLimit)
	if err != nil {
		work.Close()
		return err
	}
	e.unmount = func() {
		tmp.Close()
		work.Close()
	}
	cfg := wazero.NewFSConfig().(sysfs.FSConfig).WithSysFSMount(work.WASI(), "/workspace")
	e.fs = cfg.(sysfs.FSConfig).WithSysFSMount(tmp.WASI(), "/tmp")
	e.preopens = 2
	return nil
}
