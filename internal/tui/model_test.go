package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func press(m tea.Model, k string) (tea.Model, tea.Cmd) {
	var msg tea.KeyPressMsg
	switch k {
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	case "down":
		msg = tea.KeyPressMsg{Code: tea.KeyDown}
	case "tab":
		msg = tea.KeyPressMsg{Code: tea.KeyTab}
	default:
		msg = tea.KeyPressMsg{Code: rune(k[0]), Text: k}
	}
	return m.Update(msg)
}

// run applies cmd's messages, and theirs, until none are left or limit is
// reached. Ticks and spinner frames are dropped so it ends.
func run(t *testing.T, m tea.Model, cmd tea.Cmd) tea.Model {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for n := 0; len(queue) > 0; n++ {
		if n > 2000 {
			t.Fatal("too many messages")
		}
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		switch msg := msg.(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
			continue
		case tickMsg, nil:
			continue
		}
		if fmt.Sprintf("%T", msg) == "spinner.TickMsg" {
			continue
		}
		var next tea.Cmd
		m, next = m.Update(msg)
		queue = append(queue, next)
	}
	return m
}

// plain is the screen without styling.
func plain(m tea.Model) string { return ansi.Strip(m.(Model).render()) }

func size(m tea.Model, w, h int) tea.Model {
	m, _ = m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

var expires = time.Now().Add(3 * time.Hour)

func fakeBackend() *Backend {
	rows := []SandboxRow{
		{Cluster: "dev", Name: "alpha", Project: "shop", Owner: "tom", Mine: true, Phase: "Ready", Ready: 2, Total: 2, DeployedAt: time.Now().Add(-time.Hour), ExpiresAt: expires},
		{Cluster: "dev", Name: "beta", Project: "shop", Owner: "ann", Phase: "Degraded", Ready: 1, Total: 2, Problem: "api-0: CrashLoopBackOff"},
	}
	return &Backend{
		User: "tom",
		Clusters: func(context.Context) ([]ClusterRow, error) {
			return []ClusterRow{{Name: "dev", Phase: "Ready", Region: "eu-west-2"}}, nil
		},
		Sandboxes: func(context.Context) ([]SandboxRow, error) {
			return rows, nil
		},
		Detail: func(_ context.Context, _, name string) (Detail, error) {
			return Detail{URLs: []string{"https://" + name + "-app.dev.example"}, Login: &Login{"admin@dev.example", "pw-" + name},
				ExpiresAt: expires, Project: "shop", Workloads: []Workload{{Kind: "Deployment", Name: "api", Ready: 1, Want: 1}},
				Pods: []Pod{{Name: "api-0", Phase: "Running", Ready: true}}}, nil
		},
	}
}

func start(t *testing.T, be *Backend) tea.Model {
	t.Helper()
	m := size(New("test", *be), 140, 40)
	return run(t, m, m.(Model).loadRows())
}

func TestHomeListsSandboxesWithExpiryAndPreview(t *testing.T) {
	m := start(t, fakeBackend())
	m = run(t, m, m.(Model).loadClusters())
	out := plain(m)
	for _, want := range []string{"alpha", "beta (ann)", "EXPIRES", "in 3h ", "https://alpha-app.dev.example", "admin@dev.example", "dev"} {
		if !strings.Contains(out, want) {
			t.Errorf("home lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pw-alpha") {
		t.Error("the password must not be shown")
	}
}

func TestClustersPartlyReadShowsTheRestAndWhatWasSkipped(t *testing.T) {
	be := fakeBackend()
	be.Clusters = func(context.Context) ([]ClusterRow, error) {
		return []ClusterRow{{Name: "dev", Phase: "Ready", Region: "eu-west-2"}},
			errors.New("cannot read the records clusters/old/cluster.yaml; `k8scmdr cluster ls` says why")
	}
	m := start(t, be)
	m = run(t, m, m.(Model).loadClusters())
	out := plain(m)
	if !strings.Contains(out, "eu-west-2") || !strings.Contains(out, "clusters/old/cluster.yaml") {
		t.Errorf("want the readable cluster and the unreadable record's key:\n%s", out)
	}
}

func TestEmptyStateOffersNew(t *testing.T) {
	be := fakeBackend()
	be.Sandboxes = func(context.Context) ([]SandboxRow, error) { return nil, nil }
	be.Create = func(context.Context, NewSandbox, io.Writer) (Deployed, error) { return Deployed{}, nil }
	out := plain(start(t, be))
	if !strings.Contains(out, "No sandboxes yet") || !strings.Contains(out, "create one") {
		t.Fatalf("empty state:\n%s", out)
	}
}

func TestExtendPicksADuration(t *testing.T) {
	be := fakeBackend()
	var got time.Duration
	be.Extend = func(_ context.Context, _, name string, d time.Duration) (time.Time, error) {
		got = d
		return time.Now().Add(d), nil
	}
	m := start(t, be)
	m, _ = press(m, "e")
	if !strings.Contains(plain(m), "Keep alpha for") {
		t.Fatal("extend dialog missing")
	}
	m, _ = press(m, "down") // 1 day → 3 days
	m, cmd := press(m, "enter")
	m = run(t, m, cmd)
	if got != 72*time.Hour {
		t.Fatalf("extended by %s", got)
	}
	if !strings.Contains(plain(m), "alpha is kept until") {
		t.Fatalf("no notice:\n%s", plain(m))
	}
}

func TestDeleteAsksFirstThenShowsSteps(t *testing.T) {
	be := fakeBackend()
	deleted := ""
	be.Down = func(_ context.Context, _, name string, w io.Writer) error {
		deleted = name
		fmt.Fprintln(w, "→ deleting alpha's routes")
		fmt.Fprintln(w, "→ deleting namespace sbx-alpha")
		return nil
	}
	m := start(t, be)
	m, _ = press(m, "x")
	if !strings.Contains(plain(m), "Delete alpha?") {
		t.Fatal("no confirmation")
	}
	m, _ = press(m, "n")
	if deleted != "" || m.(Model).modal != nil {
		t.Fatal("n must cancel")
	}
	m, _ = press(m, "x")
	m, cmd := press(m, "y")
	m = run(t, m, cmd)
	out := plain(m)
	if deleted != "alpha" || !strings.Contains(out, "deleting namespace sbx-alpha") || !strings.Contains(out, "are gone") {
		t.Fatalf("delete of %q:\n%s", deleted, out)
	}
}

func TestDeployFailureShowsTheStepAndError(t *testing.T) {
	be := fakeBackend()
	be.Deploy = func(_ context.Context, _, _ string, w io.Writer) (Deployed, error) {
		fmt.Fprintln(w, "→ building api")
		fmt.Fprintln(w, "api │ step 1/3")
		fmt.Fprintln(w, "✓ pushed api")
		fmt.Fprintln(w, "→ helm upgrade --install shop")
		return Deployed{}, errors.New("installing shop: timed out")
	}
	m := start(t, be)
	m, cmd := press(m, "d")
	m = run(t, m, cmd)
	out := plain(m)
	for _, want := range []string{"✓ pushed api", "✕ helm upgrade", "timed out", "api │ step 1/3"} {
		if !strings.Contains(out, want) {
			t.Errorf("deploy view lacks %q:\n%s", want, out)
		}
	}
}

func TestOnlyOneTaskAtATime(t *testing.T) {
	be := fakeBackend()
	release := make(chan struct{})
	be.Deploy = func(ctx context.Context, _, _ string, w io.Writer) (Deployed, error) {
		<-release
		return Deployed{}, nil
	}
	defer close(release)
	m := start(t, be)
	m, _ = press(m, "d")
	m, _ = press(m, "esc")
	if !strings.Contains(plain(m), "press t to watch") {
		t.Fatalf("running task not shown:\n%s", plain(m))
	}
	m, _ = press(m, "d")
	if !strings.Contains(plain(m), "Wait for deploying alpha") {
		t.Fatalf("a second task started:\n%s", plain(m))
	}
}

func TestNewSandboxForm(t *testing.T) {
	be := fakeBackend()
	var got NewSandbox
	be.Projects = func(context.Context) ([]Project, error) {
		return []Project{{Name: "shop", Addons: []Addon{{Name: "ui", Description: "the web UI"}}}}, nil
	}
	be.Create = func(_ context.Context, n NewSandbox, w io.Writer) (Deployed, error) {
		got = n
		fmt.Fprintln(w, "→ namespace sbx-"+n.Name)
		return Deployed{URLs: []string{"https://" + n.Name + ".dev.example"}, ExpiresAt: time.Now().Add(n.TTL)}, nil
	}
	m := start(t, be)
	m = run(t, m, m.(Model).loadClusters())
	m, cmd := press(m, "n")
	m = run(t, m, cmd)
	out := plain(m)
	for _, want := range []string{"New shop sandbox", "tom-shop", "Add-ons", "the web UI"} {
		if !strings.Contains(out, want) {
			t.Fatalf("form lacks %q:\n%s", want, out)
		}
	}
	// Name, then add-ons: tick ui; the cluster has no gateway, so the
	// gateway choice (Portus); then the lifetime, accepting defaults, and
	// Create.
	steps := []string{"enter", " ", "enter", "enter", "enter", "enter"}
	for _, k := range steps {
		if k == " " {
			m, cmd = m.Update(tea.KeyPressMsg{Code: ' ', Text: " "})
		} else {
			m, cmd = press(m, k)
		}
		m = run(t, m, cmd)
	}
	if got.Name != "tom-shop" || got.Cluster != "dev" || got.TTL != 24*time.Hour || len(got.Addons) != 1 || got.Gateway != "portus" {
		t.Fatalf("created %+v\n%s", got, plain(m))
	}
	if !strings.Contains(plain(m), "https://tom-shop.dev.example") {
		t.Fatalf("result missing:\n%s", plain(m))
	}
}

func TestNameValidation(t *testing.T) {
	m := start(t, fakeBackend()).(Model)
	if err := m.validateNewName("alpha"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("taken name: %v", err)
	}
	if got := m.defaultName("alpha"); got != "tom-alpha" {
		t.Fatalf("defaultName = %q", got)
	}
}

func TestYoursComesFromTheClusterNotTheOSUser(t *testing.T) {
	be := fakeBackend()
	be.User = "tmeaney" // the OS name; the cluster knows the caller as tom
	m := start(t, be)
	out := plain(m)
	if strings.Contains(out, "alpha (tom)") || !strings.Contains(out, "beta (ann)") {
		t.Errorf("alpha is the caller's and beta is ann's:\n%s", out)
	}
	if got := m.(Model).defaultName("web"); got != "tom-web" {
		t.Errorf("defaultName = %q, want tom-web: the cluster's name for the caller", got)
	}
	if got := m.(Model).defaultName("billing-worker"); got != "tom-billing-worker" {
		t.Errorf("defaultName = %q", got)
	}
	be.User = "christopher"
	be.Sandboxes = func(context.Context) ([]SandboxRow, error) { return nil, nil }
	if got := start(t, be).(Model).defaultName("billing-worker"); got != "chris-billing-worker" {
		t.Errorf("defaultName = %q, want the user part cut, not the Project's", got)
	}
	eu, us := m.(Model).defaultName("payments-reconciler-eu"), m.(Model).defaultName("payments-reconciler-us")
	if eu == us || len(eu) > 20 {
		t.Errorf("defaultName = %q and %q, want distinct names of at most 20 characters for Projects too long for one", eu, us)
	}
}

func TestListLoadsDoNotOverlap(t *testing.T) {
	var m tea.Model = start(t, fakeBackend())
	first := m.(Model).loadRows()
	if first == nil {
		t.Fatal("no load once the last one finished")
	}
	m, _ = m.Update(tickMsg{})
	m, _ = m.Update(first())
	if m.(Model).rowLoads.running.Load() {
		t.Fatal("a tick during a load queued another load")
	}
	second := m.(Model).loadRows()
	if second == nil {
		t.Fatal("no load after the first finished")
	}
	if m.(Model).loadRows() != nil {
		t.Fatal("a second load started while the first still runs")
	}
	m, _ = m.Update(second())
	if !m.(Model).rowLoads.running.Load() {
		t.Fatal("a refresh asked for during a load did not load again once it ended, so the list can miss the change")
	}
}

func TestUntilSaysOverdue(t *testing.T) {
	if got := until(time.Now().Add(-3 * time.Hour)); got != "overdue 3h" {
		t.Errorf("until 3h ago = %q, want overdue 3h", got)
	}
	if got := until(time.Now().Add(90 * time.Minute)); got != "in 1h30m" {
		t.Errorf("until in 90m = %q", got)
	}
}

func TestLogsColourAndFilterByPod(t *testing.T) {
	be := fakeBackend()
	be.Logs = func(ctx context.Context, _, _ string, w io.Writer) error {
		fmt.Fprintln(w, "api-0/api │ hello from api")
		fmt.Fprintln(w, "web-0/web │ hello from web")
		return nil
	}
	m := start(t, be)
	m, cmd := press(m, "l")
	m = run(t, m, cmd)
	out := plain(m)
	if !strings.Contains(out, "hello from api") || !strings.Contains(out, "hello from web") {
		t.Fatalf("logs:\n%s", out)
	}
	m, _ = press(m, "p")
	out = plain(m)
	if !strings.Contains(out, "hello from api") || strings.Contains(out, "hello from web") {
		t.Fatalf("filtered logs:\n%s", out)
	}
}

func TestShort(t *testing.T) {
	for d, want := range map[time.Duration]string{
		2 * time.Second:              "just now",
		90 * time.Second:             "1m",
		3*time.Hour + 20*time.Minute: "3h20m",
		26 * time.Hour:               "26h",
		50 * time.Hour:               "2d2h",
	} {
		if got := short(d); got != want {
			t.Errorf("short(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestClipKeepsTheFrameOnScreen(t *testing.T) {
	s := strings.Repeat("x", 30) + "\nshort\nthird\nfourth"
	got := clip(s, 10, 3)
	if strings.Count(got, "\n") != 2 {
		t.Fatalf("rows = %q", got)
	}
	for _, l := range strings.Split(got, "\n") {
		if ansi.StringWidth(l) > 10 {
			t.Errorf("line %q wider than 10", l)
		}
	}
}

func TestCleanLine(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[32mok\x1b[0m":     "ok",
		"10%\r50%\r100%":        "100%",
		"a\tb":                  "a    b",
		"bell\x07 and \x1b[2Kx": "bell and x",
	} {
		if got := cleanLine(in); got != want {
			t.Errorf("cleanLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewFormOffersOnlyClustersWithTheGateway(t *testing.T) {
	m := Model{clusters: []ClusterRow{
		{Name: "dev-euw2", Phase: "Ready", Gateway: "envoy"},
		{Name: "mine", Phase: "Ready", Gateway: "portus"},
		{Name: "clean", Phase: "Ready"},
		{Name: "new", Phase: "Creating"},
	}}
	if got := strings.Join(m.readyClusters("envoy"), ","); got != "dev-euw2,clean" {
		t.Errorf("envoy: %v", got)
	}
	if got := m.readyClusters(""); len(got) != 3 {
		t.Errorf("any: %v", got)
	}
}

func TestNewSandboxFormSkipsGatewayWhenClusterHasOne(t *testing.T) {
	be := fakeBackend()
	be.Clusters = func(context.Context) ([]ClusterRow, error) {
		return []ClusterRow{{Name: "dev", Phase: "Ready", Gateway: "envoy"}}, nil
	}
	var got NewSandbox
	created := false
	be.Projects = func(context.Context) ([]Project, error) { return []Project{{Name: "shop"}}, nil }
	be.Create = func(_ context.Context, n NewSandbox, w io.Writer) (Deployed, error) {
		got, created = n, true
		return Deployed{}, nil
	}
	m := start(t, be)
	m = run(t, m, m.(Model).loadClusters())
	m, cmd := press(m, "n")
	m = run(t, m, cmd)
	// Name, then straight to the lifetime and Create.
	for _, k := range []string{"enter", "enter", "enter"} {
		m, cmd = press(m, k)
		m = run(t, m, cmd)
	}
	if !created || got.Gateway != "" {
		t.Fatalf("created=%v %+v\n%s", created, got, plain(m))
	}
}
