// Package ui renders plain, script-friendly output. Colors are enabled only
// on terminals.
package ui

import (
	"fmt"
	"os"

	"github.com/mattn/go-isatty"
)

func paint(code, s string) string {
	if s == "" || !colorEnabled() {
		return s
	}

	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func colorEnabled() bool {
	return isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsCygwinTerminal(os.Stdout.Fd())
}

// Bold renders s in bold when colors are enabled.
func Bold(s string) string { return paint("1", s) }

// Cyan renders s in cyan when colors are enabled.
func Cyan(s string) string { return paint("36", s) }

// Green renders s in green when colors are enabled.
func Green(s string) string { return paint("32", s) }

// Yellow renders s in yellow when colors are enabled.
func Yellow(s string) string { return paint("33", s) }

// Red renders s in red when colors are enabled.
func Red(s string) string { return paint("31", s) }

// Dim renders s dim when colors are enabled.
func Dim(s string) string { return paint("2", s) }

// Printf writes a line to stdout.
func Printf(format string, args ...any) {
	fmt.Fprintf(os.Stdout, format+"\n", args...)
}

// Successf prints a check-marked line to stdout.
func Successf(format string, args ...any) {
	Printf("%s %s", Green("✔"), fmt.Sprintf(format, args...))
}

// Warnf prints a warning line to stderr.
func Warnf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", Yellow("!"), fmt.Sprintf(format, args...))
}

// Errorf prints an error line to stderr.
func Errorf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", Red("✘"), fmt.Sprintf(format, args...))
}
