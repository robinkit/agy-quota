package autostart

import (
	"slices"
	"testing"
)

func TestBuildAgentArgsNoListenPort(t *testing.T) {
	args := BuildAgentArgs(Options{
		ExecutablePath: "/usr/local/bin/agy-quota",
		ConfigPath:     "/etc/agy-quota.json",
		DBPath:         "/var/lib/agy-quota/local.db",
	})
	want := []string{"agent", "--config", "/etc/agy-quota.json", "--db", "/var/lib/agy-quota/local.db"}
	if !slices.Equal(args, want) {
		t.Fatalf("BuildAgentArgs got %v, want %v", args, want)
	}
	for _, a := range args {
		if a == "--listen" {
			t.Fatalf("BuildAgentArgs must not contain --listen flag")
		}
	}
}
