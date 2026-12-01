package rest

import (
	"strings"
	"testing"
)

func TestXMLToJSONDepthLimit(t *testing.T) {
	deep := strings.Repeat("<a>", 600) + strings.Repeat("</a>", 600)
	if _, err := xmlToJSON(deep); err == nil {
		t.Fatal("expected depth limit error for deeply nested XML")
	}
}
