// Package tui is k8scmdr's terminal UI: every sandbox on every cluster, a
// form to create one, live status and logs, and deploy, extend and delete,
// all through the same code as the CLI.
package tui

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type screen int

const (
	scrHome screen = iota
	scrDetail
	scrTask
	scrForm
)

// refreshEvery is how often the list and the open sandbox reload.
const refreshEvery = 5 * time.Second

type detailState struct {
	d    Detail
	err  error
	at   time.Time
	busy bool
}

type toast struct {
	text string
	bad  bool
	at   time.Time
}

// Model is the TUI's state.
type Model struct {
	be      Backend
	version string
	th      *theme
	width   int
	height  int
	spin    spinner.Model
	help    help.Model
	nextID  int

	clusters    []ClusterRow
	clustersErr error
	rows        []SandboxRow
	rowsErr     error
	loaded      bool
	// rowLoads is shared by every copy of the Model, so a slow cluster does
	// not pile loads up behind each other.
	rowLoads *rowLoads
	cursor   int
	details  map[string]*detailState

	screen screen
	sel    SandboxRow
	detail *detailView
	task   *task
	form   *newForm
	modal  *modal
	toast  toast
}

// New returns the TUI's model.
func New(version string, be Backend) Model {
	m := Model{be: be, version: version, details: map[string]*detailState{}, rowLoads: &rowLoads{}}
	m.setTheme(true)
	m.spin = spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(m.th.warnText))
	return m
}

func (m *Model) setTheme(dark bool) {
	m.th = newTheme(dark)
	m.help = help.New()
	m.help.ShortSeparator = m.th.faintText.Render(" · ")
	m.help.Styles.ShortKey = m.th.key
	m.help.Styles.ShortDesc = m.th.keyDesc
	m.help.Styles.ShortSeparator = m.th.faintText
	m.help.Styles.FullKey = m.th.key
	m.help.Styles.FullDesc = m.th.keyDesc
	m.help.Styles.FullSeparator = m.th.faintText
	m.spin.Style = m.th.warnText
}

// Run starts the TUI and blocks until the user quits.
func Run(version string, be Backend) error {
	m, err := tea.NewProgram(New(version, be)).Run()
	if mm, ok := m.(Model); ok {
		mm.stopLogs()
	}
	return err
}

type (
	clustersMsg struct {
		rows []ClusterRow
		err  error
	}
	rowsMsg struct {
		rows []SandboxRow
		err  error
	}
	detailMsg struct {
		key string
		d   Detail
		err error
	}
	tickMsg     struct{}
	extendedMsg struct {
		name string
		at   time.Time
		err  error
	}
	toastMsg struct {
		text string
		bad  bool
	}
)

func (m Model) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, m.loadClusters(), m.loadRows(), m.spin.Tick, tick())
}

func tick() tea.Cmd { return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return tickMsg{} }) }

func (m Model) loadClusters() tea.Cmd {
	if m.be.Clusters == nil {
		return nil
	}
	f := m.be.Clusters
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rows, err := f(ctx)
		return clustersMsg{rows, err}
	}
}

// rowLoads says whether the list is loading, and whether it must load
// again once that load ends.
type rowLoads struct{ running, again atomic.Bool }

// loadRows fetches the list. If a load is already running it loads once more
// when that one ends, since that load may have started before the change it
// is asked to show.
func (m Model) loadRows() tea.Cmd {
	if m.be.Sandboxes == nil {
		return nil
	}
	if !m.rowLoads.running.CompareAndSwap(false, true) {
		m.rowLoads.again.Store(true)
		return nil
	}
	f := m.be.Sandboxes
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rows, err := f(ctx)
		return rowsMsg{rows, err}
	}
}

// loadDetail fetches one sandbox's detail unless a fresh copy is cached or
// a load is already running.
func (m *Model) loadDetail(r SandboxRow, force bool) tea.Cmd {
	if m.be.Detail == nil || r.Name == "" {
		return nil
	}
	st := m.details[r.Key()]
	if st != nil && (st.busy || (!force && time.Since(st.at) < refreshEvery)) {
		return nil
	}
	if st == nil {
		st = &detailState{}
		m.details[r.Key()] = st
	}
	st.busy = true
	f, key := m.be.Detail, r.Key()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		d, err := f(ctx, r.Cluster, r.Name)
		return detailMsg{key, d, err}
	}
}

func (m Model) selected() (SandboxRow, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return SandboxRow{}, false
	}
	return m.rows[m.cursor], true
}

// target is the sandbox an action applies to: the open one, else the
// selected one.
func (m Model) target() (SandboxRow, bool) {
	if m.screen == scrDetail {
		return m.sel, true
	}
	return m.selected()
}

// user is the caller's name as the cluster knows it, once a sandbox of
// theirs shows it, else the Backend's.
func (m Model) user() string {
	for _, r := range m.rows {
		if r.Mine && r.Owner != "" {
			return r.Owner
		}
	}
	return m.be.User
}

func (m *Model) say(text string, bad bool) {
	m.toast = toast{text: text, bad: bad, at: time.Now()}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.BackgroundColorMsg:
		m.setTheme(msg.IsDark())
		if m.form != nil {
			m.form.restyle(m.th)
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.help.SetWidth(msg.Width)
		if m.detail != nil {
			m.detail.resize(m.bodySize())
		}
		if m.form != nil {
			m.form.resize(m.width, m.height)
			if m.form.form != nil {
				_, cmd := m.form.form.Update(msg)
				return m, cmd
			}
		}
		return m, nil
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case clustersMsg:
		m.clusters, m.clustersErr = msg.rows, msg.err
		return m, nil
	case rowsMsg:
		m.rowLoads.running.Store(false)
		var again tea.Cmd
		if m.rowLoads.again.Swap(false) {
			again = m.loadRows()
		}
		m.loaded = true
		m.rows, m.rowsErr = msg.rows, msg.err
		if m.cursor >= len(m.rows) {
			m.cursor = max(len(m.rows)-1, 0)
		}
		if r, ok := m.selected(); ok && m.screen == scrHome {
			return m, tea.Batch(again, m.loadDetail(r, false))
		}
		return m, again
	case detailMsg:
		st := m.details[msg.key]
		if st == nil {
			st = &detailState{}
			m.details[msg.key] = st
		}
		st.busy, st.at = false, time.Now()
		st.d, st.err = msg.d, msg.err
		if m.detail != nil && m.sel.Key() == msg.key {
			m.detail.setDetail(m.th, st)
		}
		return m, nil
	case tickMsg:
		cmds := []tea.Cmd{tick()}
		if !m.toast.at.IsZero() && time.Since(m.toast.at) > 6*time.Second {
			m.toast = toast{}
		}
		switch m.screen {
		case scrHome:
			if !m.rowLoads.running.Load() {
				cmds = append(cmds, m.loadRows())
			}
			if r, ok := m.selected(); ok {
				cmds = append(cmds, m.loadDetail(r, true))
			}
		case scrDetail:
			cmds = append(cmds, m.loadDetail(m.sel, true))
		}
		return m, tea.Batch(cmds...)
	case extendedMsg:
		if msg.err != nil {
			m.say("Could not extend "+msg.name+": "+firstLine(msg.err.Error()), true)
		} else {
			m.say(fmt.Sprintf("✓ %s is kept until %s", msg.name, clock(msg.at)), false)
		}
		cmds := []tea.Cmd{m.loadRows()}
		if r, ok := m.target(); ok {
			cmds = append(cmds, m.loadDetail(r, true))
		}
		return m, tea.Batch(cmds...)
	case toastMsg:
		m.say(msg.text, msg.bad)
		return m, nil
	case streamLines:
		return m.onStreamLines(msg)
	case streamDone:
		return m.onStreamDone(msg)
	case projectsMsg:
		if m.form == nil {
			return m, nil
		}
		return m, m.form.onProjects(msg, m)
	}

	if m.screen == scrForm && m.form != nil && m.modal == nil {
		return m.updateForm(msg)
	}
	if k, ok := msg.(tea.KeyPressMsg); ok {
		return m.onKey(k)
	}
	if m.screen == scrDetail && m.detail != nil {
		return m, m.detail.update(msg)
	}
	return m, nil
}

func (m Model) onStreamLines(msg streamLines) (tea.Model, tea.Cmd) {
	switch {
	case m.task != nil && m.task.stream != nil && m.task.stream.id == msg.id:
		for _, l := range msg.lines {
			m.task.add(l)
		}
		return m, m.task.stream.next()
	case m.detail != nil && m.detail.logs != nil && m.detail.logs.id == msg.id:
		m.detail.addLogs(m.th, msg.lines)
		return m, m.detail.logs.next()
	}
	return m, nil
}

func (m Model) onStreamDone(msg streamDone) (tea.Model, tea.Cmd) {
	switch {
	case m.task != nil && m.task.stream != nil && m.task.stream.id == msg.id:
		m.task.finish(msg.val, msg.err)
		t := m.task
		cmds := []tea.Cmd{m.loadRows()}
		if m.screen != scrTask {
			// It finished in the background: say how it went.
			if msg.err != nil {
				m.say(fmt.Sprintf("✕ %s failed — press t to see why", t.verb()), true)
			} else {
				m.say("✓ "+t.doneText(), false)
			}
		}
		if t.kind == taskDelete && msg.err == nil {
			delete(m.details, t.target.Key())
			if m.screen == scrDetail && m.sel.Key() == t.target.Key() {
				m.stopLogs()
				m.screen, m.detail = scrHome, nil
			}
		} else if t.target.Name != "" {
			cmds = append(cmds, m.loadDetail(t.target, true))
		}
		return m, tea.Batch(cmds...)
	case m.detail != nil && m.detail.logs != nil && m.detail.logs.id == msg.id:
		m.detail.logsEnded(msg.err)
	}
	return m, nil
}

func (m Model) onKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.modal != nil {
		return m.modalKey(k)
	}
	switch {
	case k.String() == "ctrl+c":
		if m.task != nil && m.task.running() {
			m.modal = quitModal(m.task)
			return m, nil
		}
		m.stopLogs()
		return m, tea.Quit
	case key.Matches(k, kHelp):
		m.modal = &modal{kind: modalHelp}
		return m, nil
	}
	switch m.screen {
	case scrHome:
		return m.homeKey(k)
	case scrDetail:
		return m.detailKey(k)
	case scrTask:
		return m.taskKey(k)
	}
	return m, nil
}

// globalAction handles the keys that act on a sandbox from both the list
// and its screen.
func (m Model) globalAction(k tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	r, ok := m.target()
	switch {
	case key.Matches(k, kQuit):
		if m.task != nil && m.task.running() {
			m.modal = quitModal(m.task)
			return m, nil, true
		}
		m.stopLogs()
		return m, tea.Quit, true
	case key.Matches(k, kNew):
		mm, cmd := m.openForm()
		return mm, cmd, true
	case key.Matches(k, kTask):
		if m.task != nil {
			m.screen = scrTask
		}
		return m, nil, true
	case !ok:
		return m, nil, false
	case key.Matches(k, kDeploy):
		mm, cmd := m.startDeploy(r)
		return mm, cmd, true
	case key.Matches(k, kExtend):
		if m.be.Extend != nil {
			m.modal = extendModal(r)
		}
		return m, nil, true
	case key.Matches(k, kDelete):
		if m.be.Down != nil {
			m.modal = &modal{kind: modalDelete, target: r}
		}
		return m, nil, true
	case key.Matches(k, kBrowse):
		return m, m.openURL(r), true
	case key.Matches(k, kCopy):
		return m, m.copyLogin(r), true
	}
	return m, nil, false
}

func (m Model) openURL(r SandboxRow) tea.Cmd {
	st := m.details[r.Key()]
	if st == nil || len(st.d.URLs) == 0 || m.be.OpenURL == nil {
		return func() tea.Msg { return toastMsg{r.Name + " has no URL yet", true} }
	}
	u, f := st.d.URLs[0], m.be.OpenURL
	return func() tea.Msg {
		if err := f(u); err != nil {
			return toastMsg{"Could not open " + u + ": " + err.Error(), true}
		}
		return toastMsg{"Opened " + u, false}
	}
}

func (m Model) copyLogin(r SandboxRow) tea.Cmd {
	st := m.details[r.Key()]
	if st == nil || st.d.Login == nil {
		return func() tea.Msg { return toastMsg{r.Name + " has no login to copy", true} }
	}
	pw, email := st.d.Login.Password, st.d.Login.Email
	if m.be.Copy == nil {
		return tea.Batch(tea.SetClipboard(pw), func() tea.Msg { return toastMsg{"Copied the password for " + email, false} })
	}
	f := m.be.Copy
	return func() tea.Msg {
		if err := f(pw); err != nil {
			return toastMsg{"Could not copy: " + err.Error(), true}
		}
		return toastMsg{"Copied the password for " + email, false}
	}
}

func (m Model) extend(r SandboxRow, d time.Duration) tea.Cmd {
	f := m.be.Extend
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		at, err := f(ctx, r.Cluster, r.Name, d)
		return extendedMsg{r.Name, at, err}
	}
}

func (m *Model) stopLogs() {
	if m.detail != nil {
		m.detail.stopLogs()
	}
}

func (m *Model) newID() int {
	m.nextID++
	return m.nextID
}

// bodySize is the room between the header and the footer.
func (m Model) bodySize() (int, int) {
	w, h := m.width, m.height
	if w <= 0 {
		w = 100
	}
	if h <= 0 {
		h = 30
	}
	return w, max(h-4, 5)
}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "k8scmdr"
	return v
}

func (m Model) render() string {
	w, h := m.bodySize()
	var body string
	switch m.screen {
	case scrHome:
		body = m.homeView(w, h)
	case scrDetail:
		body = m.detailScreen(w, h)
	case scrTask:
		body = m.taskView(w, h)
	case scrForm:
		body = m.formView(w, h)
	}
	body = lipgloss.NewStyle().Height(h).MaxHeight(h).Render(body)
	screen := lipgloss.JoinVertical(lipgloss.Left, m.header(w), "", body, m.footer(w))
	if m.modal != nil {
		screen = m.overlay(screen, m.modalView())
	}
	return clip(screen, m.width, m.height)
}

// clip cuts s to w columns and h rows. A line the terminal wraps, or a row
// past its bottom, scrolls the screen and leaves the previous frame's
// remains behind.
func clip(s string, w, h int) string {
	if w <= 0 || h <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for i, l := range lines {
		if ansi.StringWidth(l) > w {
			lines[i] = ansi.Truncate(l, w, "")
		}
	}
	return strings.Join(lines, "\n")
}

// overlay draws box over the middle of base.
func (m Model) overlay(base, box string) string {
	w, h := m.bodySize()
	h += 4
	x := max((w-lipgloss.Width(box))/2, 0)
	y := max((h-lipgloss.Height(box))/2, 0)
	return lipgloss.NewCompositor(
		lipgloss.NewLayer(base),
		lipgloss.NewLayer(box).X(x).Y(y).Z(1),
	).Render()
}

func (m Model) header(w int) string {
	left := m.th.brand.Render("◆ k8scmdr") + " " + m.th.faintText.Render(m.version)
	var pills []string
	for _, c := range m.clusters {
		g, st := "●", m.th.okText
		if c.Phase != "Ready" {
			g, st = "◐", m.th.warnText
		}
		pills = append(pills, st.Render(g)+" "+m.th.text.Render(c.Name)+m.th.faintText.Render(" "+c.Region))
	}
	if m.clustersErr != nil {
		pills = append(pills, m.th.badText.Render("clusters: "+trunc(firstLine(m.clustersErr.Error()), 40)))
	}
	if u := m.user(); u != "" {
		pills = append(pills, m.th.dim.Render(u))
	}
	right := strings.Join(pills, m.th.faintText.Render("  │  "))
	gap := max(w-lipgloss.Width(left)-lipgloss.Width(right)-1, 1)
	return left + strings.Repeat(" ", gap) + right
}

func (m Model) footer(w int) string {
	var line string
	switch {
	case m.toast.text != "" && m.toast.bad:
		line = m.th.badText.Render(trunc(m.toast.text, w))
	case m.toast.text != "":
		line = m.th.okText.Render(trunc(m.toast.text, w))
	case m.task != nil && m.task.running() && m.screen != scrTask:
		line = m.spin.View() + " " + m.th.text.Render(m.task.title) +
			m.th.dim.Render(" · "+short(time.Since(m.task.started))+" · press t to watch")
	}
	return line + "\n" + m.help.View(m.keys())
}

func (m Model) keys() keyMap {
	switch m.screen {
	case scrDetail:
		return m.detailKeys()
	case scrTask:
		return m.taskKeys()
	case scrForm:
		return keyMap{short: []key.Binding{bind([]string{"tab"}, "tab/enter", "next"), bind([]string{"shift+tab"}, "shift+tab", "back"), bind([]string{"esc"}, "esc", "cancel")}}
	}
	return m.homeKeys()
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}
