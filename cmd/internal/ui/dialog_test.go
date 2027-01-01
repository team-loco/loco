package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestYesNoQuestionFitsTheTerminal(t *testing.T) {
	t.Parallel()
	const question = "Delete volume pgdata in production? Loco keeps its files for 48 hours."
	model, _ := newYesNoModel(question).Update(tea.WindowSizeMsg{Width: 30, Height: 10})
	content := model.View().Content
	if width := lipgloss.Width(content); width > 30 {
		t.Errorf("the question is %d columns wide in a terminal of 30:\n%s", width, content)
	}
	if got := strings.Join(strings.Fields(content), " "); got != question+" (y/n):" {
		t.Errorf("the prompt reads %q", got)
	}
}
