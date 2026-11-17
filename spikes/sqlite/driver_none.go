//go:build !modernc && !mattn && !ncruces

package main

// No driver linked in: this build only serves as the binary size baseline.
const (
	driverLabel = "none"
	driverName  = "none"
)
