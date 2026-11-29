package main

import (
	"github.com/apimgr/timezones/src/common/theme"
	"github.com/charmbracelet/lipgloss"
)

type tuiStyles struct {
	title  lipgloss.Style
	status lipgloss.Style
}

func stylesFromTerminalPalette(palette theme.TerminalPalette) tuiStyles {
	return tuiStyles{
		title:  lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Primary)).Bold(true),
		status: lipgloss.NewStyle().Foreground(lipgloss.Color(palette.Muted)),
	}
}
