package tui

import (
	"charm.land/bubbles/v2/key"
)

func bind(keys []string, help, desc string) key.Binding {
	return key.NewBinding(key.WithKeys(keys...), key.WithHelp(help, desc))
}

var (
	kUp      = bind([]string{"up", "k"}, "↑/k", "up")
	kDown    = bind([]string{"down", "j"}, "↓/j", "down")
	kOpen    = bind([]string{"enter"}, "enter", "open")
	kNew     = bind([]string{"n"}, "n", "new sandbox")
	kDeploy  = bind([]string{"d"}, "d", "deploy")
	kExtend  = bind([]string{"e"}, "e", "extend")
	kDelete  = bind([]string{"x"}, "x", "delete")
	kBrowse  = bind([]string{"o"}, "o", "open URL")
	kCopy    = bind([]string{"c"}, "c", "copy password")
	kLogs    = bind([]string{"l"}, "l", "logs")
	kTask    = bind([]string{"t"}, "t", "show task")
	kRefresh = bind([]string{"r"}, "r", "refresh")
	kHelp    = bind([]string{"?"}, "?", "help")
	kQuit    = bind([]string{"q", "ctrl+c"}, "q", "quit")
	kBack    = bind([]string{"esc"}, "esc", "back")
	kTab     = bind([]string{"tab", "shift+tab"}, "tab", "switch tab")
	kFollow  = bind([]string{"f"}, "f", "follow")
	kPod     = bind([]string{"p"}, "p", "filter pod")
	kTop     = bind([]string{"g", "home"}, "g", "top")
	kBottom  = bind([]string{"G", "end"}, "G", "bottom")
	kYes     = bind([]string{"y"}, "y", "yes")
	kNo      = bind([]string{"n", "esc"}, "n/esc", "no")
)

// keyMap is the help for one screen.
type keyMap struct {
	short []key.Binding
	full  [][]key.Binding
}

func (k keyMap) ShortHelp() []key.Binding  { return k.short }
func (k keyMap) FullHelp() [][]key.Binding { return k.full }
