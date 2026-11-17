//go:build !linux

package main

import "errors"

func evict(string) error { return errors.New("page cache eviction is only implemented on linux") }
