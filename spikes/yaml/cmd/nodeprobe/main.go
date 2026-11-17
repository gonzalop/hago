// Command nodeprobe prints the raw yaml.Node tree go-yaml v4 composes, to see
// tags, styles and positions before hayaml resolves anything.
//
//	echo 'a: &x !!str 010' | go run ./cmd/nodeprobe
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v4"
)

func main() {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		panic(err)
	}
	var n yaml.Node
	if err := yaml.Unmarshal(data, &n); err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	show(&n, 0)
}

func show(n *yaml.Node, depth int) {
	fmt.Printf("%skind=%d style=%d tag=%q value=%q anchor=%q @%d:%d\n",
		strings.Repeat("  ", depth), n.Kind, n.Style, n.Tag, n.Value, n.Anchor, n.Line, n.Column)
	for _, c := range n.Content {
		show(c, depth+1)
	}
}
