package app

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.yaml")
	invalid := []string{
		"session: ../demo",
		"session: " + strings.Repeat("a", 37),
		"kind: http",
		"env: {WISP_SESSION: other}",
		"ports: {http: 80}",
		"ports: {http: 8080, admin: 8080}",
		"ports: {HTTP: 8080}",
		"ports: {" + strings.Repeat("a", 16) + ": 8080}",
		"---\nsession: extra",
	}
	for _, input := range invalid {
		data := "session: demo\nmodule: file.wasm\n" + input
		if strings.HasPrefix(input, "session:") {
			data = "module: file.wasm\n" + input
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSpec(path); err == nil {
			t.Errorf("accepted %q", input)
		}
	}

	if err := os.WriteFile(path, []byte("session: sample\nmodule: app.wasm\nports:\n  http: 8080\n  health: 9090\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSpec(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Session != "sample" || len(s.Ports) != 2 || s.Ports["http"] != 8080 || s.Ports["health"] != 9090 {
		t.Fatalf("unexpected spec: %+v", s)
	}
	if got := PortEnvVar("health-check"); got != "WISP_PORT_HEALTH_CHECK_FD" {
		t.Fatalf("PortEnvVar = %q", got)
	}

	b1 := Bundle{Spec: s, Wasm: []byte("wasm")}
	b2 := Bundle{Spec: s, Wasm: []byte("wasm")}
	b2.Spec.Session = "other"
	if b1.Revision() == b2.Revision() {
		t.Error("two sessions shared a revision")
	}
}

func TestSnapshotRoundTripAndSafety(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "hello.txt"), []byte("saved"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "bin"), []byte{0, 1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Pack(src, ".", &buf); err != nil {
		t.Fatal(err)
	}

	dst := t.TempDir()
	if err := Unpack(dst, ".", bytes.NewReader(buf.Bytes()), true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "hello.txt"))
	if err != nil || string(got) != "saved" {
		t.Fatalf("got %q %v", got, err)
	}
	gotBin, err := os.ReadFile(filepath.Join(dst, "sub", "bin"))
	if err != nil || !bytes.Equal(gotBin, []byte{0, 1, 2}) {
		t.Fatalf("got %x %v", gotBin, err)
	}

	// Non-empty destination must be rejected when emptyOnly is true.
	if err := Unpack(dst, ".", bytes.NewReader(buf.Bytes()), true); err == nil {
		t.Fatal("overwrote non-empty workspace")
	}

	// Single-file copy into an existing directory and to an explicit file path.
	var fileBuf bytes.Buffer
	if err := PackLocal(filepath.Join(src, "hello.txt"), &fileBuf); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "copied.txt")
	if err := UnpackLocal(outFile, bytes.NewReader(fileBuf.Bytes())); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(outFile); err != nil || string(data) != "saved" {
		t.Fatalf("single file copy got %q %v", data, err)
	}

	// Symlinks and escaping paths must be rejected.
	for _, tc := range []struct {
		name string
		typ  byte
	}{
		{name: "../escape", typ: tar.TypeReg},
		{name: "/abs", typ: tar.TypeReg},
		{name: "link", typ: tar.TypeSymlink},
	} {
		var bad bytes.Buffer
		tw := tar.NewWriter(&bad)
		_ = tw.WriteHeader(&tar.Header{Name: tc.name, Typeflag: tc.typ})
		_ = tw.Close()
		if err := Unpack(t.TempDir(), ".", &bad, false); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}

func makeWorkspace(b *testing.B, files, fileSize int) string {
	b.Helper()
	dir := b.TempDir()
	payload := bytes.Repeat([]byte("wisp"), fileSize/4+1)[:fileSize]
	for i := range files {
		sub := filepath.Join(dir, fmt.Sprintf("dir-%02d", i%10))
		if err := os.MkdirAll(sub, 0o700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("file-%03d.dat", i)), payload, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	return dir
}

var snapshotBenchCases = []struct {
	name     string
	files    int
	fileSize int
}{
	{name: "10x10KB", files: 10, fileSize: 10 << 10},
	{name: "50x20KB", files: 50, fileSize: 20 << 10},
	{name: "100x100KB", files: 100, fileSize: 100 << 10},
}

func BenchmarkSnapshot(b *testing.B) {
	for _, tc := range snapshotBenchCases {
		b.Run(tc.name, func(b *testing.B) {
			dir := makeWorkspace(b, tc.files, tc.fileSize)
			b.SetBytes(int64(tc.files * tc.fileSize))
			b.ResetTimer()
			for b.Loop() {
				if err := Pack(dir, ".", io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRestore(b *testing.B) {
	for _, tc := range snapshotBenchCases {
		b.Run(tc.name, func(b *testing.B) {
			src := makeWorkspace(b, tc.files, tc.fileSize)
			var archive bytes.Buffer
			if err := Pack(src, ".", &archive); err != nil {
				b.Fatal(err)
			}
			raw := archive.Bytes()
			b.SetBytes(int64(tc.files * tc.fileSize))
			b.ResetTimer()
			for b.Loop() {
				b.StopTimer()
				dst := filepath.Join(b.TempDir(), "workspace")
				b.StartTimer()
				if err := Unpack(dst, ".", bytes.NewReader(raw), true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
