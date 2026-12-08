package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Theme holds lipgloss styles tuned for auto, dark, or soft-light terminal backgrounds.
type Theme struct {
	Header              lipgloss.Style
	TabActive           lipgloss.Style
	TabInactive         lipgloss.Style
	PaneActive          lipgloss.Style
	PaneInactive        lipgloss.Style
	Title               lipgloss.Style
	Muted               lipgloss.Style
	Selected            lipgloss.Style
	RowSelectedActive   lipgloss.Style
	RowSelectedInactive lipgloss.Style
	ProviderBar         lipgloss.Style
	FooterKey           lipgloss.Style
	FooterDesc          lipgloss.Style
	Button              lipgloss.Style
	ButtonFocused       lipgloss.Style
	BadgeOK             lipgloss.Style
	BadgeWarn           lipgloss.Style
	BadgeErr            lipgloss.Style
	Modal               lipgloss.Style
	StatusBar           lipgloss.Style
}

// DefaultTheme builds the adaptive auto theme with light and dark contrast.
func DefaultTheme() Theme {
	return NewTheme("auto")
}

// NewTheme builds a Theme for "auto", "dark", or "light" (soft warm slate, avoiding harsh pure white).
func NewTheme(mode string) Theme {
	var accent, borderDim, textMain, textMuted, okColor, warnColor, errColor, surface, modalBg, activeFg lipgloss.TerminalColor

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "dark":
		accent = lipgloss.Color("#A78BFA")
		borderDim = lipgloss.Color("#334155")
		textMain = lipgloss.Color("#F8FAFC")
		textMuted = lipgloss.Color("#94A3B8")
		okColor = lipgloss.Color("#4ADE80")
		warnColor = lipgloss.Color("#FBBF24")
		errColor = lipgloss.Color("#F87171")
		surface = lipgloss.Color("#1E293B")
		modalBg = lipgloss.Color("#1E293B")
		activeFg = lipgloss.Color("#F8FAFC")
	case "light":
		// Soft cool/warm slate palette; intentionally avoids pure #FFFFFF glare.
		accent = lipgloss.Color("#4338CA")
		borderDim = lipgloss.Color("#94A3B8")
		textMain = lipgloss.Color("#1E293B")
		textMuted = lipgloss.Color("#475569")
		okColor = lipgloss.Color("#15803D")
		warnColor = lipgloss.Color("#B45309")
		errColor = lipgloss.Color("#B91C1C")
		surface = lipgloss.Color("#CBD5E1")
		modalBg = lipgloss.Color("#E2E8F0")
		activeFg = lipgloss.Color("#F1F5F9")
	default:
		accent = lipgloss.AdaptiveColor{Light: "#4338CA", Dark: "#A78BFA"}
		borderDim = lipgloss.AdaptiveColor{Light: "#94A3B8", Dark: "#334155"}
		textMain = lipgloss.AdaptiveColor{Light: "#1E293B", Dark: "#F8FAFC"}
		textMuted = lipgloss.AdaptiveColor{Light: "#475569", Dark: "#94A3B8"}
		okColor = lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#4ADE80"}
		warnColor = lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FBBF24"}
		errColor = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}
		surface = lipgloss.AdaptiveColor{Light: "#CBD5E1", Dark: "#1E293B"}
		modalBg = lipgloss.AdaptiveColor{Light: "#E2E8F0", Dark: "#1E293B"}
		activeFg = lipgloss.AdaptiveColor{Light: "#F1F5F9", Dark: "#F8FAFC"}
	}

	return Theme{
		Header: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent).
			Padding(0, 1),
		TabActive: lipgloss.NewStyle().
			Bold(true).
			Foreground(activeFg).
			Background(accent).
			Padding(0, 1),
		TabInactive: lipgloss.NewStyle().
			Foreground(textMuted).
			Padding(0, 1),
		PaneActive: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(accent).
			Padding(0, 1),
		PaneInactive: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(borderDim).
			Padding(0, 1),
		Title: lipgloss.NewStyle().
			Bold(true).
			Foreground(textMain),
		Muted: lipgloss.NewStyle().
			Foreground(textMuted),
		Selected: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		RowSelectedActive: lipgloss.NewStyle().
			Bold(true).
			Foreground(activeFg).
			Background(accent).
			Padding(0, 1),
		RowSelectedInactive: lipgloss.NewStyle().
			Foreground(textMain).
			Background(surface).
			Padding(0, 1),
		ProviderBar: lipgloss.NewStyle().
			Foreground(accent).
			Bold(true),
		FooterKey: lipgloss.NewStyle().
			Foreground(accent).
			Bold(true),
		FooterDesc: lipgloss.NewStyle().
			Foreground(textMuted),
		Button: lipgloss.NewStyle().
			Border(lipgloss.NormalBorder()).
			BorderForeground(borderDim).
			Padding(0, 1),
		ButtonFocused: lipgloss.NewStyle().
			Border(lipgloss.NormalBorder()).
			BorderForeground(accent).
			Bold(true).
			Padding(0, 1),
		BadgeOK: lipgloss.NewStyle().
			Foreground(okColor).
			Bold(true),
		BadgeWarn: lipgloss.NewStyle().
			Foreground(warnColor).
			Bold(true),
		BadgeErr: lipgloss.NewStyle().
			Foreground(errColor).
			Bold(true),
		Modal: lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(accent).
			Background(modalBg).
			Padding(1, 2),
		StatusBar: lipgloss.NewStyle().
			Foreground(textMuted).
			Padding(0, 1),
	}
}
