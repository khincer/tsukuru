// Package schematest validates JSON against the components of protocol/openapi.yaml.
// It is test support shared by the events and acceptance packages.
package schematest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

var (
	mu      sync.Mutex
	doc     map[string]any
	docJSON []byte
	cache   = map[string]*jsonschema.Schema{}
)

// specPath locates protocol/openapi.yaml from this file, so it works from any test cwd.
// ponytail: runtime.Caller breaks under -trimpath; set an env override if that is ever needed.
func specPath() string {
	_, f, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(f), "..", "..", "..", "protocol", "openapi.yaml")
}

// Doc returns the parsed OpenAPI document.
func Doc(t testing.TB) map[string]any {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	return load(t)
}

func load(t testing.TB) map[string]any {
	if doc == nil {
		b, err := os.ReadFile(specPath())
		if err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := yaml.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		if docJSON, err = json.Marshal(d); err != nil {
			t.Fatal(err)
		}
		doc = d
	}
	return doc
}

// Schema compiles components/schemas/<name> (compiled schemas are cached).
func Schema(t testing.TB, name string) *jsonschema.Schema {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	load(t)
	if s, ok := cache[name]; ok {
		return s
	}
	inst, err := jsonschema.UnmarshalJSON(strings.NewReader(string(docJSON)))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("mem://openapi.json", inst); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("mem://openapi.json#/components/schemas/" + name)
	if err != nil {
		t.Fatal(err)
	}
	cache[name] = s
	return s
}

// Valid reports whether raw JSON validates against components/schemas/<name>.
func Valid(t testing.TB, name string, raw []byte) error {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return Schema(t, name).Validate(v)
}
