package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/rakyll/wisp/internal/app"
)

// Watch the build output so guests can use any compiler or build tool.
// Never apply a rename implicitly or tear down a working revision on a
// transient compile failure.
func (o *options) watch(ctx context.Context, interval time.Duration, apply func(app.Bundle) error) error {
	s, err := app.ReadSpec(o.file)
	if err != nil {
		return err
	}
	name := s.Session
	if o.override != "" {
		name = o.override
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var last [2]stamp
	var lastError string
	for first := true; ; first = false {
		current := [2]stamp{stat(o.file), stat(s.ModulePath(o.file))}
		if first || current != last {
			last = current
			if spec, e := app.ReadSpec(o.file); e == nil {
				s = spec
				last[1] = stat(s.ModulePath(o.file))
			}
			b, err := o.bundle(ctx)
			if err == nil && b.Spec.Session != name {
				return fmt.Errorf("session renamed from %s to %s, rerun up to deploy it", name, b.Spec.Session)
			}
			if err == nil {
				err = apply(b)
			}
			if err != nil {
				if first {
					return err
				}
				if err.Error() != lastError {
					fmt.Fprintln(os.Stderr, "wisp:", err)
				}
				lastError = err.Error()
			} else {
				lastError = ""
				fmt.Fprintf(os.Stderr, "Watching %s and %s (Ctrl-C to stop watching)\n", o.file, s.ModulePath(o.file))
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type stamp struct {
	mtime time.Time
	size  int64
}

func stat(path string) stamp {
	info, err := os.Stat(path)
	if err != nil {
		return stamp{}
	}
	return stamp{mtime: info.ModTime(), size: info.Size()}
}
