package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRemovedFlagsAndModes(t *testing.T) {
	for _, args := range [][]string{{"--transport", "http"}, {"--access-level", "root"}, {"--enabled-components", "az_cli"}, {"--enabled-components", "kubectl"}, {"--enabled-components", "call_az"}, {"--enabled-components", "call_kubectl"}, {"--toolsets", "aks"}, {"--additional-tools", "helm"}} {
		var out, errout bytes.Buffer
		if e := run(args, &out, &errout); e == nil {
			t.Fatalf("accepted removed configuration %v", args)
		}
		if out.Len() != 0 {
			t.Fatal("errors polluted protocol stdout")
		}
	}
}
func TestVersionDoesNotAuthenticate(t *testing.T) {
	var out, errout bytes.Buffer
	if e := run([]string{"--version"}, &out, &errout); e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(out.String(), "aks-mcp version ") || len(strings.Split(strings.TrimSpace(out.String()), "\n")) != 5 {
		t.Fatal(out.String())
	}
}
