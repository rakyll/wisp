package main

import "testing"

func TestWorkspacePaths(t *testing.T) {
	for _, p := range []string{"..:/workspace", "demo:/workspace/../tmp", "demo:/tmp", "demo:/workspace//etc", "demo:/workspaceX", "demo:/workspace/../../bob", "demo:/workspace/a/../b", "demo:/workspace/\\test"} {
		if _, _, err := remote(p); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	if session, p, err := remote("alice:/workspace/test"); err != nil || session != "alice" || p != "test" {
		t.Fatal(session, p, err)
	}
}
