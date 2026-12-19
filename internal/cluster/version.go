package cluster

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/state"
)

// canonical is v as a semantic version with a leading v, or "" when it is
// not one (a build without version information, such as "dev").
func canonical(v string) string {
	if v != "" && !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if !semver.IsValid(v) {
		return ""
	}
	return v
}

// CheckVersion refuses to let k8scmdr version running change c when a newer
// k8scmdr wrote c's record: the older one would drop what the newer one
// added and put its own older Terraform module and charts back. A record
// with no recognisable version predates the check.
func CheckVersion(c *v1alpha1.Cluster, running string) error {
	wrote := canonical(c.Annotations[state.AnnotationWrittenBy])
	if wrote == "" {
		return nil
	}
	run := canonical(running)
	if run == "" {
		return fmt.Errorf("cluster %s was last changed by k8scmdr %s, and this k8scmdr (%q) has no version to compare with it; use a release of k8scmdr, or build it with `make build` in a git checkout", c.Name, wrote, running)
	}
	if semver.Compare(wrote, run) <= 0 {
		return nil
	}
	// Development builds stamped records before only releases did.
	if module.IsPseudoVersion(wrote) || semver.Build(wrote) != "" {
		return fmt.Errorf("cluster %s was last changed by a development build of k8scmdr (%s), which is newer than this one (%s); use a build from that commit or later, or the first release after it, before changing it", c.Name, wrote, run)
	}
	return fmt.Errorf("cluster %s was last changed by k8scmdr %s, which is newer than this one (%s); upgrade k8scmdr to %s or later before changing it", c.Name, wrote, run, wrote)
}

func (m *Manager) checkVersion(c *v1alpha1.Cluster) error {
	return CheckVersion(c, m.Version)
}

// release is v as a release version, or "" for a development build (a Go
// pseudo-version, build metadata such as +dirty) or no version at all.
func release(v string) string {
	v = canonical(v)
	if v == "" || module.IsPseudoVersion(v) || semver.Build(v) != "" {
		return ""
	}
	return v
}

// put writes c's record. A release stamps it with its version; a
// development build leaves the stamp as it was, so its pseudo-version never
// locks releases out of a cluster. It refuses a record a newer k8scmdr
// stamped, as the write would drop what that one added.
func (m *Manager) put(ctx context.Context, c *v1alpha1.Cluster) error {
	if err := m.checkVersion(c); err != nil {
		return err
	}
	if v := release(m.Version); v != "" {
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, state.AnnotationWrittenBy, v)
	}
	return m.Store.Put(ctx, c)
}
