package kube

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/volume"
)

func (t Target) Destroy(ctx context.Context, name string) error {
	claim, err := t.owned(ctx, name, "pvc")
	if err != nil {
		return err
	}
	if err = t.Down(ctx, name); err != nil {
		return err
	}
	if claim != nil {
		_, err = t.run(ctx, nil, "delete", "pvc", "-l", selector(name), "--field-selector=metadata.name="+resource(name), "--ignore-not-found")
	}
	return err
}

func (t Target) Files(ctx context.Context, name, op, p string, in io.Reader, out io.Writer) error {
	if _, err := t.current(ctx, name); err != nil {
		return err
	}
	args := []string{"exec", "pod/" + resource(name), "-c", "runner"}
	if in != nil {
		args = append(args, "-i")
	}
	args = append(args, "--", "/wisp", "__files", op, p)
	cmd := t.command(ctx, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, os.Stderr
	return cmd.Run()
}

// File operations run inside the existing Pod. The scratch image needs
// neither a shell nor a tar executable and no file API listens on the network.
func PodFiles(op, name string) error {
	data, err := os.ReadFile(filepath.Join(mount, "spec.json"))
	if err != nil {
		return err
	}
	var spec app.Spec
	if err = json.Unmarshal(data, &spec); err != nil {
		return err
	}
	limit, err := spec.Filesystem.Bytes()
	if err != nil {
		return err
	}
	v, err := volume.Open("/data/workspace", limit)
	if err != nil {
		return err
	}
	defer v.Close()
	return v.Run(op, name, os.Stdin, os.Stdout)
}
