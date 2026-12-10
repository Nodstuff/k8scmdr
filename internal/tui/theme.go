package tui

import (
	"image/color"
	"time"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

// theme is the TUI's palette and styles, for a dark or light terminal.
type theme struct {
	dark bool

	accent, accentDim, fg, muted, faint, line color.Color
	ok, warn, bad, info                       color.Color
	selBg                                     color.Color
	pods                                      []color.Color

	brand, title, text, dim, faintText, label lipgloss.Style
	okText, warnText, badText, infoText       lipgloss.Style
	card, cardFocus, modal                    lipgloss.Style
	tabOn, tabOff                             lipgloss.Style
	key, keyDesc                              lipgloss.Style
	selRow                                    lipgloss.Style
	pill                                      lipgloss.Style
}

func newTheme(dark bool) *theme {
	ld := lipgloss.LightDark(dark)
	t := &theme{
		dark:      dark,
		accent:    ld(lipgloss.Color("#5B4FE0"), lipgloss.Color("#8B7CFF")),
		accentDim: ld(lipgloss.Color("#B8B2F2"), lipgloss.Color("#4B437F")),
		fg:        ld(lipgloss.Color("#1F1D2B"), lipgloss.Color("#E8E6F3")),
		muted:     ld(lipgloss.Color("#6B6880"), lipgloss.Color("#9A97AD")),
		faint:     ld(lipgloss.Color("#A3A0B5"), lipgloss.Color("#5E5B70")),
		line:      ld(lipgloss.Color("#D9D6E8"), lipgloss.Color("#3A3750")),
		ok:        ld(lipgloss.Color("#1A9E5C"), lipgloss.Color("#4ADE80")),
		warn:      ld(lipgloss.Color("#B7791F"), lipgloss.Color("#FBBF24")),
		bad:       ld(lipgloss.Color("#D1344B"), lipgloss.Color("#F87171")),
		info:      ld(lipgloss.Color("#1C7ED6"), lipgloss.Color("#60A5FA")),
		selBg:     ld(lipgloss.Color("#ECEAFD"), lipgloss.Color("#2B2747")),
	}
	t.pods = []color.Color{
		ld(lipgloss.Color("#1C7ED6"), lipgloss.Color("#60A5FA")),
		ld(lipgloss.Color("#9C36B5"), lipgloss.Color("#E879F9")),
		ld(lipgloss.Color("#0C8599"), lipgloss.Color("#22D3EE")),
		ld(lipgloss.Color("#E8590C"), lipgloss.Color("#FB923C")),
		ld(lipgloss.Color("#2B8A3E"), lipgloss.Color("#86EFAC")),
		ld(lipgloss.Color("#C2255C"), lipgloss.Color("#F472B6")),
	}
	s := lipgloss.NewStyle
	t.brand = s().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(t.accent).Padding(0, 1)
	t.title = s().Bold(true).Foreground(t.fg)
	t.text = s().Foreground(t.fg)
	t.dim = s().Foreground(t.muted)
	t.faintText = s().Foreground(t.faint)
	t.label = s().Foreground(t.muted).Width(9)
	t.okText = s().Foreground(t.ok)
	t.warnText = s().Foreground(t.warn)
	t.badText = s().Foreground(t.bad)
	t.infoText = s().Foreground(t.info)
	t.card = s().Border(lipgloss.RoundedBorder()).BorderForeground(t.line).Padding(0, 1)
	t.cardFocus = t.card.BorderForeground(t.accent)
	t.modal = s().Border(lipgloss.RoundedBorder()).BorderForeground(t.accent).Padding(1, 3)
	t.tabOn = s().Bold(true).Foreground(t.accent).Underline(true).Padding(0, 1)
	t.tabOff = s().Foreground(t.muted).Padding(0, 1)
	t.key = s().Bold(true).Foreground(t.accent)
	t.keyDesc = s().Foreground(t.muted)
	t.selRow = s().Background(t.selBg)
	t.pill = s().Padding(0, 1)
	return t
}

// phase is a sandbox phase's glyph and colour.
func (t *theme) phase(p string) (string, lipgloss.Style) {
	switch p {
	case "Ready":
		return "●", t.okText
	case "Starting", "Deploying":
		return "◐", t.warnText
	case "Degraded":
		return "●", t.badText
	case "Deleting":
		return "○", t.dim
	}
	return "○", t.dim
}

// expiry colours an expiry by how soon it is.
func (t *theme) expiry(at time.Time) string {
	s := until(at)
	switch d := time.Until(at); {
	case at.IsZero():
		return t.faintText.Render(s)
	case d < time.Hour:
		return t.badText.Render(s)
	case d < 4*time.Hour:
		return t.warnText.Render(s)
	}
	return t.dim.Render(s)
}

// podColor is a stable colour for a pod's log lines.
func (t *theme) podColor(pod string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(t.pods[hashIndex(pod, len(t.pods))])
}

// huh styles forms to match.
func (t *theme) huh() huh.Theme {
	return huh.ThemeFunc(func(dark bool) *huh.Styles {
		h := huh.ThemeBase(dark)
		h.Focused.Base = h.Focused.Base.BorderForeground(t.accent)
		h.Focused.Card = h.Focused.Base
		h.Focused.Title = h.Focused.Title.Foreground(t.accent).Bold(true)
		h.Focused.NoteTitle = h.Focused.NoteTitle.Foreground(t.accent).Bold(true).MarginBottom(1)
		h.Focused.Description = h.Focused.Description.Foreground(t.muted)
		h.Focused.ErrorIndicator = h.Focused.ErrorIndicator.Foreground(t.bad)
		h.Focused.ErrorMessage = h.Focused.ErrorMessage.Foreground(t.bad)
		h.Focused.SelectSelector = h.Focused.SelectSelector.Foreground(t.accent)
		h.Focused.NextIndicator = h.Focused.NextIndicator.Foreground(t.accent)
		h.Focused.PrevIndicator = h.Focused.PrevIndicator.Foreground(t.accent)
		h.Focused.Option = h.Focused.Option.Foreground(t.fg)
		h.Focused.MultiSelectSelector = h.Focused.MultiSelectSelector.Foreground(t.accent)
		h.Focused.SelectedOption = h.Focused.SelectedOption.Foreground(t.ok)
		h.Focused.SelectedPrefix = lipgloss.NewStyle().Foreground(t.ok).SetString("✓ ")
		h.Focused.UnselectedPrefix = lipgloss.NewStyle().Foreground(t.faint).SetString("· ")
		h.Focused.UnselectedOption = h.Focused.UnselectedOption.Foreground(t.fg)
		h.Focused.FocusedButton = h.Focused.FocusedButton.Foreground(lipgloss.Color("#FFFFFF")).Background(t.accent).Bold(true)
		h.Focused.Next = h.Focused.FocusedButton
		h.Focused.BlurredButton = h.Focused.BlurredButton.Foreground(t.muted).Background(t.selBg)
		h.Focused.TextInput.Cursor = h.Focused.TextInput.Cursor.Foreground(t.accent)
		h.Focused.TextInput.Placeholder = h.Focused.TextInput.Placeholder.Foreground(t.faint)
		h.Focused.TextInput.Prompt = h.Focused.TextInput.Prompt.Foreground(t.accent)
		h.Blurred = h.Focused
		h.Blurred.Base = h.Focused.Base.BorderStyle(lipgloss.HiddenBorder())
		h.Blurred.Card = h.Blurred.Base
		h.Blurred.Title = h.Blurred.Title.Foreground(t.muted).Bold(false)
		h.Blurred.NextIndicator = lipgloss.NewStyle()
		h.Blurred.PrevIndicator = lipgloss.NewStyle()
		h.Group.Title = h.Focused.Title
		h.Group.Description = h.Focused.Description
		return h
	})
}
