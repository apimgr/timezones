package banner

import (
	"os"
	"strings"

	"github.com/apimgr/timezones/src/common/logging"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

// Line contains the plain and decorated form of one startup banner line.
type Line struct {
	Icon  string
	Plain string
	Fancy string
}

func (line Line) fancy() string {
	if line.Fancy != "" {
		return line.Fancy
	}
	if line.Icon != "" {
		return line.Icon + " " + line.Plain
	}
	return line.Plain
}

// Banner contains ordered groups, a narrow-terminal line, and post-banner lines.
type Banner struct {
	Groups       [][]Line
	Micro        string
	After        []string
	EmojiEnabled bool
	ColorEnabled bool
}

// Render builds a complete banner for the current terminal.
func Render(b Banner) string {
	fd := int(os.Stdout.Fd())
	width := currentWindowWidth()
	if width <= 0 {
		width, _, _ = term.GetSize(fd)
	}
	terminal := term.IsTerminal(fd)
	noColor := os.Getenv("NO_COLOR") != ""
	plain := !terminal || !b.EmojiEnabled || noColor || os.Getenv("TERM") == "dumb"
	return renderAtWidth(b, width, plain, b.ColorEnabled && terminal && !noColor)
}

// renderAtWidth makes the width and terminal policy explicit for deterministic layout tests.
func renderAtWidth(b Banner, width int, plain, color bool) string {
	var output strings.Builder
	writeLines := func(fancy bool) {
		for _, group := range b.Groups {
			for _, line := range group {
				value := line.Plain
				if fancy {
					value = line.fancy()
				}
				output.WriteString(value + "\n")
			}
		}
	}
	switch {
	case plain:
		writeLines(false)
	case width < 40:
		output.WriteString(b.Micro + "\n")
	case width < 60:
		writeLines(false)
	case width < 80:
		writeLines(true)
	default:
		if box, ok := renderBox(b.Groups, width); ok {
			output.WriteString(box)
		} else {
			writeLines(true)
		}
	}
	for _, line := range b.After {
		output.WriteString(line + "\n")
	}
	result := output.String()
	if color {
		return colorize(result)
	}
	return result
}

func renderBox(groups [][]Line, width int) (string, bool) {
	inner := 0
	for _, group := range groups {
		for _, line := range group {
			inner = max(inner, lipgloss.Width(line.fancy()))
		}
	}
	if inner+6 > width {
		return "", false
	}
	bar := strings.Repeat("─", inner+4)
	var output strings.Builder
	output.WriteString("╭" + bar + "╮\n")
	for index, group := range groups {
		if index > 0 {
			output.WriteString("├" + bar + "┤\n")
		}
		for _, line := range group {
			value := line.fancy()
			output.WriteString("│  " + value + strings.Repeat(" ", inner-lipgloss.Width(value)) + "  │\n")
		}
	}
	output.WriteString("╰" + bar + "╯\n")
	return output.String(), true
}

func colorize(value string) string {
	var output strings.Builder
	for _, line := range strings.SplitAfter(value, "\n") {
		if line == "" {
			continue
		}
		ending := ""
		if strings.HasSuffix(line, "\n") {
			line = strings.TrimSuffix(line, "\n")
			ending = "\n"
		}
		output.WriteString("\x1b[36m" + line + "\x1b[0m" + ending)
	}
	return output.String()
}

// Print writes a complete banner in one operation under the console log lock.
func Print(b Banner) {
	logging.ConsoleMu.Lock()
	defer logging.ConsoleMu.Unlock()
	_, _ = os.Stdout.WriteString(Render(b))
}
