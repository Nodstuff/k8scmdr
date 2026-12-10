package platform

import (
	"context"
	"os"
	"testing"
)

// TestTeardownE2E empties a real cluster: every non-system namespace and
// every volume. Destructive, so it runs only with
// K8SCMDR_E2E_TEARDOWN_KUBECONFIG set to that cluster's kubeconfig.
func TestTeardownE2E(t *testing.T) {
	kc := os.Getenv("K8SCMDR_E2E_TEARDOWN_KUBECONFIG")
	if kc == "" {
		t.Skip("set K8SCMDR_E2E_TEARDOWN_KUBECONFIG to run against a real cluster")
	}
	in := &Installer{Kubeconfig: kc, CacheDir: t.TempDir(), Log: testWriter{t}}
	if err := in.Teardown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) { w.t.Log(string(p)); return len(p), nil }
