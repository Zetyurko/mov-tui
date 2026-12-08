package tui

import "strings"

func (m *Model) isID() bool {
	return strings.EqualFold(strings.TrimSpace(m.deps.Config.UI.Language), "id")
}

// tr returns English by default ("en") and Indonesian when UI.Language == "id".
func (m *Model) tr(en, id string) string {
	if m.isID() {
		return id
	}
	return en
}

func (m *Model) watchedThresholdFraction() float64 {
	pct := m.deps.Config.Player.WatchedThresholdPct
	if pct <= 0 || pct > 100 {
		return 0.90
	}
	return float64(pct) / 100.0
}
