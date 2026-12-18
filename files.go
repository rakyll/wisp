package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/volume"
)

func remote(arg string) (string, string, error) {
	session, p, ok := strings.Cut(arg, ":")
	if !ok || (p != "/workspace" && !strings.HasPrefix(p, "/workspace/")) {
		return "", "", fmt.Errorf("expected SESSION:/workspace/path, got %q", arg)
	}
	if err := app.Name(session); err != nil {
		return "", "", err
	}
	name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(p, "/workspace"), "/"), "/")
	if name == "" {
		name = "."
	}
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
		return "", "", fmt.Errorf("invalid workspace path %q", p)
	}
	return session, name, nil
}

func (o *options) fileCommands(root *cobra.Command) {
	add := func(use, desc string, n int, fn func(context.Context, app.Target, []string) error) {
		root.AddCommand(&cobra.Command{
			Use:   use,
			Short: desc,
			Args:  cobra.ExactArgs(n),
			RunE: func(cmd *cobra.Command, args []string) error {
				t, err := o.backend()
				if err != nil {
					return err
				}
				return fn(cmd.Context(), t, args)
			},
		})
	}
	for _, cmd := range []struct{ op, desc string }{
		{op: "ls", desc: "List workspace files"},
		{op: "cat", desc: "Print a workspace file"},
	} {
		add(cmd.op+" SESSION:/workspace/path", cmd.desc, 1, func(ctx context.Context, t app.Target, a []string) error {
			session, p, err := remote(a[0])
			if err != nil {
				return err
			}
			return t.Files(ctx, session, cmd.op, p, nil, os.Stdout)
		})
	}
	add("du SESSION", "Show workspace usage and quota", 1, func(ctx context.Context, t app.Target, a []string) error {
		if err := app.Name(a[0]); err != nil {
			return err
		}
		return t.Files(ctx, a[0], "du", ".", nil, os.Stdout)
	})
	add("cp SOURCE DEST", "Copy files or directory contents between this machine and SESSION:/workspace", 2, copyFiles)
	add("clone SOURCE DEST", "Copy a running session's workspace into another empty session", 2, func(ctx context.Context, t app.Target, a []string) error {
		if err := app.Name(a[0]); err != nil {
			return err
		}
		if err := app.Name(a[1]); err != nil {
			return err
		}
		if a[0] == a[1] {
			return errors.New("choose a different destination session")
		}
		// Complete the snapshot before locking the destination so simultaneous
		// copies in opposite directions cannot deadlock.
		tmp, err := os.CreateTemp("", "wisp-clone-*.tar")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		if err = t.Files(ctx, a[0], "get", ".", nil, tmp); err != nil {
			return err
		}
		if _, err = tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return t.Files(ctx, a[1], "seed", ".", tmp, io.Discard)
	})
	add("restore ARCHIVE SESSION", "Restore a snapshot into an empty running session", 2, func(ctx context.Context, t app.Target, a []string) error {
		if err := app.Name(a[1]); err != nil {
			return err
		}
		f, err := os.Open(a[0])
		if err != nil {
			return err
		}
		defer f.Close()
		return t.Files(ctx, a[1], "seed", ".", f, io.Discard)
	})
	add("snapshot SESSION", "Save a workspace to SESSION.tar", 1, func(ctx context.Context, t app.Target, a []string) error {
		if err := app.Name(a[0]); err != nil {
			return err
		}
		dest := a[0] + ".tar"
		f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		err = t.Files(ctx, a[0], "get", ".", nil, f)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(dest)
			return err
		}
		fmt.Println(dest)
		return nil
	})
}

func copyFiles(ctx context.Context, t app.Target, a []string) error {
	src, dest := a[0], a[1]
	upload := strings.Contains(dest, ":")
	if upload == strings.Contains(src, ":") {
		return errors.New("specify one local path and one SESSION:/workspace/path")
	}
	local, ref := dest, src
	if upload {
		local, ref = src, dest
	}
	session, p, err := remote(ref)
	if err != nil {
		return err
	}
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var err error
		if upload {
			err = volume.PackLocal(local, w)
		} else {
			err = t.Files(ctx, session, "get", p, nil, w)
		}
		w.CloseWithError(err)
		done <- err
	}()
	if upload {
		err = t.Files(ctx, session, "put", p, r, io.Discard)
	} else {
		err = volume.UnpackLocal(local, r)
	}
	r.CloseWithError(err)
	sourceErr := <-done
	if err != nil {
		return err
	}
	return sourceErr
}
