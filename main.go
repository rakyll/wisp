// Command wisp runs isolated WASI HTTP server sessions locally or on Kubernetes.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/kube"
	"github.com/rakyll/wisp/internal/local"
	"github.com/rakyll/wisp/internal/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := execute(ctx, os.Args[1:]); err != nil {
		if ctx.Err() != nil {
			os.Exit(130)
		}
		fmt.Fprintln(os.Stderr, "wisp:", err)
		os.Exit(1)
	}
}

func execute(ctx context.Context, args []string) error {
	if len(args) == 3 && args[0] == "__copy" {
		return kube.PodCopy(args[1], args[2])
	}
	if len(args) == 2 && args[0] == "__local" {
		return local.Serve(ctx, args[1])
	}
	if len(args) == 3 && args[0] == "__pod" {
		return kube.Serve(ctx, args[1], args[2])
	}
	root := cli()
	root.SetArgs(args)
	return root.ExecuteContext(ctx)
}

type options struct {
	file, target string
	k            kube.Target
}

func env(key, fallback string) string {
	if s := os.Getenv(key); s != "" {
		return s
	}
	return fallback
}

func (o *options) backend() (app.Target, error) {
	switch o.target {
	case "local":
		return local.New()
	case "kube":
		if o.k.Namespace == "" {
			return nil, errors.New("namespace is required")
		}
		return o.k, nil
	default:
		return nil, fmt.Errorf("unknown target %q (choose local or kube)", o.target)
	}
}

func (o *options) sessionName(args []string) (string, error) {
	if len(args) > 0 {
		if err := app.Name(args[0]); err != nil {
			return "", err
		}
		return args[0], nil
	}
	s, err := app.ReadSpec(o.file)
	if err != nil {
		return "", fmt.Errorf("pass a session name or use a manifest: %w", err)
	}
	return s.Session, nil
}

func (o *options) bundle(ctx context.Context, override string) (app.Bundle, error) {
	b, err := app.Load(o.file)
	if err != nil {
		return app.Bundle{}, err
	}
	if override != "" {
		if err := app.Name(override); err != nil {
			return app.Bundle{}, err
		}
		b.Spec.Session = override
	}
	e, err := runner.Compile(ctx, b)
	if err != nil {
		return app.Bundle{}, err
	}
	e.Close()
	return b, nil
}

func cli() *cobra.Command {
	o := &options{}
	root := &cobra.Command{
		Use:   "wisp",
		Short: "Run isolated WASI HTTP servers locally or on Kubernetes",
		Example: `  wisp up -F examples/echo/wisp.yaml
  wisp ps
  wisp logs echo -f
  wisp down echo`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	flags := root.PersistentFlags()
	flags.StringVarP(&o.file, "file", "F", "wisp.yaml", "session manifest")
	flags.StringVarP(&o.target, "target", "t", env("WISP_TARGET", "local"), "local or kube (WISP_TARGET)")
	flags.StringVarP(&o.k.Namespace, "namespace", "n", env("WISP_NAMESPACE", "default"), "Kubernetes namespace (WISP_NAMESPACE)")
	flags.StringVar(&o.k.Context, "context", os.Getenv("WISP_CONTEXT"), "kubectl context (WISP_CONTEXT)")
	flags.StringVar(&o.k.Image, "image", os.Getenv("WISP_IMAGE"), "runner image for kube (WISP_IMAGE)")

	root.AddCommand(&cobra.Command{
		Use:   "validate [SESSION]",
		Short: "Validate the manifest and compile the module offline",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var override string
			if len(args) == 1 {
				override = args[0]
			}
			b, err := o.bundle(cmd.Context(), override)
			if err != nil {
				return err
			}
			fmt.Printf("%s  %d bytes  %s\n", b.Spec.Session, len(b.Wasm), b.Revision())
			return nil
		},
	})

	var wait bool
	up := &cobra.Command{
		Use:   "up [SESSION]",
		Short: "Start or update a session from the manifest",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			var override string
			if len(args) == 1 {
				override = args[0]
			}
			b, err := o.bundle(cmd.Context(), override)
			if err != nil {
				return err
			}
			if err := t.Up(cmd.Context(), b); err != nil {
				return err
			}
			fmt.Printf("%s/%s applied  %s\n", o.target, b.Spec.Session, b.Revision())
			if wait {
				return waitReady(cmd.Context(), t, b.Spec.Session)
			}
			return nil
		},
	}
	up.Flags().BoolVar(&wait, "wait", false, "wait up to 2 minutes for readiness")
	root.AddCommand(up)

	root.AddCommand(&cobra.Command{
		Use:   "wait [SESSION]",
		Short: "Wait up to 2 minutes for readiness",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			name, err := o.sessionName(args)
			if err != nil {
				return err
			}
			return waitReady(cmd.Context(), t, name)
		},
	})

	var format string
	ps := &cobra.Command{
		Use:     "ps",
		Aliases: []string{"list"},
		Short:   "List sessions and endpoints",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			items, err := t.List(cmd.Context())
			if err != nil {
				return err
			}
			slices.SortFunc(items, func(a, b app.Status) int {
				return cmp.Compare(a.Session, b.Session)
			})
			if format == "json" {
				return json.NewEncoder(os.Stdout).Encode(items)
			}
			if format != "table" {
				return errors.New("output must be table or json")
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 3, ' ', 0)
			if _, err := fmt.Fprintln(w, "SESSION\tSTATE\tENDPOINTS\tREVISION"); err != nil {
				return err
			}
			for _, s := range items {
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Session, s.State, formatEndpoints(s.Endpoints, ","), s.Revision); err != nil {
					return err
				}
			}
			return w.Flush()
		},
	}
	ps.Flags().StringVarP(&format, "output", "o", "table", "table or json")
	root.AddCommand(ps)

	var statusFormat string
	status := &cobra.Command{
		Use:   "status [SESSION]",
		Short: "Show status and endpoints for a session",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			name, err := o.sessionName(args)
			if err != nil {
				return err
			}
			items, err := t.List(cmd.Context())
			if err != nil {
				return err
			}
			idx := slices.IndexFunc(items, func(s app.Status) bool { return s.Session == name })
			if idx < 0 {
				return fmt.Errorf("no session %q", name)
			}
			s := items[idx]
			if statusFormat == "json" {
				return json.NewEncoder(os.Stdout).Encode(s)
			}
			if statusFormat != "table" {
				return errors.New("output must be table or json")
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			for _, row := range [][2]string{
				{"session:", s.Session},
				{"state:", s.State},
				{"ports:", formatPorts(s.Ports)},
				{"endpoints:", formatEndpoints(s.Endpoints, ", ")},
				{"revision:", s.Revision},
			} {
				if _, err := fmt.Fprintf(w, "%s\t%s\n", row[0], row[1]); err != nil {
					return err
				}
			}
			return w.Flush()
		},
	}
	status.Flags().StringVarP(&statusFormat, "output", "o", "table", "table or json")
	root.AddCommand(status)

	var tail int
	var follow bool
	logs := &cobra.Command{
		Use:   "logs [SESSION]",
		Short: "Read session logs",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if tail < 0 {
				return errors.New("tail must be nonnegative")
			}
			t, err := o.backend()
			if err != nil {
				return err
			}
			name, err := o.sessionName(args)
			if err != nil {
				return err
			}
			return t.Logs(cmd.Context(), name, tail, follow)
		},
	}
	logs.Flags().IntVar(&tail, "tail", 100, "lines to show")
	logs.Flags().BoolVarP(&follow, "follow", "f", false, "stream new lines")
	root.AddCommand(logs)

	root.AddCommand(&cobra.Command{
		Use:   "down [SESSION]",
		Short: "Stop a session and keep its workspace",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			name, err := o.sessionName(args)
			if err != nil {
				return err
			}
			if err := t.Down(cmd.Context(), name); err != nil {
				return err
			}
			fmt.Printf("%s/%s stopped\n", o.target, name)
			return nil
		},
	})

	root.AddCommand(&cobra.Command{
		Use:   "destroy SESSION",
		Short: "Stop a session and permanently delete its workspace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.Name(args[0]); err != nil {
				return err
			}
			t, err := o.backend()
			if err != nil {
				return err
			}
			if err := t.Destroy(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Printf("%s/%s destroyed\n", o.target, args[0])
			return nil
		},
	})

	root.AddCommand(&cobra.Command{
		Use:   "snapshot SESSION [FILE]",
		Short: "Save a session workspace to a tar archive",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.Name(args[0]); err != nil {
				return err
			}
			t, err := o.backend()
			if err != nil {
				return err
			}
			dest := args[0] + ".tar"
			if len(args) == 2 {
				dest = args[1]
			}
			f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			err = t.Get(cmd.Context(), args[0], ".", f)
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				_ = os.Remove(dest)
				return err
			}
			fmt.Println(dest)
			return nil
		},
	})

	root.AddCommand(&cobra.Command{
		Use:   "restore FILE SESSION",
		Short: "Restore a tar snapshot into an empty session workspace",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.Name(args[1]); err != nil {
				return err
			}
			t, err := o.backend()
			if err != nil {
				return err
			}
			f, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer f.Close()
			return t.Put(cmd.Context(), args[1], ".", f, true)
		},
	})

	root.AddCommand(&cobra.Command{
		Use:   "cp SOURCE DEST",
		Short: "Copy files or directories between this machine and SESSION:/workspace",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			return copyFiles(cmd.Context(), t, args[0], args[1])
		},
	})

	return root
}

func waitReady(ctx context.Context, t app.Target, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := t.Wait(ctx, name); err != nil {
		return err
	}
	fmt.Printf("%s ready\n", name)
	return nil
}

func formatPorts(ports map[string]int) string {
	if len(ports) == 0 {
		return "-"
	}
	names := slices.Sorted(maps.Keys(ports))
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + "=" + strconv.Itoa(ports[name])
	}
	return strings.Join(parts, ", ")
}

func formatEndpoints(endpoints map[string]string, sep string) string {
	if len(endpoints) == 0 {
		return "-"
	}
	if len(endpoints) == 1 {
		if ep, ok := endpoints["http"]; ok {
			return ep
		}
	}
	names := slices.Sorted(maps.Keys(endpoints))
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + "=" + endpoints[name]
	}
	return strings.Join(parts, sep)
}

func remotePath(arg string) (string, string, error) {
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

func copyFiles(ctx context.Context, t app.Target, src, dest string) error {
	upload := strings.Contains(dest, ":")
	if upload == strings.Contains(src, ":") {
		return errors.New("specify one local path and one SESSION:/workspace/path")
	}
	localPath, ref := dest, src
	if upload {
		localPath, ref = src, dest
	}
	session, p, err := remotePath(ref)
	if err != nil {
		return err
	}
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var err error
		if upload {
			err = app.PackLocal(localPath, w)
		} else {
			err = t.Get(ctx, session, p, w)
		}
		w.CloseWithError(err)
		done <- err
	}()
	if upload {
		err = t.Put(ctx, session, p, r, false)
	} else {
		err = app.UnpackLocal(localPath, r)
	}
	r.CloseWithError(err)
	sourceErr := <-done
	if err != nil {
		return err
	}
	return sourceErr
}
