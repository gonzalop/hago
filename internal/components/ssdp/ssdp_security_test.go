package ssdp

import (
	"net"
	"testing"
)

func TestValidSSDPLocation(t *testing.T) {
	src := net.ParseIP("192.168.1.50")
	cases := []struct {
		loc  string
		want bool
	}{
		{"http://192.168.1.50:1900/desc.xml", true},
		{"https://192.168.1.50/desc.xml", true},
		{"http://127.0.0.1:8123/desc.xml", false},
		{"http://169.254.169.254/latest/meta-data/", false},
		{"http://192.168.1.99:1900/desc.xml", false},
		{"http://example.com/desc.xml", false},
		{"file:///etc/passwd", false},
	}
	for _, tc := range cases {
		if got := validSSDPLocation(tc.loc, src); got != tc.want {
			t.Errorf("validSSDPLocation(%q, %v) = %v, want %v", tc.loc, src, got, tc.want)
		}
	}
	if validSSDPLocation("http://127.0.0.1/desc.xml", net.ParseIP("127.0.0.1")) {
		t.Error("expected loopback sender+location to be rejected")
	}
	if validSSDPLocation("http://169.254.169.254/desc.xml", net.ParseIP("169.254.169.254")) {
		t.Error("expected link-local metadata sender+location to be rejected")
	}
}
