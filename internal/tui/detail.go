package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	tabOverview = iota
	tabLogs
)

// maxLogLines is how many log lines a sandbox's screen keeps.
const maxLogLines = 5000

// detailView is one sandbox's screen: an overview and its logs.
type detailView struct {
	tab    int
	width  int
	height int
	over   viewport.Model
	st     *detailState

	logs      *stream
	cancel    context.CancelFunc
	logLines  []string // raw, "pod/container │ text"
	logPods   []string // pods seen, in order
	podFilter string   // "" is every pod
	follow    bool
	logVP     viewport.Model
	logErr    string
}

func newDetailView(w, h int) *detailView {
	d := &detailView{follow: true}
	d.over = viewport.New()
	d.logVP = viewport.New()
	d.resize(w, h)
	return d
}

func (d *detailView) resize(w, h int) {
	d.width, d.height = w, h
	// A tab bar above, a status line below the logs.
	d.over.SetWidth(w)
	d.over.SetHeight(max(h-2, 3))
	d.logVP.SetWidth(w - 4)
	d.logVP.SetHeight(max(h-5, 3))
}

func (d *detailView) setDetail(th *theme, st *detailState) {
	d.st = st
}

func (d *detailView) stopLogs() {
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
	d.logs = nil
}

func (m Model) openDetail(r SandboxRow, logs bool) (tea.Model, tea.Cmd) {
	m.stopLogs()
	m.sel, m.screen = r, scrDetail
	w, h := m.bodySize()
	m.detail = newDetailView(w, h)
	m.detail.st = m.details[r.Key()]
	cmds := []tea.Cmd{m.loadDetail(r, true)}
	if logs {
		m.detail.tab = tabLogs
		cmds = append(cmds, m.startLogs())
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) startLogs() tea.Cmd {
	if m.be.Logs == nil || m.detail == nil || m.detail.logs != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	f, r := m.be.Logs, m.sel
	s, cmd := startStream(ctx, m.newID(), func(ctx context.Context, w *lineWriter) (any, error) {
		return nil, f(ctx, r.Cluster, r.Name, w)
	})
	m.detail.logs, m.detail.cancel = s, cancel
	m.detail.logLines, m.detail.logPods, m.detail.logErr = nil, nil, ""
	return cmd
}

func (d *detailView) addLogs(th *theme, lines []string) {
	for _, l := range lines {
		if pod, _, ok := strings.Cut(l, " │ "); ok {
			pod = strings.TrimSpace(pod)
			if !slices.Contains(d.logPods, pod) {
				d.logPods = append(d.logPods, pod)
			}
		}
	}
	d.logLines = append(d.logLines, lines...)
	if len(d.logLines) > maxLogLines {
		d.logLines = d.logLines[len(d.logLines)-maxLogLines:]
	}
	d.renderLogs(th)
}

func (d *detailView) logsEnded(err error) {
	d.logs = nil
	if err != nil && err != context.Canceled {
		d.logErr = firstLine(err.Error())
	} else {
		d.logErr = "the log stream ended"
	}
}

// renderLogs fills the log viewport: each pod in its own colour, filtered.
func (d *detailView) renderLogs(th *theme) {
	w := d.logVP.Width()
	var out []string
	for _, l := range d.logLines {
		pod, text, ok := strings.Cut(l, " │ ")
		if !ok {
			out = append(out, th.dim.Render(trunc(l, w)))
			continue
		}
		pod = strings.TrimSpace(pod)
		if d.podFilter != "" && pod != d.podFilter {
			continue
		}
		prefix := ""
		if d.podFilter == "" {
			prefix = th.podColor(pod).Render(shortPod(pod)) + th.faintText.Render(" │ ")
		}
		out = append(out, prefix+th.text.Render(trunc(text, max(w-lipgloss.Width(prefix), 10))))
	}
	d.logVP.SetContentLines(out)
	if d.follow {
		d.logVP.GotoBottom()
	}
}

// shortPod drops a pod's ReplicaSet hash: myapp-7c84f-n7lnn/app is
// shown as myapp…n7lnn/app.
func shortPod(p string) string {
	name, ctr, _ := strings.Cut(p, "/")
	parts := strings.Split(name, "-")
	if len(parts) >= 3 && len(parts[len(parts)-2]) >= 8 {
		name = strings.Join(parts[:len(parts)-2], "-") + "-" + parts[len(parts)-1]
	}
	s := name
	if ctr != "" && !strings.HasPrefix(name, ctr) {
		s += "/" + ctr
	}
	return pad(s, 28)
}

func (d *detailView) update(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	if d.tab == tabLogs {
		d.logVP, cmd = d.logVP.Update(msg)
		d.follow = d.logVP.AtBottom()
	} else {
		d.over, cmd = d.over.Update(msg)
	}
	return cmd
}

func (m Model) detailKeys() keyMap {
	short := []key.Binding{kTab, kDeploy, kExtend, kDelete, kBrowse, kCopy, kBack, kHelp}
	if m.detail != nil && m.detail.tab == tabLogs {
		short = []key.Binding{kTab, kFollow, kPod, kTop, kBottom, kDeploy, kBack, kHelp}
	}
	return keyMap{short: short, full: [][]key.Binding{
		{kTab, kLogs, kFollow, kPod, kTop, kBottom},
		{kDeploy, kExtend, kDelete, kNew},
		{kBrowse, kCopy, kTask, kRefresh},
		{kBack, kHelp, kQuit},
	}}
}

func (m Model) detailKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if mm, cmd, ok := m.globalAction(k); ok {
		return mm, cmd
	}
	d := m.detail
	switch {
	case key.Matches(k, kBack):
		m.stopLogs()
		m.screen, m.detail = scrHome, nil
		return m, m.loadRows()
	case key.Matches(k, kTab):
		if d.tab == tabOverview {
			d.tab = tabLogs
			return m, m.startLogs()
		}
		d.tab = tabOverview
		return m, nil
	case key.Matches(k, kLogs):
		d.tab = tabLogs
		return m, m.startLogs()
	case key.Matches(k, kRefresh):
		cmds := []tea.Cmd{m.loadDetail(m.sel, true)}
		if d.tab == tabLogs && d.logs == nil {
			cmds = append(cmds, m.startLogs())
		}
		return m, tea.Batch(cmds...)
	}
	if d.tab == tabLogs {
		switch {
		case key.Matches(k, kFollow):
			d.follow = !d.follow
			if d.follow {
				d.logVP.GotoBottom()
			}
			return m, nil
		case key.Matches(k, kPod):
			d.podFilter = nextPod(d.logPods, d.podFilter)
			d.renderLogs(m.th)
			return m, nil
		case key.Matches(k, kTop):
			d.follow = false
			d.logVP.GotoTop()
			return m, nil
		case key.Matches(k, kBottom):
			d.follow = true
			d.logVP.GotoBottom()
			return m, nil
		}
	}
	return m, d.update(k)
}

// nextPod cycles the filter: every pod, then each in turn.
func nextPod(pods []string, cur string) string {
	if len(pods) == 0 {
		return ""
	}
	if cur == "" {
		return pods[0]
	}
	i := slices.Index(pods, cur)
	if i < 0 || i == len(pods)-1 {
		return ""
	}
	return pods[i+1]
}

func (m Model) detailScreen(w, h int) string {
	d := m.detail
	if d == nil {
		return ""
	}
	r := m.sel
	if st := m.details[r.Key()]; st != nil {
		d.st = st
	}
	// Breadcrumb and tabs.
	g, gs := m.th.phase(m.phaseOf(r))
	crumb := m.th.dim.Render("Sandboxes › ") + m.th.title.Render(r.Name) + "  " + gs.Render(g+" "+m.phaseOf(r)) +
		m.th.faintText.Render("  "+r.Project+" on "+r.Cluster)
	tabs := []string{"Overview", "Logs"}
	var bar []string
	for i, t := range tabs {
		if i == d.tab {
			bar = append(bar, m.th.tabOn.Render(t))
		} else {
			bar = append(bar, m.th.tabOff.Render(t))
		}
	}
	gap := max(w-lipgloss.Width(crumb)-lipgloss.Width(strings.Join(bar, ""))-1, 1)
	top := crumb + strings.Repeat(" ", gap) + strings.Join(bar, "")

	var body string
	if d.tab == tabOverview {
		d.over.SetContent(m.overview(w))
		body = d.over.View()
	} else {
		body = m.logsView(w, h-2)
	}
	return top + "\n\n" + body
}

// phaseOf is the sandbox's phase from the latest list.
func (m Model) phaseOf(r SandboxRow) string {
	for _, x := range m.rows {
		if x.Key() == r.Key() {
			return x.Phase
		}
	}
	return r.Phase
}

func (m Model) overview(w int) string {
	st := m.detail.st
	switch {
	case st == nil || st.at.IsZero():
		if st != nil && st.err != nil {
			return m.th.badText.Render(st.err.Error())
		}
		return m.spin.View() + m.th.dim.Render(" loading…")
	}
	d := st.d
	wide := w >= 110
	colW := w
	if wide {
		colW = (w - 1) / 2
	}
	inner := colW - 4

	// About: how to reach it.
	var a strings.Builder
	a.WriteString(m.th.title.Render("Access") + "\n")
	if len(d.URLs) == 0 {
		a.WriteString(m.th.faintText.Render("No URLs: the chart has no HTTPRoutes.") + "\n")
	}
	for _, u := range d.URLs {
		a.WriteString(m.th.infoText.Render(trunc(u, inner)) + "\n")
	}
	if d.Login != nil {
		a.WriteString("\n" + m.th.label.Render("Login") + m.th.text.Render(trunc(d.Login.Email, inner-9)) + "\n")
		a.WriteString(m.th.label.Render("Password") + m.th.faintText.Render("••••••••") + m.th.dim.Render("  c copies it") + "\n")
	}
	a.WriteString("\n" + m.th.label.Render("Expires") + m.th.expiry(d.ExpiresAt) + m.expiryClock(d.ExpiresAt) + m.th.dim.Render("  e extends") + "\n")
	if d.Project != "" {
		a.WriteString(m.th.label.Render("Project") + m.th.text.Render(d.Project) + "\n")
	}
	if len(d.Addons) > 0 {
		a.WriteString(m.th.label.Render("Add-ons") + m.th.text.Render(trunc(strings.Join(d.Addons, ", "), inner-9)) + "\n")
	}
	if d.Source != "" {
		a.WriteString(m.th.label.Render("Source") + m.th.dim.Render(trunc(d.Source, inner-9)) + "\n")
	}
	access := m.th.card.Width(colW).Render(strings.TrimRight(a.String(), "\n"))

	// Workloads: a bar each.
	var wl strings.Builder
	wl.WriteString(m.th.title.Render("Workloads") + "\n")
	nameW := max(inner-16, 10)
	for _, x := range d.Workloads {
		var state string
		switch {
		case x.Kind == "Job" && x.Failed:
			state = m.th.badText.Render("✕ failed")
		case x.Kind == "Job" && x.Done:
			state = m.th.okText.Render("✓ done")
		case x.Kind == "Job":
			state = m.th.warnText.Render("◐ running")
		default:
			state = m.bar(x.Ready, x.Want)
		}
		kind := strings.ToLower(x.Kind)
		wl.WriteString(m.th.faintText.Render(pad(kind, 12)) + m.th.text.Render(pad(x.Name, nameW-12)) + " " + state + "\n")
	}
	if len(d.Workloads) == 0 {
		wl.WriteString(m.th.faintText.Render("none") + "\n")
	}
	workloads := m.th.card.Width(colW).Render(strings.TrimRight(wl.String(), "\n"))

	// Pods.
	var pb strings.Builder
	pb.WriteString(m.th.title.Render("Pods") + "\n")
	podW := max(min(w-36, 48), 16)
	for _, p := range d.Pods {
		g, gs := "●", m.th.okText
		switch {
		case p.Job && p.Phase == "Succeeded":
			g, gs = "✓", m.th.faintText
		case p.Problem != "":
			g, gs = "●", m.th.badText
		case !p.Ready:
			g, gs = "◐", m.th.warnText
		}
		line := gs.Render(g) + " " + m.th.text.Render(pad(p.Name, podW)) + " " + m.th.dim.Render(pad(p.Phase, 10))
		if p.Restarts > 0 {
			line += m.th.warnText.Render(pad(fmt.Sprintf("↻ %d", p.Restarts), 6))
		} else {
			line += pad("", 6)
		}
		if p.Problem != "" {
			line += " " + m.th.badText.Render(trunc(p.Problem, max(w-podW-30, 10)))
		}
		pb.WriteString(line + "\n")
	}
	if len(d.Pods) == 0 {
		pb.WriteString(m.th.faintText.Render("none") + "\n")
	}
	pods := m.th.card.Width(w).Render(strings.TrimRight(pb.String(), "\n"))

	out := lipgloss.JoinVertical(lipgloss.Left, access, workloads)
	if wide {
		out = lipgloss.JoinHorizontal(lipgloss.Top, access, " ", workloads)
	}
	out += "\n" + pods
	if len(d.Events) > 0 {
		var eb strings.Builder
		eb.WriteString(m.th.title.Render("Recent warnings") + "\n")
		for _, e := range d.Events {
			eb.WriteString(m.th.warnText.Render("⚠ ") + m.th.dim.Render(trunc(oneLine(e), w-6)) + "\n")
		}
		out += "\n" + m.th.card.Width(w).Render(strings.TrimRight(eb.String(), "\n"))
	}
	if st.err != nil {
		out += "\n" + m.th.badText.Render("Refresh failed: "+firstLine(st.err.Error()))
	}
	return out
}

// bar draws ready of want as a short gauge.
func (m Model) bar(ready, want int) string {
	const n = 8
	if want <= 0 {
		return m.th.faintText.Render(strings.Repeat("▱", n) + " 0/0")
	}
	full := ready * n / want
	st := m.th.okText
	if ready < want {
		st = m.th.warnText
	}
	return st.Render(strings.Repeat("▰", full)) + m.th.faintText.Render(strings.Repeat("▱", n-full)) +
		m.th.dim.Render(fmt.Sprintf(" %d/%d", ready, want))
}

func (m Model) logsView(w, h int) string {
	d := m.detail
	var status []string
	switch {
	case d.logs != nil && d.follow:
		status = append(status, m.th.okText.Render("● following"))
	case d.logs != nil:
		status = append(status, m.th.warnText.Render("❚❚ paused")+m.th.dim.Render(" (f follows)"))
	case d.logErr != "":
		status = append(status, m.th.badText.Render("■ "+d.logErr)+m.th.dim.Render(" (r restarts)"))
	default:
		status = append(status, m.spin.View()+m.th.dim.Render(" connecting…"))
	}
	if d.podFilter == "" {
		status = append(status, m.th.dim.Render(fmt.Sprintf("all %s", plural(len(d.logPods), "container", "containers"))))
	} else {
		status = append(status, m.th.podColor(d.podFilter).Render(d.podFilter))
	}
	status = append(status, m.th.faintText.Render(plural(len(d.logLines), "line", "lines")))
	head := strings.Join(status, m.th.faintText.Render("  ·  "))
	body := d.logVP.View()
	if len(d.logLines) == 0 {
		body = m.th.faintText.Render("Waiting for log lines…")
	}
	return m.th.card.Width(w).Height(h).Render(head + "\n" + body)
}
