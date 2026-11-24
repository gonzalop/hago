//go:build !linux

package hardware

import "time"

// Non-Linux fallback: returns zero metrics cleanly without requiring /proc or D-Bus.
func sampleSystemStatus(now time.Time, prev *cpuSample) (SystemStatus, *cpuSample, error) {
	return SystemStatus{Timestamp: now.UTC()}, prev, nil
}
