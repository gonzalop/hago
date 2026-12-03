package compat

import (
	"os"
	"strings"
	"testing"
)

func TestHAVersionMatchesPinFile(t *testing.T) {
	b, err := os.ReadFile("../../compat/HA_VERSION")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	if len(fields) < 2 || fields[1] != PinnedVersion {
		t.Fatalf("compat/HA_VERSION core line %q does not match PinnedVersion %q", fields, PinnedVersion)
	}
	if !strings.HasPrefix(PinnedVersion, HAVersion) {
		t.Fatalf("PinnedVersion %q does not start with HAVersion %q", PinnedVersion, HAVersion)
	}
}
