package kube

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/rakyll/wisp/internal/app"
)

func TestProjectedBundleAndMultiPort(t *testing.T) {
	target := Target{Namespace: "test", Image: "test/wisp:v1"}
	b := app.Bundle{
		Spec: app.Spec{
			Session: "demo",
			Module:  "demo.wasm",
			Ports:   map[string]int{"http": 8080, "health": 9090},
			Env:     map[string]string{"K": "V"},
		},
		Wasm: bytes.Repeat([]byte("wasm"), app.ChunkSize/2+1),
	}
	items, err := target.resources(b)
	if err != nil {
		t.Fatal(err)
	}
	data, err := encodeList(items)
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
	if len(list.Items) != 6 || list.Items[3].Kind != "PersistentVolumeClaim" || list.Items[4].Kind != "Service" || list.Items[5].Kind != "Pod" {
		t.Fatalf("unexpected resources: %+v", list.Items)
	}

	svcPorts := items[4]["spec"].(object)["ports"].([]object)
	if len(svcPorts) != 2 || svcPorts[0]["name"] != "health" || svcPorts[0]["port"] != 9090 || svcPorts[1]["name"] != "http" || svcPorts[1]["port"] != 8080 {
		t.Fatalf("unexpected service ports: %+v", svcPorts)
	}
	podMeta := items[5]["metadata"].(object)
	if podMeta["annotations"].(object)[portsKey] != "health=9090,http=8080" {
		t.Fatalf("unexpected pod ports annotation: %+v", podMeta["annotations"])
	}

	dir := t.TempDir()
	for _, item := range list.Items[:3] {
		if item.Kind != "ConfigMap" || !item.Immutable {
			t.Fatal("expected immutable chunks")
		}
		for name, part := range item.BinaryData {
			if err = os.WriteFile(filepath.Join(dir, name), part, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := loadPod(dir, b.Revision())
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Session != "demo" || got.Spec.Env["K"] != "V" || len(got.Spec.Ports) != 2 || !bytes.Equal(got.Wasm, b.Wasm) {
		t.Fatal("pod did not reconstruct bundle")
	}
	if err = os.Remove(filepath.Join(dir, "module.01")); err != nil {
		t.Fatal(err)
	}
	if _, err = loadPod(dir, b.Revision()); err == nil {
		t.Fatal("accepted a missing chunk")
	}
}

func TestResourcesRequireImage(t *testing.T) {
	b := app.Bundle{Spec: app.Spec{Session: "demo", Module: "demo.wasm"}, Wasm: []byte("wasm")}
	target := Target{Namespace: "test"}
	if _, err := target.resources(b); err == nil {
		t.Fatal("accepted missing runner image")
	}
}
