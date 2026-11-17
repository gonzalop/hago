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
	if len(fields) < 2 || !strings.HasPrefix(fields[1], HAVersion) {
		t.Fatalf("compat/HA_VERSION core line %q does not start with HAVersion %q", fields, HAVersion)
	}
}
