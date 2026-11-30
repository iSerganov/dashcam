package eslogger

import (
	"regexp"
	"strings"
)

// redacted replaces a secret in a stored command line, as D13 does in fixtures.
const redacted = "<redacted>"

// argSep joins the arguments while the rules run. No argument can hold it, since exec passes
// C strings, so splitting on it gives back the same arguments.
const argSep = "\x00"

// Pieces of the rules. A gap is the space between two words, inside one argument such as the
// command string of "sh -c" or across two arguments. A value ends at a gap or a quote.
const (
	gap   = `[\s\x00]+`
	value = `[^\s\x00'"]+`
)

// redactRules run in order over the joined arguments. Each keeps the text that names the
// secret and replaces the secret itself.
var redactRules = []struct {
	re   *regexp.Regexp
	repl string
}{
	// --password x and --password=x, and the same for --token, --secret and --api-key.
	{regexp.MustCompile(`(?i)(--(?:password|token|secret|api-key)(?:=|` + gap + `)['"]?)` + value), "${1}" + redacted},
	// mysql -psecret. Only the attached form is a password: "mysql -p name" prompts for one.
	{regexp.MustCompile(`(\b(?:mysql|mysqldump|mysqladmin|mariadb)\b[^|;&\n]*?` + gap + `-p)` + value), "${1}" + redacted},
	// NAME=value where one underscore-separated part of NAME names a secret, so GITHUB_TOKEN=x
	// and ?access_token=x are redacted and TOKENIZER=1 is not.
	{
		regexp.MustCompile(`(?i)(\b(?:[a-z0-9]+_)*(?:token|secret|password|passwd|auth|api_key)(?:_[a-z0-9]+)*=['"]?)` + value),
		"${1}" + redacted,
	},
	// The user and password of a URL, such as https://user:pass@host.
	{regexp.MustCompile(`(\b[a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s\x00@'"]+@`), "${1}" + redacted + "@"},
	// The value of an Authorization or X-Api-Key header, up to the end of the argument or a quote.
	{regexp.MustCompile(`(?i)(\b(?:authorization|x-api-key):[ \t]*)[^\x00'"\n]+`), "${1}" + redacted},
	// Strings shaped like known API keys and tokens.
	{
		regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|gh[po]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|` +
			`xox[abp]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})`),
		redacted,
	},
	// A PEM private key, up to its END line or the end of the argument.
	{regexp.MustCompile(`-----BEGIN[^\x00]*?-----END[^\x00-]*-----|-----BEGIN[^\x00]*`), redacted},
}

// redactArgs returns args with the secrets in them replaced by <redacted>. It returns args
// itself when nothing matched.
func redactArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	joined := strings.Join(args, argSep)
	line := joined
	for _, r := range redactRules {
		line = r.re.ReplaceAllString(line, r.repl)
	}
	if line == joined {
		return args
	}
	return strings.Split(line, argSep)
}
