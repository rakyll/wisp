package kube

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wasm-kube/internal/app"
)

func TestProjectedBundle(t *testing.T) {
	target := Target{Namespace: "test", Image: "test/wisp:v1"}
	b := app.Bundle{
		Spec: app.Spec{Session: "demo", Module: "demo.wasm", Kind: "http", Port: 8080, Env: map[string]string{"K": "V"}},
		Wasm: bytes.Repeat([]byte("wasm"), app.ChunkSize/2+1),
	}
	data, err := target.Render(b)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Items []struct {
			Kind       string
			Immutable  bool
			BinaryData map[string][]byte
		}
	}
	if err = json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 5 || list.Items[3].Kind != "Service" || list.Items[4].Kind != "Pod" {
		t.Fatal("unexpected resources")
	}
	dir := t.TempDir()
	for _, item := range list.Items[:3] {
		if item.Kind != "ConfigMap" || !item.Immutable {
			t.Fatal("expected immutable chunks")
		}
		for name, part := range item.BinaryData {
			if err = os.WriteFile(filepath.Join(dir, name), part, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := loadPod(dir, b.Revision())
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Session != "demo" || got.Spec.Env["K"] != "V" || !bytes.Equal(got.Wasm, b.Wasm) {
		t.Fatal("pod did not reconstruct bundle")
	}
	if err = os.Remove(filepath.Join(dir, "module.01")); err != nil {
		t.Fatal(err)
	}
	if _, err = loadPod(dir, b.Revision()); err == nil {
		t.Fatal("accepted a missing chunk")
	}
}

func TestWorkerResources(t *testing.T) {
	b := app.Bundle{Spec: app.Spec{Session: "jobs", Kind: "worker", Port: 8080, Module: "test.wasm"}, Wasm: app.Example}
	target := Target{Namespace: "demo"}
	if _, err := target.Render(b); err == nil {
		t.Fatal("missing runner image")
	}
	target.Image = "test/wisp:v1"
	items, err := target.resources(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[1]["kind"] != "Pod" {
		t.Fatal("unexpected worker resources")
	}
}

func TestSessionPod(t *testing.T) {
	target := Target{Namespace: "test", Image: "wisp:test"}
	for _, name := range []string{"alice", "bob"} {
		b := app.Bundle{Spec: app.Spec{Session: name, Module: "demo.wasm", Kind: "http"}, Wasm: app.Example}
		items, err := target.resources(b)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 3 || items[2]["kind"] != "Pod" {
			t.Fatal("expected one standalone pod")
		}
		for _, item := range items {
			meta := item["metadata"].(object)
			if meta["labels"].(map[string]string)[sessionKey] != name {
				t.Fatalf("wrong session labels: %v", meta)
			}
		}
		if items[1]["spec"].(object)["selector"].(map[string]string)[sessionKey] != name {
			t.Fatal("service crosses sessions")
		}
		spec := items[2]["spec"].(object)
		if len(spec["containers"].([]object)) != 1 || spec["automountServiceAccountToken"] != false {
			t.Fatal("unexpected pod spec")
		}
		if items[2]["metadata"].(object)["name"] != "wisp-"+name {
			t.Fatal("unexpected pod identity")
		}
	}
}
