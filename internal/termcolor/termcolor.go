// Package termcolor paints text for a terminal in Dashcam's palette.
package termcolor

const reset = "\x1b[0m"

// The palette, in ANSI 256-colour codes. The tones are soft enough to read on dark and light
// backgrounds. Green, Lime, Yellow, Orange and Red rise in severity, so the worse a level is,
// the redder it shows.
const (
	Green  = "\x1b[38;5;114m"
	Lime   = "\x1b[38;5;150m"
	Yellow = "\x1b[38;5;221m"
	Orange = "\x1b[38;5;209m"
	Red    = "\x1b[1;38;5;203m"
	Blue   = "\x1b[38;5;110m"
	Cyan   = "\x1b[38;5;80m"
	Bold   = "\x1b[1m"
	Dim    = "\x1b[2m"
	// Heading is the colour of table headings and report labels.
	Heading = "\x1b[1;38;5;110m"
)

// Enabled reports whether output gets colour: only on a terminal, unless NO_COLOR is set to
// anything (no-color.org) or TERM is dumb.
func Enabled(terminal bool, getenv func(string) string) bool {
	return terminal && getenv("NO_COLOR") == "" && getenv("TERM") != "dumb"
}

// Paint wraps text in the ANSI colour when on is true and a colour is given.
func Paint(text, color string, on bool) string {
	if !on || color == "" || text == "" {
		return text
	}
	return color + text + reset
}
