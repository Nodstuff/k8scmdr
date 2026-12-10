// Package spec reads k8scmdr YAML files (Sandbox, Project, Cluster), applies
// defaults and validates them against the embedded CRDs, including their CEL
// rules, so a file that passes here would also be accepted by the API server.
package spec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/config/crd"
)

// Document is one validated, defaulted object from a file.
type Document struct {
	// Index is the document's position in its file, from 0.
	Index int
	Kind  string
	Name  string
	// Object is a *v1alpha1.Sandbox, *v1alpha1.Project or *v1alpha1.Cluster.
	Object any
}

// DocumentError lists everything wrong with one document.
type DocumentError struct {
	Index int
	Kind  string
	Name  string
	Errs  []string
}

func (e *DocumentError) Error() string {
	label := fmt.Sprintf("document %d", e.Index)
	if e.Kind != "" {
		label = fmt.Sprintf("%s %q (document %d)", e.Kind, e.Name, e.Index)
	}
	return label + ":\n  - " + strings.Join(e.Errs, "\n  - ")
}

// Parse reads every YAML document in r, defaults and validates each one, and
// returns the valid documents. The error joins one *DocumentError per invalid
// document; valid documents are returned even when others fail.
func Parse(r io.Reader) ([]Document, error) {
	kinds, err := loadKinds()
	if err != nil {
		return nil, err
	}

	reader := utilyaml.NewYAMLReader(bufioReader(r))
	var (
		docs []Document
		errs []error
	)
	for i := 0; ; i++ {
		raw, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return docs, fmt.Errorf("reading document %d: %w", i, err)
		}
		if len(bytes.TrimSpace(stripComments(raw))) == 0 {
			i--
			continue
		}
		doc, derr := parseOne(kinds, i, raw)
		if derr != nil {
			errs = append(errs, derr)
			continue
		}
		docs = append(docs, doc)
	}
	return docs, errors.Join(errs...)
}

func parseOne(kinds map[string]*kindSchema, index int, raw []byte) (Document, error) {
	derr := &DocumentError{Index: index}

	// Decode the way the API server does: integers become int64, not
	// float64, or CEL rules comparing integer fields fail to evaluate.
	var obj map[string]any
	j, err := yaml.YAMLToJSON(raw)
	if err == nil {
		err = utiljson.Unmarshal(j, &obj)
	}
	if err != nil {
		derr.Errs = append(derr.Errs, "not valid YAML: "+err.Error())
		return Document{}, derr
	}
	if obj == nil {
		derr.Errs = append(derr.Errs, "document is not a YAML mapping")
		return Document{}, derr
	}

	apiVersion, _ := obj["apiVersion"].(string)
	kind, _ := obj["kind"].(string)
	derr.Kind = kind
	if md, ok := obj["metadata"].(map[string]any); ok {
		derr.Name, _ = md["name"].(string)
	}

	if apiVersion != v1alpha1.GroupVersion.String() {
		derr.Errs = append(derr.Errs, fmt.Sprintf("apiVersion: must be %q, got %q", v1alpha1.GroupVersion.String(), apiVersion))
	}
	ks, ok := kinds[kind]
	if !ok {
		derr.Errs = append(derr.Errs, fmt.Sprintf("kind: must be one of Sandbox, Project, Cluster, got %q", kind))
	}
	if derr.Name == "" {
		derr.Errs = append(derr.Errs, "metadata.name: Required value")
	}
	if len(derr.Errs) > 0 {
		return Document{}, derr
	}

	// Unknown fields are errors, not silently dropped: a typo like "ttll"
	// should fail loudly.
	unknown := pruning.PruneWithOptions(obj, ks.structural, true, structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})
	for _, p := range unknown {
		derr.Errs = append(derr.Errs, p+": unknown field")
	}

	defaulting.Default(obj, ks.structural)

	for _, e := range validation.ValidateCustomResource(nil, obj, ks.validator) {
		derr.Errs = append(derr.Errs, e.Error())
	}
	celErrs, _ := ks.cel.Validate(context.Background(), nil, ks.structural, obj, nil, celconfig.RuntimeCELCostBudget)
	for _, e := range celErrs {
		derr.Errs = append(derr.Errs, celMessage(e))
	}
	if len(derr.Errs) > 0 {
		return Document{}, derr
	}

	typed, err := ks.decode(obj)
	if err != nil {
		derr.Errs = append(derr.Errs, err.Error())
		return Document{}, derr
	}
	if p, ok := typed.(*v1alpha1.Project); ok {
		if errs := ValidateProject(p); len(errs) > 0 {
			derr.Errs = append(derr.Errs, errs...)
			return Document{}, derr
		}
	}
	return Document{Index: index, Kind: kind, Name: derr.Name, Object: typed}, nil
}

// celMessage renders a CEL failure as "<path>: <message>", without the
// apiserver's "Invalid value: \"object\"" noise.
func celMessage(e *field.Error) string {
	// Rules on the object root have no field path; their messages already
	// name the field (for example "metadata.name must be ...").
	if e.Field == "" || e.Field == "<nil>" {
		return e.Detail
	}
	return e.Field + ": " + e.Detail
}

type kindSchema struct {
	structural *structuralschema.Structural
	validator  validation.SchemaValidator
	cel        *cel.Validator
	decode     func(map[string]any) (any, error)
}

var (
	kindsOnce sync.Once
	kindsMap  map[string]*kindSchema
	kindsErr  error
)

func loadKinds() (map[string]*kindSchema, error) {
	kindsOnce.Do(func() { kindsMap, kindsErr = buildKinds() })
	return kindsMap, kindsErr
}

func buildKinds() (map[string]*kindSchema, error) {
	decoders := map[string]func(map[string]any) (any, error){
		"Sandbox": decodeInto[v1alpha1.Sandbox],
		"Project": decodeInto[v1alpha1.Project],
		"Cluster": decodeInto[v1alpha1.Cluster],
	}
	out := map[string]*kindSchema{}
	err := fs.WalkDir(crd.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".yaml") {
			return err
		}
		raw, err := crd.FS.ReadFile(path)
		if err != nil {
			return err
		}
		var def apiextensionsv1.CustomResourceDefinition
		if err := yaml.Unmarshal(raw, &def); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		kind := def.Spec.Names.Kind
		decode, ok := decoders[kind]
		if !ok {
			return fmt.Errorf("%s: no decoder for kind %q", path, kind)
		}
		ks, err := schemaFor(&def, v1alpha1.GroupVersion.Version)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		ks.decode = decode
		out[kind] = ks
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("loading embedded CRDs: %w", err)
	}
	for kind := range decoders {
		if _, ok := out[kind]; !ok {
			return nil, fmt.Errorf("embedded CRDs are missing kind %s; run make generate", kind)
		}
	}
	return out, nil
}

func schemaFor(def *apiextensionsv1.CustomResourceDefinition, version string) (*kindSchema, error) {
	for _, v := range def.Spec.Versions {
		if v.Name != version || v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
			continue
		}
		internal := &apiextensions.JSONSchemaProps{}
		if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v.Schema.OpenAPIV3Schema, internal, nil); err != nil {
			return nil, fmt.Errorf("converting schema: %w", err)
		}
		structural, err := structuralschema.NewStructural(internal)
		if err != nil {
			return nil, fmt.Errorf("building structural schema: %w", err)
		}
		validator, _, err := validation.NewSchemaValidator(internal)
		if err != nil {
			return nil, fmt.Errorf("building schema validator: %w", err)
		}
		return &kindSchema{
			structural: structural,
			validator:  validator,
			cel:        cel.NewValidator(structural, true, celconfig.PerCallLimit),
		}, nil
	}
	return nil, fmt.Errorf("CRD %s has no schema for version %s", def.Name, version)
}

func decodeInto[T any](obj map[string]any) (any, error) {
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var out T
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding: %w", err)
	}
	return &out, nil
}
