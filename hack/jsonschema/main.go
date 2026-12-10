// Command jsonschema turns the generated CRDs in config/crd into JSON Schema
// files in schemas/, so editors autocomplete and check k8scmdr YAML files.
// Point a file at its schema with a modeline on the first line:
//
//	# yaml-language-server: $schema=<path or URL>/sandbox.schema.json
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func main() {
	if err := run("config/crd", "schemas"); err != nil {
		fmt.Fprintln(os.Stderr, "jsonschema:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	files, err := filepath.Glob(filepath.Join(in, "*.yaml"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var def apiextensionsv1.CustomResourceDefinition
		if err := yaml.Unmarshal(raw, &def); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		schema, err := convert(&def)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		data, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			return err
		}
		name := filepath.Join(out, strings.ToLower(def.Spec.Names.Kind)+".schema.json")
		if err := os.WriteFile(name, append(data, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", name)
	}
	return nil
}

func convert(def *apiextensionsv1.CustomResourceDefinition) (map[string]any, error) {
	for _, v := range def.Spec.Versions {
		if v.Name != v1alpha1.GroupVersion.Version || v.Schema == nil {
			continue
		}
		raw, err := json.Marshal(v.Schema.OpenAPIV3Schema)
		if err != nil {
			return nil, err
		}
		var root map[string]any
		if err := json.Unmarshal(raw, &root); err != nil {
			return nil, err
		}
		props, _ := root["properties"].(map[string]any)
		delete(props, "status") // written by k8scmdr, never by hand
		props["apiVersion"] = map[string]any{"const": v1alpha1.GroupVersion.String()}
		props["kind"] = map[string]any{"const": def.Spec.Names.Kind}
		props["metadata"] = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{
					"type":      "string",
					"maxLength": 20,
					"pattern":   "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$",
				},
				"labels":      map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"annotations": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			},
			"required":             []any{"name"},
			"additionalProperties": false,
		}
		root["required"] = []any{"apiVersion", "kind", "metadata", "spec"}
		tighten(root)
		root["$schema"] = "http://json-schema.org/draft-07/schema#"
		root["title"] = def.Spec.Names.Kind
		return root, nil
	}
	return nil, fmt.Errorf("no %s schema", v1alpha1.GroupVersion.Version)
}

// tighten makes objects with declared properties reject unknown keys, so an
// editor flags typos the same way `k8scmdr validate` does. Objects that
// preserve unknown fields are left open.
func tighten(node any) {
	switch n := node.(type) {
	case map[string]any:
		_, hasProps := n["properties"]
		_, hasAdditional := n["additionalProperties"]
		preserve, _ := n["x-kubernetes-preserve-unknown-fields"].(bool)
		if hasProps && !hasAdditional && !preserve {
			n["additionalProperties"] = false
		}
		for _, v := range n {
			tighten(v)
		}
	case []any:
		for _, v := range n {
			tighten(v)
		}
	}
}
