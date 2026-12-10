// Package crd embeds the CRDs generated from api/v1alpha1, so the CLI
// validates files with exactly the schema and CEL rules the future operator
// will serve. Regenerate with `make generate`; never edit the YAML by hand.
package crd

import "embed"

// FS holds one CRD manifest per kind.
//
//go:embed *.yaml
var FS embed.FS
