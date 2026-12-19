package platform

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	ri "helm.sh/helm/v4/pkg/release"
	rcommon "helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
)

func TestUnstickLeavesAReleaseAnotherDeployIsStillChanging(t *testing.T) {
	const timeout = 10 * time.Minute
	rev := func(v int, st rcommon.Status, ago time.Duration) *release.Release {
		return &release.Release{Name: "app", Namespace: "sbx-app", Version: v,
			Chart: &chart.Chart{Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "app", Version: "0.1.0"}},
			Info:  &release.Info{Status: st, LastDeployed: time.Now().Add(-ago)}}
	}
	for _, tc := range []struct {
		name string
		revs []*release.Release
		busy bool           // unstick refuses and changes nothing
		then rcommon.Status // the latest revision's status after recovery; "" for no release
	}{
		{"install still running", []*release.Release{rev(1, rcommon.StatusPendingInstall, time.Minute)}, true, ""},
		{"upgrade still running", []*release.Release{rev(1, rcommon.StatusDeployed, time.Hour), rev(2, rcommon.StatusPendingUpgrade, time.Minute)}, true, ""},
		{"install killed long ago", []*release.Release{rev(1, rcommon.StatusPendingInstall, 2*timeout)}, false, ""},
		{"upgrade killed long ago", []*release.Release{rev(1, rcommon.StatusDeployed, time.Hour), rev(2, rcommon.StatusPendingUpgrade, 2*timeout)}, false, rcommon.StatusDeployed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &action.Configuration{
				Releases:   storage.Init(driver.NewMemory()),
				KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
			}
			var rels []ri.Releaser
			for _, r := range tc.revs {
				if err := cfg.Releases.Create(r); err != nil {
					t.Fatal(err)
				}
				rels = append(rels, r)
			}
			in := &Installer{Log: io.Discard}
			err := in.unstick(cfg, "app", rels, timeout)
			last, lerr := cfg.Releases.Last("app")
			if tc.busy {
				if err == nil || !strings.Contains(err.Error(), "in progress") {
					t.Fatalf("err = %v, want another operation in progress", err)
				}
				if lerr != nil || last.(*release.Release).Version != len(tc.revs) {
					t.Errorf("the release was changed: %v %v", last, lerr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.then == "" && !errors.Is(lerr, driver.ErrReleaseNotFound):
				t.Errorf("a stuck first install should be gone; last = %v, %v", last, lerr)
			case tc.then != "" && (lerr != nil || last.(*release.Release).Info.Status != tc.then):
				t.Errorf("last = %v, %v; want %s", last, lerr, tc.then)
			}
		})
	}
}
