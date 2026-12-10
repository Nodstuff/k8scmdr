package platform

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/kube"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// tinyChart is a chart of one ConfigMap.
func tinyChart() *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "tiny", Version: "0.1.0"},
		Templates: []*common.File{{Name: "templates/cm.yaml", Data: []byte(
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: tiny}\ndata: {a: b}\n")}},
	}
}

// installByHand installs as `helm install` would, with no k8scmdr label.
func installByHand(t *testing.T, kubeconfig, name, ns string) {
	t.Helper()
	flags := genericclioptions.NewConfigFlags(true)
	flags.KubeConfig = &kubeconfig
	flags.Namespace = &ns
	cfg := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := cfg.Init(flags, ns, "secret"); err != nil {
		t.Fatal(err)
	}
	i := action.NewInstall(cfg)
	i.ReleaseName, i.Namespace, i.CreateNamespace = name, ns, true
	i.WaitStrategy = kube.HookOnlyStrategy
	if _, err := i.RunWithContext(context.Background(), tinyChart(), nil); err != nil {
		t.Fatal(err)
	}
}

// A release k8scmdr installs is labelled as its own; one of the same name
// installed some other way is not, and an OwnedOnly component refuses to
// take it over.
func TestManagedReleases(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("set KUBEBUILDER_ASSETS to run against a real kube-apiserver")
	}
	env := &envtest.Environment{}
	if _, err := env.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	kc := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kc, env.KubeConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	in := &Installer{Kubeconfig: kc, CacheDir: t.TempDir()}

	if exists, _, err := in.Managed("cnpg", "cnpg-system"); err != nil || exists {
		t.Fatalf("before install: exists=%v err=%v", exists, err)
	}

	installByHand(t, kc, "cnpg", "cnpg-system")
	if exists, ours, err := in.Managed("cnpg", "cnpg-system"); err != nil || !exists || ours {
		t.Fatalf("hand-installed: exists=%v ours=%v err=%v; want exists and not ours", exists, ours, err)
	}
	err := in.ApplyRelease(ctx, Release{Name: "cnpg", Namespace: "cnpg-system", Chart: tinyChart(), OwnedOnly: true})
	if !errors.Is(err, ErrNotManaged) {
		t.Fatalf("OwnedOnly over a hand-installed release: err = %v, want ErrNotManaged", err)
	}

	installByHand(t, kc, "zot", "k8scmdr-system")
	// A component without OwnedOnly upgrades it, and from then on it is ours:
	// the platform's own releases, installed before releases were labelled.
	if err := in.ApplyRelease(ctx, Release{Name: "zot", Namespace: "k8scmdr-system", Chart: tinyChart()}); err != nil {
		t.Fatal(err)
	}
	if _, ours, err := in.Managed("zot", "k8scmdr-system"); err != nil || !ours {
		t.Fatalf("after k8scmdr's upgrade: ours=%v err=%v", ours, err)
	}

	if err := in.ApplyRelease(ctx, Release{Name: "eso", Namespace: "external-secrets", Chart: tinyChart(), OwnedOnly: true}); err != nil {
		t.Fatal(err)
	}
	if exists, ours, err := in.Managed("eso", "external-secrets"); err != nil || !exists || !ours {
		t.Fatalf("k8scmdr-installed: exists=%v ours=%v err=%v", exists, ours, err)
	}
	// And upgrades its own.
	if err := in.ApplyRelease(ctx, Release{Name: "eso", Namespace: "external-secrets", Chart: tinyChart(), OwnedOnly: true}); err != nil {
		t.Fatal(err)
	}
}
