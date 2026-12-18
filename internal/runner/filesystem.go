package runner

import (
	"os"
	"testing/fstest"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"wasm-kube/internal/volume"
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
	e.unmount = func() { tmp.Close(); work.Close() }
	assets := fstest.MapFS{}
	for name, text := range e.spec.Filesystem.Assets {
		assets[name] = &fstest.MapFile{Data: []byte(text), Mode: 0444}
	}
	cfg := wazero.NewFSConfig().(sysfs.FSConfig).WithSysFSMount(work.WASI(), "/workspace")
	cfg = cfg.(sysfs.FSConfig).WithSysFSMount(tmp.WASI(), "/tmp")
	e.fs = cfg.(sysfs.FSConfig).WithSysFSMount(&sysfs.ReadFS{FS: &sysfs.AdaptFS{FS: assets}}, "/assets")
	return nil
}
