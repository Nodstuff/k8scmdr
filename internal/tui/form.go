package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

type projectsMsg struct {
	list []Project
	err  error
}

type (
	formSubmitted struct{ stage int }
	formCancelled struct{}
)

const (
	formLoading = iota
	formPickProject
	formDetails
)

// ttlChoices are the lifetimes a new sandbox can have.
var ttlChoices = []struct {
	label string
	d     time.Duration
}{
	{"2 hours", 2 * time.Hour},
	{"8 hours", 8 * time.Hour},
	{"1 day", 24 * time.Hour},
	{"3 days", 72 * time.Hour},
	{"1 week", 7 * 24 * time.Hour},
}

// newForm is the new-sandbox flow: load the catalogues' Projects, pick one
// (skipped when there is one), then fill in the rest.
type newForm struct {
	stage    int
	projects []Project
	err      error
	project  string
	proj     *Project
	vals     *formVals
	form     *huh.Form
	width    int
	height   int
}

type formVals struct {
	Name, Source, Cluster, Gateway string
	TTL                            time.Duration
	Addons                         []string
	Core                           []string
	Create                         bool
}

func (m Model) openForm() (Model, tea.Cmd) {
	if m.be.Create == nil || m.be.Projects == nil {
		return m, nil
	}
	if m.task.running() {
		m.say("Wait for "+m.task.verb()+" to finish first (t shows it)", true)
		return m, nil
	}
	m.stopLogs()
	m.screen, m.detail = scrForm, nil
	m.form = &newForm{width: m.width, height: m.height}
	f := m.be.Projects
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		list, err := f(ctx)
		return projectsMsg{list, err}
	}
}

func (f *newForm) onProjects(msg projectsMsg, m Model) tea.Cmd {
	f.projects, f.err = msg.list, msg.err
	if f.err == nil && len(f.projects) == 0 {
		f.err = errors.New("your catalogues have no Projects; add one with `catalogues:` in ~/.config/k8scmdr/config.yaml")
	}
	if f.err != nil {
		return nil
	}
	if len(f.projects) == 1 {
		f.project = f.projects[0].Name
		return f.details(m)
	}
	f.stage = formPickProject
	opts := make([]huh.Option[string], 0, len(f.projects))
	for _, p := range f.projects {
		label := p.Name
		if p.Catalogue != "" {
			label += " — " + p.Catalogue
		}
		opts = append(opts, huh.NewOption(label, p.Name))
	}
	f.form = f.newHuh(m, huh.NewGroup(
		huh.NewSelect[string]().Title("Project").Description("What the sandbox runs").Options(opts...).Value(&f.project).Height(len(opts)+2),
	))
	return f.init(m)
}

// details builds the main form for the chosen Project.
func (f *newForm) details(m Model) tea.Cmd {
	f.stage = formDetails
	for i := range f.projects {
		if f.projects[i].Name == f.project {
			f.proj = &f.projects[i]
		}
	}
	p := f.proj
	ready := m.readyClusters(p.Gateway)
	if len(ready) == 0 {
		f.err = fmt.Errorf("every ready cluster runs another gateway than the %s that %s is deployed with; create a cluster for it with `k8scmdr cluster up`", p.Gateway, p.Name)
		if p.Gateway == "" {
			f.err = errors.New("no cluster is ready; start one with `k8scmdr cluster up`")
		}
		return nil
	}
	v := &formVals{TTL: 24 * time.Hour, Create: true, Core: make([]string, len(p.Core)), Gateway: "portus"}
	f.vals = v
	v.Name = m.defaultName(p.Name)
	v.Source = m.suggestSource(p)

	var first []huh.Field
	first = append(first, huh.NewInput().Title("Name").
		Description("Becomes its namespace and URLs: sbx-NAME, NAME-app.<cluster domain>").
		Value(&v.Name).CharLimit(30).Validate(func(s string) error { return m.validateNewName(s) }))
	if p.Builds {
		first = append(first, huh.NewInput().Title("Source").
			Description("Your checkout of "+p.Name+": its images are built from here and its chart is taken from it. Empty runs the chart's own images").
			Placeholder("~/src/"+p.Name).Value(&v.Source).Validate(validateSource))
	}
	if len(p.Addons) > 0 {
		opts := make([]huh.Option[string], 0, len(p.Addons))
		for _, a := range p.Addons {
			label := a.Name
			if a.Description != "" {
				label += " — " + a.Description
			}
			opts = append(opts, huh.NewOption(label, a.Name))
		}
		// Title, description and every option: huh's own sizing shows one.
		first = append(first, huh.NewMultiSelect[string]().Title("Add-ons").
			Description("space toggles").Options(opts...).Value(&v.Addons).Height(len(opts)+2))
	}

	var second []huh.Field
	for i, c := range p.Core {
		v.Core[i] = c.Default
		opts := make([]huh.Option[string], 0, len(c.Modes))
		for _, mode := range c.Modes {
			opts = append(opts, huh.NewOption(mode+" — "+modeHelp(c.Service, mode), mode))
		}
		second = append(second, huh.NewSelect[string]().Title(c.Service).Options(opts...).Value(&v.Core[i]).Height(len(opts)+1))
	}
	v.Cluster = ready[0]
	if len(ready) > 1 {
		opts := make([]huh.Option[string], 0, len(ready))
		for _, c := range ready {
			g := m.clusterGateway(c)
			if g == "" {
				g = "no gateway yet"
			}
			opts = append(opts, huh.NewOption(c+" — "+g, c))
		}
		second = append(second, huh.NewSelect[string]().Title("Cluster").Options(opts...).Value(&v.Cluster).Height(len(opts)+1))
	}
	ttl := make([]huh.Option[time.Duration], 0, len(ttlChoices))
	for _, c := range ttlChoices {
		ttl = append(ttl, huh.NewOption(c.label, c.d))
	}
	groups := []*huh.Group{huh.NewGroup(first...).Title("New " + p.Name + " sandbox")}
	if len(second) > 0 {
		groups = append(groups, huh.NewGroup(second...).Title("Options"))
	}
	// A cluster with no gateway gets one with its first sandbox: the
	// Project's if it names one, else this choice.
	if p.Gateway == "" {
		groups = append(groups, huh.NewGroup(
			huh.NewSelect[string]().Title("Gateway").
				DescriptionFunc(func() string { return v.Cluster + " has no gateway yet; this sandbox installs it" }, &v.Cluster).
				Options(
					huh.NewOption("portus — Portus Gateway", "portus"),
					huh.NewOption("envoy — Envoy Gateway", "envoy"),
				).Value(&v.Gateway).Height(4),
		).WithHideFunc(func() bool { return m.clusterGateway(v.Cluster) != "" }))
	}
	groups = append(groups, huh.NewGroup(
		huh.NewSelect[time.Duration]().Title("Keep it for").
			Description("Then it is deleted, unless you deploy again or extend it").
			Options(ttl...).Value(&v.TTL).Height(len(ttl)+2),
		huh.NewConfirm().Title("Create it?").Affirmative("Create").Negative("Cancel").Value(&v.Create),
	).Title("Lifetime"))
	f.form = f.newHuh(m, groups...)
	return f.init(m)
}

// init starts the form and tells it the window's size, which it needs to
// lay out its fields.
func (f *newForm) init(m Model) tea.Cmd {
	cmd := f.form.Init()
	if m.width > 0 {
		_, c := f.form.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
		cmd = tea.Batch(cmd, c)
	}
	return cmd
}

// suggestSource is the checkout to offer for p: the one the user last
// built it from, else one an existing sandbox of p was built from, else the
// current directory when it is a checkout named after p.
func (m Model) suggestSource(p *Project) string {
	if !p.Builds {
		return ""
	}
	if p.Source != "" {
		return p.Source
	}
	var other string
	for _, r := range m.rows {
		st := m.details[r.Key()]
		if st == nil || st.d.Project != p.Name || st.d.Source == "" {
			continue
		}
		if r.Mine {
			return st.d.Source
		}
		other = st.d.Source
	}
	if other != "" {
		return other
	}
	if wd, err := os.Getwd(); err == nil && isGitRoot(wd) && strings.EqualFold(filepath.Base(wd), p.Name) {
		return wd
	}
	return ""
}

func modeHelp(svc, mode string) string {
	switch mode {
	case "tenant":
		return "its own space on the cluster's shared " + svc
	case "own":
		return "a private " + svc + " inside the sandbox"
	case "main":
		return "main's real data, read-only where possible"
	}
	return ""
}

func (f *newForm) newHuh(m Model, groups ...*huh.Group) *huh.Form {
	km := huh.NewDefaultKeyMap()
	km.Quit = key.NewBinding(key.WithKeys("esc", "ctrl+c"))
	stage := f.stage
	form := huh.NewForm(groups...).
		WithTheme(m.th.huh()).
		WithKeyMap(km).
		WithShowHelp(true).
		WithWidth(formWidth(m.width))
	form.SubmitCmd = func() tea.Msg { return formSubmitted{stage} }
	form.CancelCmd = func() tea.Msg { return formCancelled{} }
	return form
}

func formWidth(w int) int {
	if w <= 0 {
		return 72
	}
	return max(min(w-10, 84), 40)
}

func (f *newForm) resize(w, h int) tea.Cmd {
	f.width, f.height = w, h
	if f.form != nil {
		f.form = f.form.WithWidth(formWidth(w))
	}
	return nil
}

func (f *newForm) restyle(th *theme) {
	if f.form != nil {
		f.form = f.form.WithTheme(th.huh())
	}
}

func (m Model) updateForm(msg tea.Msg) (tea.Model, tea.Cmd) {
	f := m.form
	switch msg := msg.(type) {
	case formCancelled:
		m.screen, m.form = scrHome, nil
		return m, nil
	case formSubmitted:
		switch msg.stage {
		case formPickProject:
			return m, f.details(m)
		case formDetails:
			v := f.vals
			if !v.Create {
				m.screen, m.form = scrHome, nil
				return m, nil
			}
			n := NewSandbox{Project: f.proj.Name, Name: strings.TrimSpace(v.Name), Cluster: v.Cluster,
				Source: expandHome(strings.TrimSpace(v.Source)), Addons: v.Addons, TTL: v.TTL, Core: map[string]string{}}
			if f.proj.Gateway == "" && m.clusterGateway(v.Cluster) == "" {
				n.Gateway = v.Gateway
			}
			for i, c := range f.proj.Core {
				if v.Core[i] != c.Default {
					n.Core[c.Service] = v.Core[i]
				}
			}
			m.form = nil
			return m.startCreate(n)
		}
		return m, nil
	case tea.KeyPressMsg:
		if f.form == nil {
			if key.Matches(msg, kBack) || msg.String() == "q" {
				m.screen, m.form = scrHome, nil
				return m, nil
			}
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			return m, nil
		}
	}
	if f.form == nil {
		return m, nil
	}
	model, cmd := f.form.Update(msg)
	if hf, ok := model.(*huh.Form); ok {
		f.form = hf
	}
	return m, cmd
}

func (m Model) formView(w, h int) string {
	f := m.form
	if f == nil {
		return ""
	}
	var body string
	switch {
	case f.err != nil:
		body = m.th.badText.Render("Could not load your catalogues") + "\n\n" +
			m.th.dim.Width(formWidth(w)).Render(f.err.Error()) + "\n\n" + m.th.faintText.Render("esc goes back")
	case f.form == nil:
		body = m.spin.View() + m.th.dim.Render(" Reading your catalogues…")
	default:
		body = f.form.View()
	}
	// Once a Project is picked the form's own title names it.
	if f.stage != formDetails || f.form == nil {
		body = m.th.title.Render("New sandbox") + "\n\n" + body
	}
	card := m.th.cardFocus.Padding(1, 2).Render(body)
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Top, card)
}

// defaultName is <user>-<project>, made unique among existing sandboxes.
func (m Model) defaultName(project string) string {
	base := project
	// Cut the user part, not the Project's, so two Projects do not share a
	// name.
	if u := sanitize(m.user()); u != "" && len(project) < 19 {
		base = strings.Trim(u[:min(len(u), 19-len(project))], "-") + "-" + project
	}
	base = strings.Trim(trunc20(base), "-")
	name := base
	for i := 2; m.nameTaken(name); i++ {
		suffix := fmt.Sprintf("-%d", i)
		name = strings.Trim(trunc20(base[:max(min(len(base), 20-len(suffix)), 1)]), "-") + suffix
	}
	return name
}

func trunc20(s string) string {
	if len(s) > 20 {
		return s[:20]
	}
	return s
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '.', r == '_':
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func (m Model) nameTaken(name string) bool {
	for _, r := range m.rows {
		if r.Name == name {
			return true
		}
	}
	return false
}

func (m Model) validateNewName(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return errors.New("give it a name")
	}
	if m.be.ValidateName != nil {
		if err := m.be.ValidateName(s); err != nil {
			return err
		}
	}
	for _, r := range m.rows {
		if r.Name == s {
			return fmt.Errorf("%s already exists on %s: deploy it from the list instead", s, r.Cluster)
		}
	}
	return nil
}

// clusterGateway is the gateway cluster runs, "" for none yet.
func (m Model) clusterGateway(cluster string) string {
	for _, c := range m.clusters {
		if c.Name == cluster {
			return c.Gateway
		}
	}
	return ""
}

// readyClusters are the clusters a sandbox can go to: ready, and running
// gateway or none yet when one is named.
func (m Model) readyClusters(gateway string) []string {
	var out []string
	for _, c := range m.clusters {
		if c.Phase == "Ready" && (gateway == "" || c.Gateway == "" || c.Gateway == gateway) {
			out = append(out, c.Name)
		}
	}
	return out
}

func validateSource(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil // nothing is built: the chart's own images run
	}
	fi, err := os.Stat(expandHome(s))
	if err != nil {
		return fmt.Errorf("%s does not exist", s)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", s)
	}
	return nil
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func isGitRoot(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}
