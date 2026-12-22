package score

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/iSerganov/dashcam/internal/event"
)

// command is a command line as the rules read it: the program's base name and its arguments,
// each in lower case and matched on its own, so a word inside a path or a URL does not match.
// The zero command is not a command, and no rule matches it.
type command struct {
	name string
	args []string
}

// commandOf returns the command line of an exec. eslogger reports a script that a shebang line
// runs, such as Homebrew's aws or Google's gcloud, as an exec of its interpreter with the script
// as the first argument, so the script's name stands for the program then.
//
// A sudo event is not read: it holds only the path of the program sudo ran, never its
// arguments, and that program's own exec follows with them.
func commandOf(ev *event.Event) command {
	if ev.Kind != event.KindProcExec || len(ev.Proc.Args) == 0 {
		return command{}
	}
	program := ev.Proc.Exe
	if program == "" {
		program = ev.Proc.Args[0]
	}
	c := command{name: strings.ToLower(path.Base(program)), args: make([]string, 0, len(ev.Proc.Args)-1)}
	for _, arg := range ev.Proc.Args[1:] {
		c.args = append(c.args, strings.ToLower(arg))
	}
	if interpreter(c.name) && len(c.args) > 0 && !strings.HasPrefix(c.args[0], "-") {
		c.name, c.args = path.Base(c.args[0]), c.args[1:]
	}
	return c
}

// shells run their -c argument as a script, where kill is a builtin and starts no process.
var shells = []string{"sh", "bash", "zsh", "dash", "ksh"}

func interpreter(name string) bool {
	return slices.Contains(shells, name) || strings.HasPrefix(name, "python") ||
		slices.Contains([]string{"node", "ruby", "perl"}, name)
}

// has reports whether an argument is one of words.
func (c command) has(words ...string) bool {
	return slices.ContainsFunc(c.args, func(arg string) bool { return slices.Contains(words, arg) })
}

// anyContains reports whether an argument holds one of parts.
func (c command) anyContains(parts ...string) bool {
	return slices.ContainsFunc(c.args, func(arg string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(arg, p) })
	})
}

// anyMatch reports whether an argument holds part and matches re. part is a plain substring of
// every match, found far faster than re runs.
func (c command) anyMatch(part string, re *regexp.Regexp) bool {
	return slices.ContainsFunc(c.args, func(arg string) bool { return strings.Contains(arg, part) && re.MatchString(arg) })
}

// shellKills reports whether a shell's script runs kill on pid, or with a word that holds one of
// names, as in "kill -9 4242" or "kill $(pgrep dashcamd)". An empty pid matches no word.
func (c command) shellKills(pid string, names ...string) bool {
	if !slices.Contains(shells, c.name) {
		return false
	}
	target := func(w string) bool {
		return w == pid || slices.ContainsFunc(names, func(n string) bool { return strings.Contains(w, n) })
	}
	return slices.ContainsFunc(c.args, func(arg string) bool {
		if !strings.Contains(arg, "kill") {
			return false
		}
		words := strings.FieldsFunc(arg, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(";&|()`'\"$", r) })
		return slices.Contains(words, "kill") && slices.ContainsFunc(words, target)
	})
}
