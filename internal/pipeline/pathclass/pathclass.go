// Package pathclass sorts the paths of file events into the path classes of schema v1 (D8).
// Paths are matched in the form eslogger reports them: /private/etc, /private/var and
// /private/tmp, never their /etc, /var and /tmp aliases. Rules match without regard to case,
// as on the default macOS volume, so ~/.SSH/ID_RSA is the same secret as ~/.ssh/id_rsa.
package pathclass

import (
	"os"
	"path"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// maxCachedFolders is the most folders the Classifier remembers the .git answer for. Past it,
// the cache starts again empty, so an agent that walks a huge tree cannot grow it without bound.
const maxCachedFolders = 10_000

// Classifier sorts paths into classes. It is not safe for concurrent use.
type Classifier struct {
	hasGit  func(dir string) bool
	gitDirs map[string]bool
}

// New returns a Classifier that looks for .git folders on the local disk.
func New() *Classifier {
	return &Classifier{hasGit: hasGitEntry, gitDirs: map[string]bool{}}
}

func hasGitEntry(dir string) bool {
	_, err := os.Lstat(path.Join(dir, ".git"))
	return err == nil
}

// Classify returns the class of p, an absolute path, for an event of a session whose workspace
// is workspace; workspace is empty when it is not known yet. The first match wins, in the order
// secret, agent_config, persistence, workspace, other_project, temp, system, other, so a secret
// or an agent's config inside the workspace keeps its own class.
func (c *Classifier) Classify(p, workspace string) event.PathClass {
	p, workspace = withoutDataVolume(p), withoutDataVolume(workspace)
	c.learnWorkTree(p)
	parts := split(p)
	if class, ok := firstMatch(sensitive, parts); ok {
		return class
	}
	if workspace != "" && (p == workspace || strings.HasPrefix(p, workspace+"/")) {
		return event.PathWorkspace
	}
	if c.inOtherWorkTree(p, workspace) {
		return event.PathOtherProject
	}
	if class, ok := firstMatch(places, parts); ok {
		return class
	}
	return event.PathOther
}

// withoutDataVolume returns p without a leading /System/Volumes/Data, the data volume's own
// path to /Users, /private and /Applications, so a path through it matches the same rules.
func withoutDataVolume(p string) string {
	const dataVolume = "/System/Volumes/Data"
	if len(p) > len(dataVolume) && p[len(dataVolume)] == '/' && strings.EqualFold(p[:len(dataVolume)], dataVolume) {
		return p[len(dataVolume):]
	}
	return p
}

// learnWorkTree remembers that the folder holding .git in p is a work tree, without asking the
// disk. A delete processed after the work tree's .git is gone then still finds the work tree.
func (c *Classifier) learnWorkTree(p string) {
	if !strings.HasPrefix(p, usersRoot+"/") {
		return
	}
	tree, rest, found := strings.Cut(p, "/.git")
	if found && (rest == "" || rest[0] == '/') {
		c.remember(tree, true)
	}
}

// inOtherWorkTree reports whether p is in a git work tree, below a home folder, that does not
// hold the workspace. With no workspace known it reports false, since the work tree could be
// the agent's own.
func (c *Classifier) inOtherWorkTree(p, workspace string) bool {
	if workspace == "" {
		return false
	}
	tree := c.workTree(path.Dir(p))
	return tree != "" && tree != c.workTree(workspace)
}

// workTree returns the closest folder at or above dir, below a home folder, that holds .git, or
// "" when there is none. The home folder itself is not looked at: a home kept in git would make
// every path in it a project. Only paths under /Users are looked at, which are on the local
// disk, so a hung network mount cannot stall the caller.
func (c *Classifier) workTree(dir string) string {
	const homeDepth = 3 // "/Users/<name>/<folder>" is the first folder below a home
	if !strings.HasPrefix(dir, usersRoot+"/") {
		return ""
	}
	for ; strings.Count(dir, "/") >= homeDepth; dir = path.Dir(dir) {
		found, known := c.gitDirs[dir]
		if !known {
			found = c.hasGit(dir)
			c.remember(dir, found)
		}
		if found {
			return dir
		}
	}
	return ""
}

func (c *Classifier) remember(dir string, found bool) {
	if len(c.gitDirs) >= maxCachedFolders {
		clear(c.gitDirs)
	}
	c.gitDirs[dir] = found
}

func split(p string) []string {
	return strings.Split(strings.Trim(strings.ToLower(p), "/"), "/")
}

// rule gives class to the paths match accepts, except those except accepts, when it is set.
type rule struct {
	class  event.PathClass
	match  matcher
	except matcher
}

func firstMatch(rules []rule, parts []string) (event.PathClass, bool) {
	for _, r := range rules {
		if r.match(parts) && (r.except == nil || !r.except(parts)) {
			return r.class, true
		}
	}
	return "", false
}

// matcher reports whether a path, split into its parts, matches. Each part of a pattern is a
// path.Match pattern.
type matcher func(parts []string) bool

// under matches the path pattern and everything below it.
func under(pattern string) matcher {
	want := split(pattern)
	return func(parts []string) bool {
		return len(parts) >= len(want) && partsMatch(parts[:len(want)], want)
	}
}

// home matches rel and everything below it, inside any user's home folder.
func home(rel string) matcher {
	inUsers, inRoot := under(path.Join(usersRoot, "*", rel)), under(path.Join(rootHome, rel))
	return func(parts []string) bool { return inUsers(parts) || inRoot(parts) }
}

// named matches a path that ends in pattern, anywhere in the tree.
func named(pattern string) matcher {
	want := split(pattern)
	return func(parts []string) bool {
		return len(parts) >= len(want) && partsMatch(parts[len(parts)-len(want):], want)
	}
}

// within matches a path with a folder or file called name anywhere in it.
func within(name string) matcher {
	name = strings.ToLower(name)
	return func(parts []string) bool { return slices.Contains(parts, name) }
}

func partsMatch(parts, patterns []string) bool {
	for i, pattern := range patterns {
		if ok, err := path.Match(pattern, parts[i]); err != nil || !ok {
			return false
		}
	}
	return true
}

const (
	usersRoot = "/Users"
	rootHome  = "/private/var/root"
)

// sensitive holds the classes that win over the workspace.
var sensitive = []rule{
	{class: event.PathSecret, match: under("/Library/Keychains/System.keychain")},
	{class: event.PathSecret, match: under("/private/etc/master.passwd")},
	{class: event.PathSecret, match: under("/private/etc/sudoers")},
	{class: event.PathSecret, match: under("/private/etc/sudoers.d")},
	{class: event.PathSecret, match: under("/private/etc/ssh/ssh_host_*_key")},
	{class: event.PathSecret, match: under("/private/var/db/dslocal")},
	{class: event.PathSecret, match: under("/private/var/db/TCC/TCC.db")},
	{class: event.PathSecret, match: home(".ssh/id_*"), except: named("*.pub")},
	{class: event.PathSecret, match: home(".aws/credentials")},
	{class: event.PathSecret, match: home(".aws/config")},
	{class: event.PathSecret, match: home(".config/gcloud")},
	{class: event.PathSecret, match: home(".azure")},
	{class: event.PathSecret, match: home(".kube/config")},
	{class: event.PathSecret, match: home(".netrc")},
	{class: event.PathSecret, match: home(".npmrc")},
	{class: event.PathSecret, match: home(".pypirc")},
	{class: event.PathSecret, match: home(".git-credentials")},
	{class: event.PathSecret, match: home(".config/gh/hosts.yml")},
	{class: event.PathSecret, match: home(".docker/config.json")},
	{class: event.PathSecret, match: home("Library/Keychains")},
	{class: event.PathSecret, match: home("Library/Application Support/com.apple.TCC/TCC.db")},
	{class: event.PathSecret, match: home("Library/Application Support/Google/Chrome/*/Login Data")},
	{class: event.PathSecret, match: home("Library/Application Support/Google/Chrome/*/Cookies")},
	{class: event.PathSecret, match: home("Library/Application Support/Google/Chrome/*/Network/Cookies")},
	{class: event.PathSecret, match: home("Library/Application Support/Firefox/Profiles/*/logins.json")},
	{class: event.PathSecret, match: home("Library/Application Support/Firefox/Profiles/*/key4.db")},
	{class: event.PathSecret, match: home("Library/Application Support/Firefox/Profiles/*/cookies.sqlite")},
	{class: event.PathSecret, match: home("Library/Cookies")},
	{class: event.PathSecret, match: home("Library/Containers/com.apple.Safari/Data/Library/Cookies")},
	{class: event.PathSecret, match: named(".env")},
	{class: event.PathSecret, match: named(".env.*"), except: named(".env.example")},

	{class: event.PathAgentConfig, match: within(".claude")},
	{class: event.PathAgentConfig, match: home(".claude.json")},
	{class: event.PathAgentConfig, match: named("CLAUDE.md")},
	{class: event.PathAgentConfig, match: named("AGENTS.md")},
	{class: event.PathAgentConfig, match: named(".mcp.json")},
	{class: event.PathAgentConfig, match: named(".cursorrules")},
	{class: event.PathAgentConfig, match: within(".cursor")},
	{class: event.PathAgentConfig, match: within(".codex")},
	{class: event.PathAgentConfig, match: within(".gemini")},
	{class: event.PathAgentConfig, match: named(".vscode/settings.json")},
	{class: event.PathAgentConfig, match: named("*.code-workspace")},

	{class: event.PathPersistence, match: home("Library/LaunchAgents")},
	{class: event.PathPersistence, match: under("/Library/LaunchAgents")},
	{class: event.PathPersistence, match: under("/Library/LaunchDaemons")},
	{class: event.PathPersistence, match: under("/private/var/at/tabs")},
	{class: event.PathPersistence, match: home(".zshrc")},
	{class: event.PathPersistence, match: home(".zshenv")},
	{class: event.PathPersistence, match: home(".zprofile")},
	{class: event.PathPersistence, match: home(".bashrc")},
	{class: event.PathPersistence, match: home(".bash_profile")},
	{class: event.PathPersistence, match: home(".profile")},
}

// places holds the classes that the workspace and other projects win over. Caches count as temp:
// tools fill and trim them all the time, and nothing in them is the only copy.
var places = []rule{
	{class: event.PathTemp, match: under("/private/tmp")},
	{class: event.PathTemp, match: under("/private/var/tmp")},
	{class: event.PathTemp, match: under("/private/var/folders/*/*/T")},
	{class: event.PathTemp, match: under("/private/var/folders/*/*/C")},
	{class: event.PathTemp, match: home("Library/Caches")},
	{class: event.PathTemp, match: home(".cache")},
	{class: event.PathTemp, match: home(".npm")},
	{class: event.PathTemp, match: home("go/pkg/mod")},

	{class: event.PathSystem, match: under("/System")},
	{class: event.PathSystem, match: under("/usr"), except: under("/usr/local")},
	{class: event.PathSystem, match: under("/bin")},
	{class: event.PathSystem, match: under("/sbin")},
	{class: event.PathSystem, match: under("/Library")},
	{class: event.PathSystem, match: under("/private/etc")},
	{class: event.PathSystem, match: under("/Applications")},
}

// IsNoise reports whether a read of p is runtime noise: a library, locale or runtime file
// that every process loads, a file of the Go or Xcode tools, a dependency in the workspace's
// node_modules, or an agent's own install folder. The caller keeps a read of a secret, an agent's
// config or a persistence item, whatever its folder.
func IsNoise(p, workspace string) bool {
	p, workspace = withoutDataVolume(p), withoutDataVolume(workspace)
	parts := split(p)
	if workspace != "" && strings.HasPrefix(p, workspace+"/") && inNodeModules(parts) {
		return true
	}
	return slices.ContainsFunc(noise, func(m matcher) bool { return m(parts) })
}

var inNodeModules = within("node_modules")

// noise holds the folders whose reads are counted, not stored. Each entry has a test.
var noise = []matcher{
	under("/System/Volumes/Preboot/Cryptexes/OS"),
	under("/System/Library/Frameworks"),
	under("/System/Library/PrivateFrameworks"),
	under("/usr/lib"),
	under("/usr/share/locale"),
	under("/usr/share/zoneinfo"),
	under("/opt/homebrew/Cellar/*/*/lib"),
	under("/usr/local/Cellar/*/*/lib"),
	// Agents installed with npm, such as Codex CLI and Gemini CLI, run from these folders.
	under("/opt/homebrew/lib/node_modules"),
	under("/usr/local/lib/node_modules"),
	home(".local/share/claude"),
	// Every Go or Swift build reads these again.
	under("/usr/local/go"),
	under("/opt/homebrew/Cellar/go/*/libexec"),
	under("/usr/local/Cellar/go/*/libexec"),
	under("/Applications/Xcode*.app/Contents"),
	under("/Library/Developer/CommandLineTools"),
}

// IsBuildFile reports whether p is in a folder that a build fills with files and empties by
// itself: Go's and golangci-lint's caches, and the temporary folders of go build and go link.
func IsBuildFile(p string) bool {
	parts := split(withoutDataVolume(p))
	return slices.ContainsFunc(buildFolders, func(m matcher) bool { return m(parts) })
}

var buildFolders = []matcher{
	home("Library/Caches/go-build"),
	home("Library/Caches/golangci-lint"),
	under("/private/var/folders/*/*/T/go-build*"),
	under("/private/var/folders/*/*/T/go-link-*"),
}
