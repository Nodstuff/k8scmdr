package tui

import (
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type modalKind int

const (
	modalHelp modalKind = iota
	modalDelete
	modalExtend
	modalQuit
)

// modal is a dialog drawn over the screen.
type modal struct {
	kind   modalKind
	target SandboxRow
	choice int
	task   *task
}

// extendChoices are the lengths offered by e.
var extendChoices = []struct {
	label string
	d     time.Duration
}{
	{"2 hours", 2 * time.Hour},
	{"8 hours", 8 * time.Hour},
	{"1 day", 24 * time.Hour},
	{"3 days", 72 * time.Hour},
	{"1 week", 7 * 24 * time.Hour},
}

func extendModal(r SandboxRow) *modal { return &modal{kind: modalExtend, target: r, choice: 2} }

func quitModal(t *task) *modal { return &modal{kind: modalQuit, task: t} }

func (m Model) modalKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	md := m.modal
	switch md.kind {
	case modalHelp:
		m.modal = nil
	case modalDelete:
		switch {
		case key.Matches(k, kYes):
			m.modal = nil
			return m.startDelete(md.target)
		case key.Matches(k, kNo), k.String() == "q":
			m.modal = nil
		}
	case modalExtend:
		switch {
		case key.Matches(k, kUp):
			md.choice = max(md.choice-1, 0)
		case key.Matches(k, kDown):
			md.choice = min(md.choice+1, len(extendChoices)-1)
		case key.Matches(k, kOpen):
			m.modal = nil
			return m, m.extend(md.target, extendChoices[md.choice].d)
		case key.Matches(k, kBack), k.String() == "q":
			m.modal = nil
		default:
			// 1–5 pick directly.
			if s := k.String(); len(s) == 1 && s[0] >= '1' && int(s[0]-'1') < len(extendChoices) {
				m.modal = nil
				return m, m.extend(md.target, extendChoices[s[0]-'1'].d)
			}
		}
	case modalQuit:
		switch {
		case key.Matches(k, kYes):
			m.stopLogs()
			return m, tea.Quit
		case key.Matches(k, kNo), k.String() == "q":
			m.modal = nil
		}
	}
	return m, nil
}

func (m Model) modalView() string {
	md := m.modal
	var b strings.Builder
	switch md.kind {
	case modalHelp:
		b.WriteString(m.th.title.Render("Keys") + "\n\n")
		b.WriteString(m.help.FullHelpView(m.keys().FullHelp()))
		b.WriteString("\n\n" + m.th.faintText.Render("any key closes this"))
	case modalDelete:
		b.WriteString(m.th.badText.Bold(true).Render("Delete "+md.target.Name+"?") + "\n\n")
		b.WriteString(m.th.dim.Render("This removes its namespace and data volumes,\nits databases, queues and logins on the core,\nand its images. It cannot be undone.") + "\n\n")
		b.WriteString(m.button("y", "Delete", true) + "  " + m.button("n", "Cancel", false))
	case modalExtend:
		b.WriteString(m.th.title.Render("Keep "+md.target.Name+" for") + "\n\n")
		for i, c := range extendChoices {
			at := time.Now().Add(c.d)
			line := m.th.faintText.Render(string(rune('1'+i))+"  ") + pad(c.label, 9) + m.th.faintText.Render("until "+clock(at))
			if i == md.choice {
				line = lipgloss.NewStyle().Foreground(m.th.accent).Render("▸ ") + m.th.title.Render(stripStyle(line))
			} else {
				line = "  " + m.th.text.Render(line)
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n" + m.th.faintText.Render("↑/↓ choose · enter keep · esc cancel"))
	case modalQuit:
		b.WriteString(m.th.warnText.Bold(true).Render("Quit while "+md.task.verb()+"?") + "\n\n")
		b.WriteString(m.th.dim.Render("It stops half way. Running the same deploy\nagain later picks up where it left off.") + "\n\n")
		b.WriteString(m.button("y", "Quit", true) + "  " + m.button("n", "Stay", false))
	}
	return m.th.modal.Render(b.String())
}

func (m Model) button(k, label string, danger bool) string {
	st := lipgloss.NewStyle().Padding(0, 1).Foreground(lipgloss.Color("#FFFFFF")).Background(m.th.accent)
	if danger {
		st = st.Background(m.th.bad)
	}
	if !danger {
		st = lipgloss.NewStyle().Padding(0, 1).Foreground(m.th.fg).Background(m.th.selBg)
	}
	return st.Render(k + "  " + label)
}

// stripStyle removes ANSI styling, to restyle a line.
func stripStyle(s string) string {
	var b strings.Builder
	esc := false
	for _, r := range s {
		switch {
		case r == '\x1b':
			esc = true
		case esc && (r == 'm'):
			esc = false
		case esc:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
