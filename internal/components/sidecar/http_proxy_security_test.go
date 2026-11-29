package sidecar

import "testing"

func TestRewriteProxyPathRejectsInjectionAndTraversal(t *testing.T) {
	validCases := []struct {
		escapedPath string
		want        string
	}{
		{"/api/camera_proxy/camera.front", "/api/camera_proxy/camera.sc_front"},
		{"/api/camera_proxy/camera.front/frame.jpg", "/api/camera_proxy/camera.sc_front/frame.jpg"},
		{"/api/image_proxy/image.map", "/api/image_proxy/image.sc_map"},
	}
	for _, tc := range validCases {
		got, ok := rewriteProxyPath(tc.escapedPath, "camera.front", "camera.sc_front")
		if tc.escapedPath == "/api/image_proxy/image.map" {
			got, ok = rewriteProxyPath(tc.escapedPath, "image.map", "image.sc_map")
		}
		if !ok || got != tc.want {
			t.Errorf("rewriteProxyPath(%q) = (%q, %v), want (%q, true)", tc.escapedPath, got, ok, tc.want)
		}
	}

	invalidPaths := []string{
		"/api/camera_proxy/camera.front/%3Ftoken=leaked",
		"/api/camera_proxy/camera.front/%23fragment",
		"/api/camera_proxy/camera.front/%2e%2e/other",
		"/api/camera_proxy/camera.front/../other",
		"/api/camera_proxy/camera.front/foo%2Fbar",
		"/api/camera_proxy/camera.front/foo%5Cbar",
		"/api/camera_proxy/camera.front/foo?bar=1",
		"/api/camera_proxy/camera.front/foo#bar",
	}
	for _, p := range invalidPaths {
		if got, ok := rewriteProxyPath(p, "camera.front", "camera.sc_front"); ok {
			t.Errorf("rewriteProxyPath(%q) unexpectedly succeeded with %q", p, got)
		}
	}
}
