package cluster

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ResolveTags builds the AWS tags for a cluster: defaults (from the user's
// config) overlaid by the spec's own tags, with ${owner} and ${cluster}
// expanded in every value.
func ResolveTags(defaults, spec map[string]string, owner, cluster string) map[string]string {
	r := strings.NewReplacer("${owner}", owner, "${cluster}", cluster)
	out := make(map[string]string, len(defaults)+len(spec))
	for k, v := range defaults {
		out[k] = r.Replace(v)
	}
	for k, v := range spec {
		out[k] = r.Replace(v)
	}
	return out
}

// CheckRequiredTags reports every required key that is missing or empty.
// Organisations use these for policies such as SCPs that deny creating
// untagged instances; failing here is quicker than failing mid-apply.
func CheckRequiredTags(tags map[string]string, required []string) error {
	var missing []string
	for _, k := range required {
		if strings.TrimSpace(tags[k]) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("missing required tags %s; set them under tags in your k8scmdr config or spec.aws.tags (have: %s)",
		strings.Join(missing, ", "), strings.Join(slices.Sorted(maps.Keys(tags)), ", "))
}
