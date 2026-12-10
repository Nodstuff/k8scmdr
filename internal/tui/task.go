package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type taskKind int

const (
	taskCreate taskKind = iota
	taskDeploy
	taskDelete
)

type stepState int

const (
	stepRunning stepState = iota
	stepDone
	stepFailed
)

type step struct {
	name    string
	note    string
	state   stepState
	started time.Time
	took    time.Duration
}

// task is a create, deploy or delete running in the background. Its
// output's "→ " lines become a checklist; the rest is shown as a tail.
type task struct {
	kind    taskKind
	title   string
	target  SandboxRow
	stream  *stream
	started time.Time
	ended   time.Time
	steps   []step
	tail    []string
	done    bool
	err     error
	res     *Deployed
}

func (t *task) running() bool { return t != nil && !t.done }

func (t *task) verb() string {
	switch t.kind {
	case taskCreate:
		return "creating " + t.target.Name
	case taskDelete:
		return "deleting " + t.target.Name
	}
	return "deploying " + t.target.Name
}

func (t *task) doneText() string {
	switch t.kind {
	case taskCreate:
		return t.target.Name + " is up"
	case taskDelete:
		return t.target.Name + " is gone"
	}
	return t.target.Name + " is deployed"
}

const tailLines = 400

// add files one line of output.
func (t *task) add(line string) {
	trimmed := strings.TrimSpace(line)
	cur := t.current()
	switch {
	case strings.HasPrefix(trimmed, "→ "):
		t.closeStep()
		t.steps = append(t.steps, step{name: strings.TrimPrefix(trimmed, "→ "), started: time.Now()})
	case strings.HasPrefix(trimmed, "✓ ") && cur != nil:
		cur.note = strings.TrimPrefix(trimmed, "✓ ")
		t.closeStep()
	case strings.HasPrefix(trimmed, "waiting for ") && cur != nil:
		cur.note = trimmed
	case trimmed != "":
		t.tail = append(t.tail, line)
		if len(t.tail) > tailLines {
			t.tail = t.tail[len(t.tail)-tailLines:]
		}
	}
}

func (t *task) current() *step {
	if n := len(t.steps); n > 0 && t.steps[n-1].state == stepRunning {
		return &t.steps[n-1]
	}
	return nil
}

func (t *task) closeStep() {
	if s := t.current(); s != nil {
		s.state, s.took = stepDone, time.Since(s.started)
	}
}

func (t *task) finish(val any, err error) {
	t.done, t.err, t.ended = true, err, time.Now()
	if s := t.current(); s != nil {
		if err != nil {
			s.state, s.took = stepFailed, time.Since(s.started)
		} else {
			t.closeStep()
		}
	}
	if d, ok := val.(Deployed); ok && err == nil {
		t.res = &d
	}
}

// startTask runs f as the TUI's one background task and shows it.
func (m Model) startTask(kind taskKind, title string, target SandboxRow, f func(ctx context.Context, w *lineWriter) (any, error)) (Model, tea.Cmd) {
	if m.task.running() {
		m.say("Wait for "+m.task.verb()+" to finish first (t shows it)", true)
		return m, nil
	}
	// Not tied to the screen: leaving it must not stop a half-done deploy.
	s, cmd := startStream(context.Background(), m.newID(), f)
	m.task = &task{kind: kind, title: title, target: target, stream: s, started: time.Now()}
	m.screen = scrTask
	return m, cmd
}

func (m Model) startDeploy(r SandboxRow) (Model, tea.Cmd) {
	if m.be.Deploy == nil {
		return m, nil
	}
	f := m.be.Deploy
	return m.startTask(taskDeploy, "Deploying "+r.Name+" on "+r.Cluster, r, func(ctx context.Context, w *lineWriter) (any, error) {
		return f(ctx, r.Cluster, r.Name, w)
	})
}

func (m Model) startDelete(r SandboxRow) (Model, tea.Cmd) {
	f := m.be.Down
	return m.startTask(taskDelete, "Deleting "+r.Name+" on "+r.Cluster, r, func(ctx context.Context, w *lineWriter) (any, error) {
		return nil, f(ctx, r.Cluster, r.Name, w)
	})
}

func (m Model) startCreate(n NewSandbox) (Model, tea.Cmd) {
	f := m.be.Create
	r := SandboxRow{Cluster: n.Cluster, Name: n.Name, Project: n.Project}
	return m.startTask(taskCreate, "Creating "+n.Name+" on "+n.Cluster, r, func(ctx context.Context, w *lineWriter) (any, error) {
		return f(ctx, n, w)
	})
}

func (m Model) taskKeys() keyMap {
	t := m.task
	var short []key.Binding
	switch {
	case t == nil:
	case t.running():
		short = []key.Binding{bind([]string{"esc"}, "esc", "keep it running and go back"), kHelp}
	case t.err == nil && t.kind != taskDelete:
		short = []key.Binding{bind([]string{"enter"}, "enter", "open sandbox"), kBrowse, kCopy, kBack}
	default:
		short = []key.Binding{kBack, kQuit}
	}
	return keyMap{short: short, full: [][]key.Binding{short}}
}

func (m Model) taskKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	t := m.task
	switch {
	case key.Matches(k, kBack):
		m.screen = scrHome
		if t != nil && t.done {
			m.task = nil
		}
		return m, m.loadRows()
	case key.Matches(k, kQuit):
		if t.running() {
			m.modal = quitModal(t)
			return m, nil
		}
		return m, tea.Quit
	}
	if t == nil || !t.done || t.err != nil || t.kind == taskDelete {
		return m, nil
	}
	r := t.target
	switch {
	case key.Matches(k, kOpen):
		m.task = nil
		return m.openDetail(r, false)
	case key.Matches(k, kBrowse):
		if t.res != nil && len(t.res.URLs) > 0 && m.be.OpenURL != nil {
			u, f := t.res.URLs[0], m.be.OpenURL
			return m, func() tea.Msg {
				if err := f(u); err != nil {
					return toastMsg{"Could not open " + u + ": " + err.Error(), true}
				}
				return toastMsg{"Opened " + u, false}
			}
		}
	case key.Matches(k, kCopy):
		if t.res != nil && t.res.Login != nil {
			m.details[r.Key()] = &detailState{d: Detail{Login: t.res.Login, URLs: t.res.URLs}, at: time.Now()}
			return m, m.copyLogin(r)
		}
	}
	return m, nil
}

func (m Model) taskView(w, h int) string {
	t := m.task
	if t == nil {
		return ""
	}
	cardW := min(w, 110)
	inner := cardW - 4

	var b strings.Builder
	elapsed := time.Since(t.started)
	if t.done {
		elapsed = t.ended.Sub(t.started)
	}
	var icon string
	switch {
	case !t.done:
		icon = m.spin.View()
	case t.err != nil:
		icon = m.th.badText.Render("✕")
	default:
		icon = m.th.okText.Render("✓")
	}
	b.WriteString(icon + " " + m.th.title.Render(t.title) + m.th.faintText.Render("  "+short(elapsed)) + "\n\n")

	for _, s := range t.steps {
		var g string
		dur := ""
		switch s.state {
		case stepRunning:
			g = m.spin.View()
			dur = took(time.Since(s.started))
		case stepDone:
			g = m.th.okText.Render("✓")
			dur = took(s.took)
		case stepFailed:
			g = m.th.badText.Render("✕")
			dur = took(s.took)
		}
		name := m.th.text.Render(trunc(s.name, inner-14))
		if s.state == stepDone {
			label := s.name
			if s.note != "" {
				label = s.note
			}
			name = m.th.dim.Render(trunc(label, inner-14))
		}
		line := g + " " + name
		gap := max(inner-lipgloss.Width(line)-lipgloss.Width(dur), 1)
		b.WriteString(line + strings.Repeat(" ", gap) + m.th.faintText.Render(dur) + "\n")
		if s.note != "" && s.state == stepRunning {
			b.WriteString("  " + m.th.warnText.Render(trunc(s.note, inner-2)) + "\n")
		}
	}

	switch {
	case t.done && t.err != nil:
		b.WriteString("\n" + m.th.badText.Width(inner).Render(t.err.Error()) + "\n")
	case t.done && t.res != nil:
		b.WriteString("\n" + m.resultCard(t, inner))
	case t.done && t.kind == taskDelete:
		b.WriteString("\n" + m.th.okText.Render(t.target.Name+" and everything it had are gone.") + "\n")
	}
	head := m.th.cardFocus.Width(cardW).Render(strings.TrimRight(b.String(), "\n"))

	// The raw output, as much as fits.
	room := h - lipgloss.Height(head) - 3
	if room >= 3 && len(t.tail) > 0 {
		lines := t.tail[max(len(t.tail)-room, 0):]
		var out []string
		for _, l := range lines {
			out = append(out, m.th.faintText.Render(trunc(l, inner)))
		}
		head += "\n" + m.th.card.Width(cardW).Render(m.th.dim.Render("Output")+"\n"+strings.Join(out, "\n"))
	}
	return head
}

func (m Model) resultCard(t *task, inner int) string {
	r := t.res
	var b strings.Builder
	for i, u := range r.URLs {
		label := "URL"
		if i > 0 {
			label = ""
		}
		b.WriteString(m.th.label.Render(label) + m.th.infoText.Render(trunc(u, inner-9)) + "\n")
	}
	if r.Login != nil {
		b.WriteString(m.th.label.Render("Login") + m.th.text.Render(r.Login.Email) + "\n")
		b.WriteString(m.th.label.Render("Password") + m.th.faintText.Render("••••••••") + m.th.dim.Render("  c copies it") + "\n")
	}
	if !r.ExpiresAt.IsZero() {
		b.WriteString(m.th.label.Render("Expires") + m.th.expiry(r.ExpiresAt) + m.expiryClock(r.ExpiresAt) + "\n")
	}
	return fmt.Sprint(b.String())
}
