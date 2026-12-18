package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"wasm-kube/internal/app"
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
		Containers  []struct{ Name, Image string }
		AccessModes []string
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
		item := app.Status{Session: session, Kind: m.Annotations[kind], Revision: m.Annotations[revision], State: p.state(), Endpoint: "-"}
		if item.Kind == "http" {
			item.Endpoint = "http://" + m.Name + "." + t.Namespace + ".svc:" + m.Annotations[port]
		}
		items = append(items, item)
	}
	return items, nil
}

// Only manage objects with both the expected name and session labels.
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

func (t Target) current(ctx context.Context, name string) (*pod, error) {
	p, err := t.owned(ctx, name, "pod")
	if err == nil && p == nil {
		return nil, fmt.Errorf("no session %q in %s", name, t.Namespace)
	}
	return p, err
}

// Wait for the old Pod to terminate before starting its replacement.
// Kubernetes also enforces uniqueness on the session's fixed Pod name.
func (t Target) start(ctx context.Context, name string, manifest object, replace bool) error {
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if replace {
		if _, err = t.run(ctx, nil, "delete", "pod", "-l", selector(name), "--wait=true", "--timeout=120s"); err != nil {
			return err
		}
	}
	_, err = t.run(ctx, data, "create", "-f", "-")
	return err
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
	service, err := t.owned(ctx, name, "service")
	if err != nil {
		return err
	}
	if b.Spec.Filesystem.Durable() {
		claim, err := t.owned(ctx, name, "pvc")
		if err != nil {
			return err
		}
		if claim != nil && (claim.Metadata.Annotations[capacityKey] != b.Spec.Filesystem.Capacity() || len(claim.Spec.AccessModes) != 1 || claim.Spec.AccessModes[0] != b.Spec.Filesystem.Mode()) {
			return fmt.Errorf("session %s already has a different volume size or access mode", name)
		}
	}
	// Apply the session's immutable module chunks and optional Service first.
	data, err := encodeList(items[:len(items)-1])
	if err != nil {
		return err
	}
	if _, err = t.run(ctx, data, "apply", "--server-side", "--field-manager=wisp", "-f", "-"); err != nil {
		return err
	}
	if b.Spec.Kind == "worker" && service != nil {
		if _, err = t.run(ctx, nil, "delete", "service", "-l", selector(name)); err != nil {
			return err
		}
	}
	if old != nil && old.Metadata.Annotations[revision] == b.Revision() && old.image() == t.Image && old.Status.Phase != "Failed" && old.Status.Phase != "Succeeded" {
		return nil
	}
	return t.start(ctx, name, items[len(items)-1], old != nil)
}

func (t Target) Restart(ctx context.Context, name string) error {
	p, err := t.current(ctx, name)
	if err != nil {
		return err
	}
	a := p.Metadata.Annotations
	n, err := strconv.Atoi(a[parts])
	if err != nil || n < 1 || n > (app.MaxModule+app.ChunkSize-1)/app.ChunkSize {
		return fmt.Errorf("invalid module chunks for %s", name)
	}
	httpPort, err := strconv.Atoi(a[port])
	t.Image = p.image()
	if err != nil || httpPort < 1024 || httpPort > 65535 || t.Image == "" || len(a[revision]) != 16 || (a[kind] != "http" && a[kind] != "worker") {
		return fmt.Errorf("invalid session metadata for %s", name)
	}
	durable, err := strconv.ParseBool(a[durableKey])
	if err != nil {
		return fmt.Errorf("missing storage metadata, run wisp up %s", name)
	}
	if _, err = (app.Filesystem{Size: a[capacityKey]}).Bytes(); err != nil {
		return err
	}
	return t.start(ctx, name, t.sessionPod(name, a[kind], a[revision], httpPort, n, durable, a[capacityKey]), true)
}

func (t Target) Down(ctx context.Context, name string) error {
	if err := app.Name(name); err != nil {
		return err
	}
	_, err := t.run(ctx, nil, "delete", "pod,service,configmap", "-l", selector(name), "--ignore-not-found")
	return err
}

func (t Target) Logs(ctx context.Context, name string, n int, follow bool) error {
	if _, err := t.current(ctx, name); err != nil {
		return err
	}
	args := []string{"logs", "pod/" + resource(name), "-c", "runner", "--tail=" + strconv.Itoa(n)}
	if follow {
		args = append(args, "--follow")
	}
	cmd := t.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (t Target) Wait(ctx context.Context, name string) error {
	if _, err := t.current(ctx, name); err != nil {
		return err
	}
	_, err := t.run(ctx, nil, "wait", "--for=condition=Ready", "pod/"+resource(name), "--timeout=120s")
	return err
}
