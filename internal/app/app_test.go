package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "wisp.yaml")
	if err := Init(path, "demo"); err != nil {
		t.Fatal(err)
	}
	if err := Init(path, "replacement"); err == nil {
		t.Fatal("overwrote an existing project")
	}
	b, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if b.Spec.Session != "demo" || !bytes.Equal(b.Wasm, Example) {
		t.Fatalf("%+v", b)
	}
	rev := b.Revision()
	b.Spec.Session = "other"
	if b.Revision() == rev {
		t.Error("two sessions shared a revision")
	}
	b.Spec.Session = "demo"
	b.Spec.Args = []string{"v2"}
	if b.Revision() == rev {
		t.Error("args did not change revision")
	}
}

func TestManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.yaml")
	for _, input := range []string{"session: ../demo", "session: " + strings.Repeat("a", 37), "kind: batch", "replicas: 1", "env: {WISP_SESSION: other}", "env: {WISP_METHOD: value}", "port: 80", "---\nsession: extra"} {
		data := "session: demo\nmodule: file.wasm\n" + input
		if strings.HasPrefix(input, "session:") {
			data = "module: file.wasm\n" + input
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSpec(path); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	if err := os.WriteFile(path, []byte("session: sample\nmodule: app.wasm\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSpec(path)
	if err != nil || s.Kind != "http" || s.Port != 0 {
		t.Fatal(s, err)
	}
}

func TestStorageConfig(t *testing.T) {
	for input, want := range map[string]int64{"": 1 << 30, "1Gi": 1 << 30, "2Ki": 2048, "3Mi": 3 << 20, "1Ti": 1 << 40, "11": 11} {
		got, err := (Filesystem{Size: input}).Bytes()
		if err != nil || got != want {
			t.Errorf("%q got %d %v", input, got, err)
		}
	}
	for _, invalid := range []Filesystem{
		{Size: "0"}, {Size: "-1"}, {Size: "99999999999Ti"}, {Size: "1.2Gi"}, {AccessMode: "ReadWriteMany"},
		{Assets: map[string]string{"../secret": "bad"}}, {Assets: map[string]string{"x": "bad", "x/y": "bad"}},
	} {
		if invalid.validate() == nil {
			t.Errorf("accepted %+v", invalid)
		}
	}
}
