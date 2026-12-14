package tui

import (
	"context"
	"errors"
	"io"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Run запускает TUI. Блокирует до выхода (q, ctrl+c).
func Run(o Options) error {
	if o.Unit == "" {
		o.Unit = "geo-watch"
	}
	if o.Config == "" {
		o.Config = "/etc/default/" + o.Unit
	}
	if o.Server == "" {
		o.Server = "127.0.0.1:8080"
	}
	c := NewClient(o)
	m := newModel(c, o.Unit, o.Config)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	c.SetProgram(p)
	_, err := p.Run()
	c.StopStream()
	if errors.Is(err, tea.ErrProgramKilled) {
		return nil
	}
	return err
}

// RunHeadless прогоняет TUI без терминала (для тестов): читает клавиши из input,
// пишет кадры в output, останавливается после timeout или по quit.
func RunHeadless(o Options, input io.Reader, output io.Writer, timeout time.Duration, size tea.WindowSizeMsg) (*model, error) {
	if o.Unit == "" {
		o.Unit = "geo-watch"
	}
	c := NewClient(o)
	m := newModel(c, o.Unit, "/etc/default/"+o.Unit)
	m.w, m.h = size.Width, size.Height
	m.layout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(input), tea.WithOutput(output),
		tea.WithoutRenderer(), tea.WithoutSignalHandler(), tea.WithMouseCellMotion())
	c.SetProgram(p)
	go func() {
		time.Sleep(timeout)
		p.Send(tea.Quit())
	}()
	_, err := p.Run()
	c.StopStream()
	return m, err
}
