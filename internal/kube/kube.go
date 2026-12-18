// Package kube manages Wisp sessions on Kubernetes using standard resources.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/rakyll/wisp/internal/app"
	"github.com/rakyll/wisp/internal/runner"
)

type object = map[string]any

const (
	managed    = "app.kubernetes.io/managed-by"
	sessionKey = "wisp.sh/session"
	revision   = "wisp.sh/revision"
	portsKey   = "wisp.sh/ports"
	mount      = "/bundle"
)

type Target struct {
	Context, Namespace, Image string
}

func resource(name string) string { return "wisp-" + name }

func selector(name string) string {
	s := managed + "=wisp"
	if name != "" {
		s += "," + sessionKey + "=" + name
	}
	return s
}

func labels(session string) map[string]string {
	return map[string]string{managed: "wisp", sessionKey: session}
}

func (t Target) meta(session, id string) object {
	return object{"name": id, "namespace": t.Namespace, "labels": labels(session)}
}

func chunkName(session, rev string, i int) string {
	return fmt.Sprintf("%s-%s-%02d", resource(session), rev, i)
}

func podPorts(ports map[string]int) map[string]int {
	if len(ports) == 0 {
		return map[string]int{"http": 7183}
	}
	return ports
}

func formatPorts(names []string, ports map[string]int) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + "=" + strconv.Itoa(ports[name])
	}
	return strings.Join(parts, ",")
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

func (t Target) resources(b app.Bundle) ([]object, error) {
	if t.Image == "" || strings.ContainsAny(t.Image, " \t\r\n") {
		return nil, errors.New("provide the Wisp runner image with --image or WISP_IMAGE")
	}
	if err := b.Spec.Validate(); err != nil {
		return nil, err
	}
	if len(b.Wasm) == 0 || len(b.Wasm) > app.MaxModule {
		return nil, errors.New("invalid module size")
	}
	s := b.Spec
	rev := b.Revision()
	specJSON, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	var items []object
	for i, offset := 0, 0; offset < len(b.Wasm); i, offset = i+1, offset+app.ChunkSize {
		chunk := b.Wasm[offset:min(offset+app.ChunkSize, len(b.Wasm))]
		data := object{fmt.Sprintf("module.%02d", i): chunk}
		if i == 0 {
			data["spec.json"] = specJSON
		}
		items = append(items, object{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   t.meta(s.Session, chunkName(s.Session, rev, i)),
			"immutable":  true,
			"binaryData": data,
		})
	}
	ports := podPorts(s.Ports)
	names := slices.Sorted(maps.Keys(ports))
	podObj := t.sessionPod(s.Session, rev, names, ports, len(items))
	items = append(items, object{
		"apiVersion": "v1",
		"kind":       "PersistentVolumeClaim",
		"metadata":   t.meta(s.Session, resource(s.Session)),
		"spec": object{
			"accessModes": []string{"ReadWriteOnce"},
			"resources":   object{"requests": object{"storage": "1Gi"}},
		},
	})
	svcPorts := make([]object, len(names))
	for i, name := range names {
		svcPorts[i] = object{"name": name, "port": ports[name], "targetPort": name}
	}
	items = append(items, object{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata":   t.meta(s.Session, resource(s.Session)),
		"spec": object{
			"selector": labels(s.Session),
			"ports":    svcPorts,
		},
	})
	return append(items, podObj), nil
}

func (t Target) sessionPod(session, rev string, names []string, ports map[string]int, chunks int) object {
	sources := make([]object, chunks)
	for i := range sources {
		sources[i] = object{"configMap": object{"name": chunkName(session, rev, i)}}
	}
	containerPorts := make([]object, len(names))
	for i, name := range names {
		containerPorts[i] = object{"name": name, "containerPort": ports[name]}
	}
	probePort := names[0]
	if _, ok := ports["http"]; ok {
		probePort = "http"
	}
	container := object{
		"name":  "runner",
		"image": t.Image,
		"args":  []string{"__pod", mount, rev},
		"ports": containerPorts,
		"readinessProbe": object{
			"tcpSocket":     object{"port": probePort},
			"periodSeconds": 2,
		},
		"volumeMounts": []object{
			{"name": "bundle", "mountPath": mount, "readOnly": true},
			{"name": "workspace", "mountPath": "/data"},
			{"name": "scratch", "mountPath": "/tmp"},
		},
		"securityContext": object{
			"runAsNonRoot":             true,
			"runAsUser":                65532,
			"allowPrivilegeEscalation": false,
			"readOnlyRootFilesystem":   true,
			"capabilities":             object{"drop": []string{"ALL"}},
		},
	}
	meta := t.meta(session, resource(session))
	meta["annotations"] = object{
		revision: rev,
		portsKey: formatPorts(names, ports),
	}
	return object{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   meta,
		"spec": object{
			"automountServiceAccountToken": false,
			"enableServiceLinks":           false,
			"securityContext": object{
				"fsGroup":        65532,
				"seccompProfile": object{"type": "RuntimeDefault"},
			},
			"containers": []object{container},
			"volumes": []object{
				{"name": "bundle", "projected": object{"sources": sources}},
				{"name": "workspace", "persistentVolumeClaim": object{"claimName": resource(session)}},
				{"name": "scratch", "emptyDir": object{"sizeLimit": "64Mi"}},
			},
		},
	}
}

func encodeList(items []object) ([]byte, error) {
	return json.MarshalIndent(object{"apiVersion": "v1", "kind": "List", "items": items}, "", "  ")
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

func (t Target) requirePod(ctx context.Context, name string) error {
	p, err := t.owned(ctx, name, "pod")
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("no session %q in %s", name, t.Namespace)
	}
	return nil
}

func (t Target) Wait(ctx context.Context, name string) error {
	if err := t.requirePod(ctx, name); err != nil {
		return err
	}
	_, err := t.run(ctx, nil, "wait", "--for=condition=Ready", "pod/"+resource(name), "--timeout=120s")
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
	if err := t.requirePod(ctx, name); err != nil {
		return err
	}
	cmd := t.command(ctx, "exec", "pod/"+resource(name), "-c", "runner", "--", "/wisp", "__copy", "get", p)
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	return cmd.Run()
}

func (t Target) Put(ctx context.Context, name, p string, in io.Reader, emptyOnly bool) error {
	if err := t.requirePod(ctx, name); err != nil {
		return err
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
	if err := t.requirePod(ctx, name); err != nil {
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

func loadPod(dir, expected string) (app.Bundle, error) {
	data, err := os.ReadFile(filepath.Join(dir, "spec.json"))
	if err != nil {
		return app.Bundle{}, err
	}
	var b app.Bundle
	if err := json.Unmarshal(data, &b.Spec); err != nil {
		return app.Bundle{}, err
	}
	if err := b.Spec.Validate(); err != nil {
		return app.Bundle{}, err
	}
	files, err := filepath.Glob(filepath.Join(dir, "module.*"))
	if err != nil {
		return app.Bundle{}, err
	}
	for _, file := range files {
		part, err := os.ReadFile(file)
		if err != nil {
			return app.Bundle{}, err
		}
		if len(b.Wasm)+len(part) > app.MaxModule {
			return app.Bundle{}, errors.New("oversized bundle")
		}
		b.Wasm = append(b.Wasm, part...)
	}
	if len(b.Wasm) == 0 || b.Revision() != expected {
		return app.Bundle{}, errors.New("bundle checksum mismatch")
	}
	return b, nil
}

func Serve(ctx context.Context, dir, expected string) error {
	b, err := loadPod(dir, expected)
	if err != nil {
		return err
	}
	engine, err := runner.Compile(ctx, b)
	if err != nil {
		return err
	}
	defer engine.Close()
	if err = engine.Mount("/data/workspace", "/tmp"); err != nil {
		return err
	}
	return engine.Run(ctx, "", podPorts(b.Spec.Ports), nil)
}

func PodCopy(op, name string) error {
	switch op {
	case "get":
		return app.Pack("/data/workspace", name, os.Stdout)
	case "put":
		return app.Unpack("/data/workspace", name, os.Stdin, false)
	case "seed":
		return app.Unpack("/data/workspace", name, os.Stdin, true)
	default:
		return fmt.Errorf("unknown copy operation %q", op)
	}
}
