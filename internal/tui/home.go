package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func (m Model) homeKeys() keyMap {
	short := []key.Binding{kNew, kOpen, kDeploy, kExtend, kDelete, kBrowse, kCopy, kHelp, kQuit}
	if len(m.rows) == 0 {
		short = []key.Binding{kNew, kRefresh, kHelp, kQuit}
	}
	return keyMap{short: short, full: [][]key.Binding{
		{kUp, kDown, kOpen, kLogs},
		{kNew, kDeploy, kExtend, kDelete},
		{kBrowse, kCopy, kTask, kRefresh},
		{kHelp, kQuit},
	}}
}

func (m Model) homeKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if mm, cmd, ok := m.globalAction(k); ok {
		return mm, cmd
	}
	prev := m.cursor
	switch {
	case key.Matches(k, kUp):
		m.cursor = max(m.cursor-1, 0)
	case key.Matches(k, kDown):
		m.cursor = min(m.cursor+1, max(len(m.rows)-1, 0))
	case key.Matches(k, kTop):
		m.cursor = 0
	case key.Matches(k, kBottom):
		m.cursor = max(len(m.rows)-1, 0)
	case key.Matches(k, kRefresh):
		r, _ := m.selected()
		return m, tea.Batch(m.loadClusters(), m.loadRows(), m.loadDetail(r, true))
	case key.Matches(k, kOpen), key.Matches(k, kLogs):
		r, ok := m.selected()
		if !ok {
			return m, nil
		}
		return m.openDetail(r, key.Matches(k, kLogs))
	}
	if m.cursor != prev {
		r, _ := m.selected()
		return m, m.loadDetail(r, false)
	}
	return m, nil
}

func (m Model) homeView(w, h int) string {
	if !m.loaded {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center,
			m.spin.View()+" "+m.th.dim.Render("Looking for sandboxes on your clusters…"))
	}
	var warn string
	for _, err := range []error{m.clustersErr, m.rowsErr} {
		if err != nil {
			warn += m.th.warnText.Render("⚠ "+trunc(firstLine(err.Error()), w-4)) + "\n"
		}
	}
	if len(m.rows) == 0 {
		return warn + m.emptyView(w, h-lipgloss.Height(warn))
	}
	// The preview sits beside the list when there is room for both.
	listW, prevW := w, 0
	if w >= 110 {
		prevW = min(max(w*2/5, 46), 64)
		listW = w - prevW - 1
	}
	room := h - lipgloss.Height(warn)
	if prevW == 0 {
		return warn + m.listView(listW, room, 0)
	}
	// Both cards as tall as the taller one's content.
	preview := m.previewView(prevW, room, 0)
	list := m.listView(listW, room, lipgloss.Height(preview))
	if lh := lipgloss.Height(list); lh > lipgloss.Height(preview) {
		preview = m.previewView(prevW, room, lh)
	}
	return warn + lipgloss.JoinHorizontal(lipgloss.Top, list, " ", preview)
}

func (m Model) emptyView(w, h int) string {
	msg := m.th.title.Render("No sandboxes yet") + "\n\n" +
		m.th.dim.Render("A sandbox is your own copy of an app on a cluster:\nits own database, login and URL, gone when you are done.") + "\n\n" +
		m.th.key.Render("n") + m.th.dim.Render(" create one")
	if m.be.Create == nil {
		msg = m.th.title.Render("No sandboxes yet")
	}
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.th.card.Padding(1, 4).Render(msg))
}

// listView is the sandbox table, at most h lines and at least minH.
func (m Model) listView(w, h, minH int) string {
	inner := w - 4
	// Columns, the name taking what is left.
	const projW, podsW, depW, expW = 11, 6, 10, 10
	clusterW := 0
	if len(m.clusterSet()) > 1 {
		clusterW = 11
	}
	nameW := max(inner-2-projW-podsW-depW-expW-clusterW-5, 12)

	var b strings.Builder
	head := "  " + pad("NAME", nameW) + " " + pad("PROJECT", projW) + " "
	if clusterW > 0 {
		head += pad("CLUSTER", clusterW) + " "
	}
	head += pad("PODS", podsW) + " " + pad("DEPLOYED", depW) + " " + "EXPIRES"
	b.WriteString(m.th.faintText.Render(trunc(head, inner)) + "\n")

	// Keep the cursor in view.
	rowsH := max(h-3, 1)
	start := 0
	if m.cursor >= rowsH {
		start = m.cursor - rowsH + 1
	}
	for i := start; i < len(m.rows) && i < start+rowsH; i++ {
		r := m.rows[i]
		g, gs := m.th.phase(r.Phase)
		name := r.Name
		if !r.Mine && r.Owner != "" {
			name += " (" + r.Owner + ")"
		}
		pods := fmt.Sprintf("%d/%d", r.Ready, r.Total)
		podsStyle := m.th.dim
		if r.Total > 0 && r.Ready < r.Total {
			podsStyle = m.th.warnText
		}
		line := gs.Render(g) + " " + m.th.title.Render(pad(name, nameW)) + " " +
			m.th.dim.Render(pad(r.Project, projW)) + " "
		if clusterW > 0 {
			line += m.th.dim.Render(pad(r.Cluster, clusterW)) + " "
		}
		line += podsStyle.Render(pad(pods, podsW)) + " " + m.th.dim.Render(pad(ago(r.DeployedAt), depW)) + " " + m.th.expiry(r.ExpiresAt)
		if i == m.cursor {
			line = m.th.selRow.Width(inner).Render(line)
			line = lipgloss.NewStyle().Foreground(m.th.accent).Render("▌") + line
		} else {
			line = " " + line
		}
		b.WriteString(line + "\n")
	}
	title := m.th.title.Render("Sandboxes") + m.th.faintText.Render(fmt.Sprintf("  %d", len(m.rows)))
	return fit(m.th.cardFocus.Width(w), title+"\n"+strings.TrimRight(b.String(), "\n"), h, minH)
}

func (m Model) clusterSet() map[string]bool {
	set := map[string]bool{}
	for _, r := range m.rows {
		set[r.Cluster] = true
	}
	return set
}

// fit renders content in card, at least minH and at most h lines tall.
func fit(card lipgloss.Style, content string, h, minH int) string {
	out := card.Render(content)
	if lipgloss.Height(out) < minH {
		out = card.Height(minH).Render(content)
	}
	if lipgloss.Height(out) > h {
		out = card.Height(h).MaxHeight(h).Render(content)
	}
	return out
}

// previewView summarises the selected sandbox.
func (m Model) previewView(w, h, minH int) string {
	r, ok := m.selected()
	if !ok {
		return ""
	}
	inner := w - 4
	g, gs := m.th.phase(r.Phase)
	var b strings.Builder
	b.WriteString(m.th.title.Render(trunc(r.Name, inner-12)) + "  " + gs.Render(g+" "+r.Phase) + "\n")
	b.WriteString(m.th.dim.Render(trunc(r.Project+" on "+r.Cluster, inner)) + "\n\n")

	st := m.details[r.Key()]
	row := func(label, value string) {
		b.WriteString(m.th.label.Render(label) + value + "\n")
	}
	switch {
	case st == nil || (st.at.IsZero() && st.busy):
		b.WriteString(m.spin.View() + m.th.dim.Render(" loading…") + "\n")
	case st.err != nil && st.at.IsZero():
		b.WriteString(m.th.badText.Render(trunc(firstLine(st.err.Error()), inner)) + "\n")
	default:
		d := st.d
		if len(d.URLs) == 0 {
			row("URL", m.th.faintText.Render("none yet"))
		}
		for i, u := range d.URLs {
			label := "URL"
			if i > 0 {
				label = ""
			}
			row(label, m.th.infoText.Render(trunc(u, inner-9)))
		}
		if d.Login != nil {
			row("Login", m.th.text.Render(trunc(d.Login.Email, inner-9)))
			row("Password", m.th.faintText.Render("••••••••")+m.th.dim.Render("  c copies it"))
		}
		row("Expires", m.th.expiry(d.ExpiresAt)+m.expiryClock(d.ExpiresAt))
		if len(d.Addons) > 0 {
			row("Add-ons", m.th.text.Render(trunc(strings.Join(d.Addons, ", "), inner-9)))
		}
		if d.Source != "" {
			row("Source", m.th.dim.Render(trunc(d.Source, inner-9)))
		}
		b.WriteString("\n" + m.podDots(d.Pods, inner) + "\n")
	}
	if r.Problem != "" {
		b.WriteString("\n" + m.th.badText.Width(inner).Render("⚠ "+r.Problem) + "\n")
	}
	return fit(m.th.card.Width(w), strings.TrimRight(b.String(), "\n"), h, minH)
}

func (m Model) expiryClock(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return m.th.faintText.Render(" · " + clock(at))
}

// podDots is one dot per pod, coloured by state, then a count.
func (m Model) podDots(pods []Pod, w int) string {
	var dots []string
	ready, total := 0, 0
	for _, p := range pods {
		if p.Job {
			continue
		}
		total++
		switch {
		case p.Problem != "":
			dots = append(dots, m.th.badText.Render("●"))
		case p.Ready:
			ready++
			dots = append(dots, m.th.okText.Render("●"))
		default:
			dots = append(dots, m.th.warnText.Render("●"))
		}
	}
	if total == 0 {
		return m.th.label.Render("Pods") + m.th.faintText.Render("none")
	}
	if len(dots) > w-20 {
		dots = dots[:max(w-20, 1)]
	}
	return m.th.label.Render("Pods") + strings.Join(dots, "") + m.th.dim.Render(fmt.Sprintf("  %d of %d ready", ready, total))
}
