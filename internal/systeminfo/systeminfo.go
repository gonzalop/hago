// Package systeminfo is helpers/system_info: what the instance runs on.
package systeminfo

import (
	"os"
	"os/user"
	"runtime"
	"strings"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/pyval"
)

// machines maps GOARCH to platform.machine() names.
var machines = map[string]string{"amd64": "x86_64", "arm64": "aarch64", "arm": "armv7l", "386": "i686"}

// Docker reports whether hago runs in a container (is_docker_env).
func Docker() bool {
	_, err := os.Stat("/.dockerenv")
	return err == nil
}

// Container reports whether hago runs inside a container (Docker, Podman, etc.).
func Container() bool {
	if Docker() {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	return os.Getenv("container") != ""
}

// InstallationType is how the instance is installed: a container or a
// plain ("core") install, never Supervisor-managed.
func InstallationType() string {
	if Docker() {
		return "Home Assistant Container"
	}
	return "Home Assistant Core"
}

// Info is async_get_system_info. python_version carries the Go version
// hago was built with.
func Info(timeZone string) *pyval.Dict {
	arch := runtime.GOARCH
	if m, ok := machines[arch]; ok {
		arch = m
	}
	var name any
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	d := pyval.DictOf(
		"arch", arch, "dev", strings.Contains(compat.HAVersion, "dev"), "docker", Docker(), "hassio", false,
		"installation_type", InstallationType(), "os_name", strings.ToUpper(runtime.GOOS[:1])+runtime.GOOS[1:],
		"os_version", osRelease(), "python_version", runtime.Version(), "timezone", timeZone,
		"version", compat.HAVersion, "virtualenv", false, "user", name,
	)
	if Docker() {
		_ = d.Set("container_arch", arch)
	}
	return d
}
