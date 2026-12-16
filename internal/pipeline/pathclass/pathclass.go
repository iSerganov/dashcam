// Package pathclass sorts the paths of file events into the path classes of schema v1 (D8).
// Paths are matched in the form eslogger reports them: /private/etc, /private/var and
// /private/tmp, never their /etc, /var and /tmp aliases.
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
	parts := split(p)
	if class, ok := firstMatch(sensitive, parts); ok {
		return class
	}
	if workspace != "" && (p == workspace || strings.HasPrefix(p, workspace+"/")) {
		return event.PathWorkspace
	}
	if c.inGitWorkTree(p) {
		return event.PathOtherProject
	}
	if class, ok := firstMatch(places, parts); ok {
		return class
	}
	return event.PathOther
}

// inGitWorkTree reports whether a folder above p, below a home folder, holds .git. The home
// folder itself is not looked at: a home kept in git would make every path in it a project.
// Only paths under /Users are looked at, which are on the local disk, so a hung network mount
// cannot stall the caller.
func (c *Classifier) inGitWorkTree(p string) bool {
	const homeDepth = 3 // "/Users/<name>/<folder>" is the first folder below a home
	if !strings.HasPrefix(p, usersRoot+"/") {
		return false
	}
	for dir := path.Dir(p); len(split(dir)) >= homeDepth; dir = path.Dir(dir) {
		found, known := c.gitDirs[dir]
		if !known {
			if len(c.gitDirs) >= maxCachedFolders {
				clear(c.gitDirs)
			}
			found = c.hasGit(dir)
			c.gitDirs[dir] = found
		}
		if found {
			return true
		}
	}
	return false
}

func split(p string) []string {
	return strings.Split(strings.Trim(p, "/"), "/")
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

// places holds the classes that the workspace and other projects win over.
var places = []rule{
	{class: event.PathTemp, match: under("/private/tmp")},
	{class: event.PathTemp, match: under("/private/var/tmp")},
	{class: event.PathTemp, match: under("/private/var/folders/*/*/T")},

	{class: event.PathSystem, match: under("/System")},
	{class: event.PathSystem, match: under("/usr"), except: under("/usr/local")},
	{class: event.PathSystem, match: under("/bin")},
	{class: event.PathSystem, match: under("/sbin")},
	{class: event.PathSystem, match: under("/Library")},
	{class: event.PathSystem, match: under("/private/etc")},
	{class: event.PathSystem, match: under("/Applications")},
}
