package ui

import (
	"io"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type yesNoModel struct {
	Question string
	Choice   string // "yes", "no", or ""
	Width    int    // the terminal's width, 0 until it reports one
}

func newYesNoModel(question string) yesNoModel {
	return yesNoModel{Question: question}
}

func (yesNoModel) Init() tea.Cmd {
	return nil
}

func (m yesNoModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.Width = msg.Width
	case tea.KeyPressMsg:
		switch msg.String() {
		case "y", "Y":
			m.Choice = "yes"
			return m, tea.Quit
		case "n", "N":
			m.Choice = "no"
			return m, tea.Quit
		case keyCtrlC, "q":
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m yesNoModel) View() tea.View {
	if m.Choice == "" {
		return tea.NewView(lipgloss.Wrap(m.Question+" (y/n): ", m.Width, ""))
	}
	return tea.NewView("")
}

func AskYesNo(in io.Reader, out io.Writer, question string) (bool, error) {
	p := tea.NewProgram(newYesNoModel(question), tea.WithInput(in), tea.WithOutput(out))
	model, err := p.Run()
	if err != nil {
		return false, err
	}

	m, ok := model.(yesNoModel)
	if !ok {
		return false, errUnexpectedModel
	}
	return m.Choice == "yes", nil
}
