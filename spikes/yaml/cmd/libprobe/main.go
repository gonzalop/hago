// Command libprobe decodes every case of testdata/scalars.json with the stock
// decoders of the candidate libraries and lists where they differ from PyYAML.
//
//	go run ./cmd/libprobe ../../internal/hayaml/testdata/scalars.json
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	goccy "github.com/goccy/go-yaml"
	v3 "go.yaml.in/yaml/v3"
	v4 "go.yaml.in/yaml/v4"
)

type tv struct {
	T string `json:"t"`
	V any    `json:"v"`
}

func classify(v any, err error) string {
	if err != nil {
		return "error"
	}
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return fmt.Sprintf("bool %v", x)
	case int, int64, uint64, uint:
		return fmt.Sprintf("int %v", x)
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return fmt.Sprintf("float %v", x)
		}
		return "float " + strconv.FormatFloat(x, 'g', -1, 64)
	case string:
		return "str " + x
	case time.Time:
		return "time " + x.Format(time.RFC3339Nano)
	case []byte:
		return "bytes"
	}
	return fmt.Sprintf("%T", v)
}

func py(c tv) string {
	switch c.T {
	case "null", "error", "bytes":
		return c.T
	case "bool":
		return fmt.Sprintf("bool %v", c.V)
	case "float":
		f, _ := strconv.ParseFloat(c.V.(string), 64)
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return fmt.Sprintf("float %v", f)
		}
		return "float " + strconv.FormatFloat(f, 'g', -1, 64)
	case "date", "datetime":
		return "time " + c.V.(string)
	}
	return c.T + " " + fmt.Sprint(c.V)
}

func main() {
	var f struct {
		Cases []struct {
			In    string `json:"in"`
			Value tv     `json:"value"`
		}
	}
	b, _ := os.ReadFile(os.Args[1])
	if err := json.Unmarshal(b, &f); err != nil {
		panic(err)
	}
	bad := map[string]int{}
	for _, c := range f.Cases {
		src := []byte("v: " + c.In + "\n")
		want := py(c.Value)
		res := map[string]string{}
		var m3, m4, mg map[string]any
		res["v3"] = classify(get(m3, v3.Unmarshal(src, &m3), &m3))
		res["v4"] = classify(get(m4, v4.Unmarshal(src, &m4), &m4))
		res["goccy"] = classify(get(mg, goccy.Unmarshal(src, &mg), &mg))
		line := fmt.Sprintf("%-30q py=%-28s", c.In, want)
		diff := false
		for _, k := range []string{"v3", "v4", "goccy"} {
			got := res[k]
			// time values: only compare kind.
			if len(got) > 4 && got[:4] == "time" && len(want) > 4 && want[:4] == "time" {
				continue
			}
			if got != want {
				bad[k]++
				diff = true
				line += fmt.Sprintf(" %s=%s", k, got)
			}
		}
		if diff {
			fmt.Println(line)
		}
	}
	fmt.Println("total", len(f.Cases), "mismatches", bad)
}

func get(_ map[string]any, err error, m *map[string]any) (any, error) {
	if err != nil {
		return nil, err
	}
	return (*m)["v"], nil
}
