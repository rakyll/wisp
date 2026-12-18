// Package kube translates a Wisp bundle to standard Kubernetes resources.
package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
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
	pod := t.sessionPod(s.Session, rev, names, ports, len(items))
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
	return append(items, pod), nil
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
