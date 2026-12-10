package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRemovedFlagsAndModes(t *testing.T) {
	for _, args := range [][]string{{"--transport", "http"}, {"--access-level", "admin"}, {"--access-level", "readwrite"}, {"--enabled-components", "az_cli"}, {"--additional-tools", "helm"}} {
		var out, errout bytes.Buffer
		if e := run(args, &out, &errout); e == nil {
			t.Fatalf("accepted removed configuration %v", args)
		}
		if out.Len() != 0 {
			t.Fatal("errors polluted protocol stdout")
		}
	}
}
func TestLegacyEnvironmentRejected(t *testing.T) {
	t.Setenv("USE_LEGACY_TOOLS", "false")
	var out, errout bytes.Buffer
	e := run(nil, &out, &errout)
	if e == nil || !strings.Contains(e.Error(), "removed") {
		t.Fatal(e)
	}
}
func TestVersionDoesNotAuthenticate(t *testing.T) {
	var out, errout bytes.Buffer
	if e := run([]string{"--version"}, &out, &errout); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), "aks-mcp") {
		t.Fatal(out.String())
	}
}
