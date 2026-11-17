// Package metadata exposes integration metadata copied from the pinned Home
// Assistant Core release by tools/hagen: manifests, resolved English strings,
// service descriptions, icons, and trigger/condition descriptions.
//
// The files under data/ are Apache-2.0 licensed material from
// https://github.com/home-assistant/core and must not be edited by hand.
package metadata

import (
	"embed"
	"io/fs"
	"sort"
)

//go:generate go run ../../tools/hagen -core ../../scratch/github.com/home-assistant/core -out .

//go:embed all:data
var data embed.FS

// CoreDomain is the pseudo-domain holding strings shared by all integrations.
const CoreDomain = "_core"

// File returns the named metadata file (for example "services.yaml") of a
// domain. ok is false when the domain is not embedded or has no such file.
func File(domain, name string) (b []byte, ok bool) {
	b, err := data.ReadFile("data/" + domain + "/" + name)
	return b, err == nil
}

// Domains returns the embedded integration domains in sorted order.
func Domains() []string {
	entries, err := fs.ReadDir(data, "data")
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != CoreDomain {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}
