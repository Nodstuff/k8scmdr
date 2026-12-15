package platform

import (
	"testing"

	"helm.sh/helm/v4/pkg/kube"
)

// A renamed binary once applied as "k8scmdr-new" and every chart upgrade
// conflicted with the fields "k8scmdr" owned.
func TestHelmAppliesAsK8scmdrWhateverTheBinaryIsCalled(t *testing.T) {
	if kube.ManagedFieldsManager != "k8scmdr" {
		t.Fatalf("helm's field manager is %q, want k8scmdr", kube.ManagedFieldsManager)
	}
}
