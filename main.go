// Command wisp runs isolated HTTP sessions with WASI modules locally or on Kubernetes.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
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
	if len(args) == 3 && args[0] == "__files" {
		return kube.PodFiles(args[1], args[2])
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
	override     string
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

func (o *options) name(args []string) (string, error) {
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

func (o *options) bundle(ctx context.Context) (app.Bundle, error) {
	b, err := app.Load(o.file)
	if err != nil {
		return app.Bundle{}, err
	}
	if o.override != "" {
		b.Spec.Session = o.override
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
		Short: "Run isolated HTTP sessions with WASI modules locally or on Kubernetes",
		Long:  "Run isolated HTTP sessions with WASI modules locally or on Kubernetes.\nEach named session runs one module. Omit SESSION to use the manifest default.",
		Example: `  wisp init hello
  wisp up
  wisp ps
  wisp restart
  wisp logs -f
  wisp down

  wisp up --target kube --image registry.example.com/wisp:v1 --wait
  wisp ps --target kube`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	flags := root.PersistentFlags()
	flags.StringVarP(&o.file, "file", "F", "wisp.yaml", "session manifest")
	flags.StringVarP(&o.target, "target", "t", env("WISP_TARGET", "local"), "local or kube (WISP_TARGET)")
	flags.StringVarP(&o.k.Namespace, "namespace", "n", env("WISP_NAMESPACE", "default"), "Kubernetes namespace (WISP_NAMESPACE)")
	flags.StringVar(&o.k.Context, "context", os.Getenv("WISP_CONTEXT"), "kubectl context (WISP_CONTEXT)")
	flags.StringVar(&o.k.Image, "image", os.Getenv("WISP_IMAGE"), "runner image for kube up and render (WISP_IMAGE)")

	add := func(use, description string, args cobra.PositionalArgs, run func(context.Context, []string) error) *cobra.Command {
		cmd := &cobra.Command{
			Use:   use,
			Short: description,
			Args:  args,
			RunE:  func(cmd *cobra.Command, a []string) error { return run(cmd.Context(), a) },
		}
		root.AddCommand(cmd)
		return cmd
	}
	add("init [SESSION]", "Create a runnable manifest and hello.wasm", cobra.MaximumNArgs(1), func(ctx context.Context, a []string) error {
		name := "hello"
		if len(a) > 0 {
			name = a[0]
		}
		if err := app.Init(o.file, name); err != nil {
			return err
		}
		fmt.Printf("Created %s and hello.wasm\n", o.file)
		return nil
	})
	sessionArg := func(cmd *cobra.Command, a []string) error {
		if err := cobra.MaximumNArgs(1)(cmd, a); err != nil {
			return err
		}
		if len(a) == 1 {
			o.override = a[0]
			return app.Name(o.override)
		}
		return nil
	}
	add("validate [SESSION]", "Validate the manifest and compile the module offline", sessionArg, func(ctx context.Context, a []string) error {
		b, err := o.bundle(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%s  %d bytes  %s\n", b.Spec.Session, len(b.Wasm), b.Revision())
		return nil
	})
	add("render [SESSION]", "Print the Kubernetes resources as JSON, offline", sessionArg, func(ctx context.Context, a []string) error {
		b, err := o.bundle(ctx)
		if err != nil {
			return err
		}
		data, err := o.k.Render(b)
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	})
	var wait, watch bool
	up := add("up [SESSION]", "Start or update a session from the manifest", sessionArg, func(ctx context.Context, a []string) error {
		t, err := o.backend()
		if err != nil {
			return err
		}
		apply := func(b app.Bundle) error {
			if err := t.Up(ctx, b); err != nil {
				return err
			}
			fmt.Printf("%s/%s applied  %s\n", o.target, b.Spec.Session, b.Revision())
			if wait {
				return waitReady(ctx, t, b.Spec.Session)
			}
			return nil
		}
		if watch {
			return o.watch(ctx, time.Second, apply)
		}
		b, err := o.bundle(ctx)
		if err != nil {
			return err
		}
		return apply(b)
	})
	up.Flags().BoolVar(&watch, "watch", false, "reapply on manifest or module changes")
	up.Flags().BoolVar(&wait, "wait", false, "wait up to 2 minutes for readiness")
	var format string
	ps := add("ps", "List sessions and endpoints", cobra.NoArgs, func(ctx context.Context, a []string) error {
		t, err := o.backend()
		if err != nil {
			return err
		}
		items, err := t.List(ctx)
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
		if _, err := fmt.Fprintln(w, "SESSION\tSTATE\tENDPOINT\tREVISION"); err != nil {
			return err
		}
		for _, s := range items {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Session, s.State, s.Endpoint, s.Revision); err != nil {
				return err
			}
		}
		return w.Flush()
	})
	ps.Aliases = []string{"list", "status"}
	ps.Flags().StringVarP(&format, "output", "o", "table", "table or json")

	type operation func(context.Context, app.Target, string) error
	named := func(use, short string, fn operation) *cobra.Command {
		return add(use+" [SESSION]", short, cobra.MaximumNArgs(1), func(ctx context.Context, a []string) error {
			t, err := o.backend()
			if err != nil {
				return err
			}
			name, err := o.name(a)
			if err != nil {
				return err
			}
			return fn(ctx, t, name)
		})
	}
	named("restart", "Restart the deployed revision", func(ctx context.Context, t app.Target, name string) error {
		if err := t.Restart(ctx, name); err != nil {
			return err
		}
		fmt.Printf("%s/%s restart requested\n", o.target, name)
		return nil
	})
	named("down", "Stop the session and keep its persistent workspace", func(ctx context.Context, t app.Target, name string) error {
		if err := t.Down(ctx, name); err != nil {
			return err
		}
		fmt.Printf("%s/%s stopped\n", o.target, name)
		return nil
	})
	add("destroy SESSION", "Delete the session and its workspace permanently", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		if err := app.Name(a[0]); err != nil {
			return err
		}
		t, err := o.backend()
		if err != nil {
			return err
		}
		if err = t.Destroy(ctx, a[0]); err != nil {
			return err
		}
		fmt.Printf("%s/%s destroyed\n", o.target, a[0])
		return nil
	})
	named("wait", "Wait up to 2 minutes for readiness", waitReady)
	var tail int
	var follow bool
	logs := named("logs", "Read session output", func(ctx context.Context, t app.Target, name string) error {
		if tail < 0 {
			return errors.New("tail must be nonnegative")
		}
		return t.Logs(ctx, name, tail, follow)
	})
	logs.Flags().IntVar(&tail, "tail", 100, "lines to show per runner")
	logs.Flags().BoolVarP(&follow, "follow", "f", false, "stream new lines")
	o.fileCommands(root)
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
