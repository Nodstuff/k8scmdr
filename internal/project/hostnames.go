package project

import (
	"bufio"
	"errors"
	"io"
	"slices"
	"strings"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// routeKinds are the Gateway API routes that claim hostnames.
var routeKinds = []string{"HTTPRoute", "GRPCRoute", "TLSRoute"}

// Hostnames are the hostnames r's routes claim, sorted and unique.
func Hostnames(r *Rendered) ([]string, error) {
	rd := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(r.Manifest)))
	var out []string
	for {
		doc, err := rd.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		var route struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Spec       struct {
				Hostnames []string `json:"hostnames"`
			} `json:"spec"`
		}
		if isBlank(doc) || yaml.Unmarshal(doc, &route) != nil {
			continue
		}
		if strings.HasPrefix(route.APIVersion, "gateway.networking.k8s.io/") && slices.Contains(routeKinds, route.Kind) {
			out = append(out, route.Spec.Hostnames...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
