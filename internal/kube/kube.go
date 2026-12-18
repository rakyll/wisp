package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/rakyll/wisp/internal/app"
)

type Target struct {
	Context, Namespace, Image string
}

func (t Target) command(ctx context.Context, args ...string) *exec.Cmd {
	flags := []string{"--namespace", t.Namespace}
	if t.Context != "" {
		flags = append(flags, "--context", t.Context)
	}
	return exec.CommandContext(ctx, "kubectl", append(flags, args...)...)
}

func (t Target) run(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	cmd := t.command(ctx, args...)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kubectl %s: %w", args[0], err)
	}
	return out, nil
}

type metadata struct {
	Name                string
	Labels, Annotations map[string]string
}

type pod struct {
	Metadata metadata
	Spec     struct {
		Containers []struct{ Name, Image string }
	}
	Status struct {
		Phase      string
		Conditions []struct{ Type, Status string }
	}
}

func (p pod) image() string {
	for _, c := range p.Spec.Containers {
		if c.Name == "runner" {
			return c.Image
		}
	}
	return ""
}

func (p pod) state() string {
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" && c.Status == "True" {
			return "ready"
		}
	}
	if p.Status.Phase == "Running" {
		return "starting"
	}
	return strings.ToLower(p.Status.Phase)
}

func (t Target) List(ctx context.Context) ([]app.Status, error) {
	out, err := t.run(ctx, nil, "get", "pods", "-l", selector(""), "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct{ Items []pod }
	if err = json.Unmarshal(out, &list); err != nil {
		return nil, err
	}
	items := []app.Status{}
	for _, p := range list.Items {
		m := p.Metadata
		session := m.Labels[sessionKey]
		if session == "" || m.Name != resource(session) {
			continue
		}
		ports := map[string]int{}
		endpoints := map[string]string{}
		for entry := range strings.SplitSeq(m.Annotations[portsKey], ",") {
			name, port, ok := strings.Cut(entry, "=")
			if !ok || name == "" || port == "" {
				continue
			}
			if n, err := strconv.Atoi(port); err == nil {
				ports[name] = n
			}
			endpoints[name] = "http://" + m.Name + "." + t.Namespace + ".svc:" + port
		}
		items = append(items, app.Status{
			Session:   session,
			Revision:  m.Annotations[revision],
			State:     p.state(),
			Ports:     ports,
			Endpoints: endpoints,
		})
	}
	return items, nil
}

func (t Target) owned(ctx context.Context, name, typ string) (*pod, error) {
	if err := app.Name(name); err != nil {
		return nil, err
	}
	out, err := t.run(ctx, nil, "get", typ+"/"+resource(name), "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var obj pod
	if err = json.Unmarshal(out, &obj); err != nil {
		return nil, err
	}
	m := obj.Metadata
	if m.Name != resource(name) || m.Labels[managed] != "wisp" || m.Labels[sessionKey] != name {
		return nil, fmt.Errorf("%s/%s does not belong to session %s", typ, resource(name), name)
	}
	return &obj, nil
}

func (t Target) Up(ctx context.Context, b app.Bundle) error {
	items, err := t.resources(b)
	if err != nil {
		return err
	}
	name := b.Spec.Session
	old, err := t.owned(ctx, name, "pod")
	if err != nil {
		return err
	}
	if _, err = t.owned(ctx, name, "service"); err != nil {
		return err
	}
	if _, err = t.owned(ctx, name, "pvc"); err != nil {
		return err
	}
	data, err := encodeList(items[:len(items)-1])
	if err != nil {
		return err
	}
	if _, err = t.run(ctx, data, "apply", "--server-side", "--field-manager=wisp", "-f", "-"); err != nil {
		return err
	}
	unchanged := old != nil &&
		old.Metadata.Annotations[revision] == b.Revision() &&
		old.image() == t.Image &&
		old.Status.Phase != "Failed" &&
		old.Status.Phase != "Succeeded"
	if !unchanged {
		manifest, err := json.Marshal(items[len(items)-1])
		if err != nil {
			return err
		}
		if old != nil {
			if _, err = t.run(ctx, nil, "delete", "pod", "-l", selector(name), "--wait=true", "--timeout=120s"); err != nil {
				return err
			}
		}
		if _, err = t.run(ctx, manifest, "create", "-f", "-"); err != nil {
			return err
		}
	}
	return nil
}

func (t Target) Wait(ctx context.Context, name string) error {
	p, err := t.owned(ctx, name, "pod")
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("no session %q in %s", name, t.Namespace)
	}
	_, err = t.run(ctx, nil, "wait", "--for=condition=Ready", "pod/"+resource(name), "--timeout=120s")
	return err
}

func (t Target) Down(ctx context.Context, name string) error {
	if err := app.Name(name); err != nil {
		return err
	}
	_, err := t.run(ctx, nil, "delete", "pod,service,configmap", "-l", selector(name), "--ignore-not-found")
	return err
}

func (t Target) Destroy(ctx context.Context, name string) error {
	claim, err := t.owned(ctx, name, "pvc")
	if err != nil {
		return err
	}
	if err := t.Down(ctx, name); err != nil {
		return err
	}
	if claim != nil {
		_, err = t.run(ctx, nil, "delete", "pvc", "-l", selector(name), "--field-selector=metadata.name="+resource(name), "--ignore-not-found")
	}
	return err
}

func (t Target) Get(ctx context.Context, name, p string, out io.Writer) error {
	podObj, err := t.owned(ctx, name, "pod")
	if err != nil {
		return err
	}
	if podObj == nil {
		return fmt.Errorf("no session %q in %s", name, t.Namespace)
	}
	cmd := t.command(ctx, "exec", "pod/"+resource(name), "-c", "runner", "--", "/wisp", "__copy", "get", p)
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	return cmd.Run()
}

func (t Target) Put(ctx context.Context, name, p string, in io.Reader, emptyOnly bool) error {
	podObj, err := t.owned(ctx, name, "pod")
	if err != nil {
		return err
	}
	if podObj == nil {
		return fmt.Errorf("no session %q in %s", name, t.Namespace)
	}
	op := "put"
	if emptyOnly {
		op = "seed"
	}
	cmd := t.command(ctx, "exec", "-i", "pod/"+resource(name), "-c", "runner", "--", "/wisp", "__copy", op, p)
	cmd.Stdin, cmd.Stderr = in, os.Stderr
	return cmd.Run()
}

func (t Target) Logs(ctx context.Context, name string, n int, follow bool) error {
	p, err := t.owned(ctx, name, "pod")
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("no session %q in %s", name, t.Namespace)
	}
	args := []string{"logs", "pod/" + resource(name), "-c", "runner", "--tail=" + strconv.Itoa(n)}
	if follow {
		args = append(args, "--follow")
	}
	cmd := t.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
