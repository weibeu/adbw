package adbw

import (
	"fmt"
	"os"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

// The palette is the terminal's own ANSI colors, so adbw follows the user's
// theme. lipgloss.Fprint* drops colors when the output is not a terminal or
// NO_COLOR is set.
var (
	stGreen  = lipgloss.NewStyle().Foreground(lipgloss.Green)
	stYellow = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
	stRed    = lipgloss.NewStyle().Foreground(lipgloss.Red)
	stCyan   = lipgloss.NewStyle().Foreground(lipgloss.Cyan)
	stBold   = lipgloss.NewStyle().Bold(true)
	stDim    = lipgloss.NewStyle().Faint(true)
	stHeader = lipgloss.NewStyle().Bold(true).Faint(true)
)

func success(format string, a ...any) { note(stGreen.Render("✓"), format, a...) }
func info(format string, a ...any)    { note(stCyan.Render("›"), format, a...) }
func warn(format string, a ...any)    { note(stYellow.Render("!"), format, a...) }

// Messages go to stderr; stdout is kept for data and for adb's own output.
func note(icon, format string, a ...any) {
	lipgloss.Fprintln(os.Stderr, icon+" "+fmt.Sprintf(format, a...))
}

// hint is a dimmed follow-up line under a message.
func hint(format string, a ...any) {
	lipgloss.Fprintln(os.Stderr, "  "+stDim.Render(fmt.Sprintf(format, a...)))
}

func bold(s string) string { return stBold.Render(s) }
func code(s string) string { return stCyan.Render(s) }

// interactive reports whether a person is there to look and answer.
func interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// clean makes text from a phone or the network safe to print: no control or
// invisible characters (which could drive the terminal), and not too long.
func clean(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > 40 {
		s = string(r[:39]) + "…"
	}
	return s
}

func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
