package tui

import "github.com/charmbracelet/bubbles/key"

// KeyMap defines centralized Bubble Tea key bindings.
type KeyMap struct {
	Up                 key.Binding
	Down               key.Binding
	Left               key.Binding
	Right              key.Binding
	Select             key.Binding
	Back               key.Binding
	Search             key.Binding
	TabHome            key.Binding
	TabSearch          key.Binding
	TabLibrary         key.Binding
	TabRepos           key.Binding
	TabSettings        key.Binding
	NextPane           key.Binding
	PrevPane           key.Binding
	SwitchProviderPrev key.Binding
	SwitchProviderNext key.Binding
	Watchlist          key.Binding
	AddRepo            key.Binding
	UpdateAll          key.Binding
	Toggle             key.Binding
	Logs               key.Binding
	NextEp             key.Binding
	NextPage           key.Binding
	Delete             key.Binding
	ServerMode         key.Binding
	StreamAudio        key.Binding
	Subtitles          key.Binding
	PageUp             key.Binding
	PageDown           key.Binding
	Copy               key.Binding
	ForceStop          key.Binding
	MouseToggle        key.Binding
	Help               key.Binding
	Quit               key.Binding
}

// DefaultKeyMap returns the standard Vim + arrow key bindings.
func DefaultKeyMap() KeyMap {
	return KeyMap{
		Up: key.NewBinding(
			key.WithKeys("up", "k"),
			key.WithHelp("↑/k", "move up"),
		),
		Down: key.NewBinding(
			key.WithKeys("down", "j"),
			key.WithHelp("↓/j", "move down"),
		),
		Left: key.NewBinding(
			key.WithKeys("left", "h"),
			key.WithHelp("←/h", "left pane"),
		),
		Right: key.NewBinding(
			key.WithKeys("right", "l"),
			key.WithHelp("→/l", "right pane"),
		),
		Select: key.NewBinding(
			key.WithKeys("enter"),
			key.WithHelp("enter", "open/play"),
		),
		Back: key.NewBinding(
			key.WithKeys("esc", "backspace", "q"),
			key.WithHelp("q/esc", "back / close"),
		),
		Search: key.NewBinding(
			key.WithKeys("/"),
			key.WithHelp("/", "search"),
		),
		TabHome: key.NewBinding(
			key.WithKeys("1"),
			key.WithHelp("1", "Home"),
		),
		TabSearch: key.NewBinding(
			key.WithKeys("2"),
			key.WithHelp("2", "Search"),
		),
		TabLibrary: key.NewBinding(
			key.WithKeys("3"),
			key.WithHelp("3", "Library"),
		),
		TabRepos: key.NewBinding(
			key.WithKeys("4", "R"),
			key.WithHelp("4/R", "Repos"),
		),
		TabSettings: key.NewBinding(
			key.WithKeys("5"),
			key.WithHelp("5", "Settings"),
		),
		NextPane: key.NewBinding(
			key.WithKeys("tab"),
			key.WithHelp("Tab", "switch pane"),
		),
		PrevPane: key.NewBinding(
			key.WithKeys("shift+tab"),
			key.WithHelp("Shift+Tab", "prev pane"),
		),
		SwitchProviderPrev: key.NewBinding(
			key.WithKeys("P", "["),
			key.WithHelp("P/[", "prev provider"),
		),
		SwitchProviderNext: key.NewBinding(
			key.WithKeys("p", "]"),
			key.WithHelp("p/]", "next provider"),
		),
		Watchlist: key.NewBinding(
			key.WithKeys("w"),
			key.WithHelp("w", "watchlist"),
		),
		AddRepo: key.NewBinding(
			key.WithKeys("a"),
			key.WithHelp("a", "add repo/addon"),
		),
		UpdateAll: key.NewBinding(
			key.WithKeys("u"),
			key.WithHelp("u", "sync"),
		),
		Toggle: key.NewBinding(
			key.WithKeys(" ", "space", "t"),
			key.WithHelp("space", "toggle"),
		),
		Logs: key.NewBinding(
			key.WithKeys("L"),
			key.WithHelp("L", "plugin logs"),
		),
		NextEp: key.NewBinding(
			key.WithKeys("n"),
			key.WithHelp("n", "next episode"),
		),
		NextPage: key.NewBinding(
			key.WithKeys("N"),
			key.WithHelp("n/N", "load more"),
		),
		Delete: key.NewBinding(
			key.WithKeys("delete", "d"),
			key.WithHelp("d/Del", "delete"),
		),
		ServerMode: key.NewBinding(
			key.WithKeys("s"),
			key.WithHelp("s", "choose server"),
		),
		StreamAudio: key.NewBinding(
			key.WithKeys("a"),
			key.WithHelp("a", "audio/dub"),
		),
		Subtitles: key.NewBinding(
			key.WithKeys("S"),
			key.WithHelp("S/s", "subtitles"),
		),
		PageUp: key.NewBinding(
			key.WithKeys("pgup"),
			key.WithHelp("PgUp", "scroll up"),
		),
		PageDown: key.NewBinding(
			key.WithKeys("pgdown"),
			key.WithHelp("PgDn", "scroll down"),
		),
		Copy: key.NewBinding(
			key.WithKeys("c"),
			key.WithHelp("c", "copy"),
		),
		ForceStop: key.NewBinding(
			key.WithKeys("x"),
			key.WithHelp("x", "force stop"),
		),
		MouseToggle: key.NewBinding(
			key.WithKeys("m", "f2"),
			key.WithHelp("m/F2", "toggle mouse"),
		),
		Help: key.NewBinding(
			key.WithKeys("?"),
			key.WithHelp("?", "help"),
		),
		Quit: key.NewBinding(
			key.WithKeys("ctrl+c"),
			key.WithHelp("Ctrl+C 2x", "quit"),
		),
	}
}
