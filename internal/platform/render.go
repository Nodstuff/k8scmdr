package platform

import (
	"errors"
	"os"
	"sort"
	"strings"

	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/loader"
	"helm.sh/helm/v4/pkg/engine"
)

// Render templates an embedded component offline, as `helm template`
// would, and returns the manifests joined in file order. For tests.
func Render(c Component) (string, error) {
	files := c.Files
	if files == nil {
		files = PlatformChart()
	}
	if c.Chart != "" {
		return "", errors.New("Render handles embedded charts only")
	}
	dir, err := os.MkdirTemp("", "k8scmdr-render-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := extractChart(files, dir); err != nil {
		return "", err
	}
	ch, err := loader.Load(dir)
	if err != nil {
		return "", err
	}
	rv, err := util.ToRenderValues(ch, values(c), common.ReleaseOptions{Name: c.Release, Namespace: c.Namespace}, nil)
	if err != nil {
		return "", err
	}
	out, err := engine.Render(ch, rv)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		b.WriteString("\n---\n")
		b.WriteString(out[n])
	}
	return b.String(), nil
}
