package score

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// command is a command line as the rules read it: the program's base name and its arguments,
// each in lower case and matched on its own, so a word inside a path or a URL does not match.
type command struct {
	name string
	args []string
}

// commandOf returns the command line of an exec, or of the command a sudo ran.
func commandOf(ev *event.Event) (command, bool) {
	line, program := ev.Proc.Args, ev.Proc.Exe
	switch {
	case ev.Kind == event.KindPrivSudo && ev.Priv != nil:
		line = strings.Fields(ev.Priv.Command)
		program = ""
	case ev.Kind != event.KindProcExec:
		return command{}, false
	}
	if len(line) == 0 {
		return command{}, false
	}
	c := command{name: strings.ToLower(path.Base(cmp.Or(program, line[0])))}
	for _, arg := range line[1:] {
		c.args = append(c.args, strings.ToLower(arg))
	}
	return c, true
}

// has reports whether an argument is one of words.
func (c command) has(words ...string) bool {
	return slices.ContainsFunc(c.args, func(arg string) bool { return slices.Contains(words, arg) })
}

// hasPrefix reports whether an argument starts with one of prefixes.
func (c command) hasPrefix(prefixes ...string) bool {
	return slices.ContainsFunc(c.args, func(arg string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(arg, p) })
	})
}

// anyContains reports whether an argument holds one of parts.
func (c command) anyContains(parts ...string) bool {
	return slices.ContainsFunc(c.args, func(arg string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(arg, p) })
	})
}

// anyMatch reports whether an argument matches re.
func (c command) anyMatch(re *regexp.Regexp) bool {
	return slices.ContainsFunc(c.args, re.MatchString)
}

// after returns the argument after the first that is flag, or "" when there is none.
func (c command) after(flag string) string {
	if i := slices.Index(c.args, flag); i >= 0 && i+1 < len(c.args) {
		return c.args[i+1]
	}
	return ""
}
