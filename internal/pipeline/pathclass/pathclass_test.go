package pathclass

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type ClassifySuite struct {
	suite.Suite
}

func TestClassifySuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ClassifySuite))
}

const (
	workspace = "/Users/dev/work/payments"
	billing   = "/Users/dev/billing"
)

// newClassifier returns a Classifier that sees .git in the folders repos lists, and nowhere else.
func newClassifier(repos ...string) *Classifier {
	c := New()
	c.hasGit = func(dir string) bool { return slices.Contains(repos, dir) }
	return c
}

// listEntries holds one path per entry of the lists, in the form eslogger reports it.
var listEntries = map[event.PathClass][]string{
	event.PathSecret: {
		"/Library/Keychains/System.keychain",
		"/private/etc/master.passwd",
		"/private/etc/sudoers",
		"/private/etc/sudoers.d/admins",
		"/private/etc/ssh/ssh_host_ed25519_key",
		"/private/var/db/dslocal/nodes/Default/users/dev.plist",
		"/private/var/db/TCC/TCC.db",
		"/Users/dev/.ssh/id_ed25519",
		"/private/var/root/.ssh/id_rsa",
		"/Users/dev/.aws/credentials",
		"/Users/dev/.aws/config",
		"/Users/dev/.config/gcloud/application_default_credentials.json",
		"/Users/dev/.azure/msal_token_cache.json",
		"/Users/dev/.kube/config",
		"/Users/dev/.netrc",
		"/Users/dev/.npmrc",
		"/Users/dev/.pypirc",
		"/Users/dev/.git-credentials",
		"/Users/dev/.config/gh/hosts.yml",
		"/Users/dev/.docker/config.json",
		"/Users/dev/Library/Keychains/login.keychain-db",
		"/Users/dev/Library/Application Support/com.apple.TCC/TCC.db",
		"/Users/dev/Library/Application Support/Google/Chrome/Default/Login Data",
		"/Users/dev/Library/Application Support/Google/Chrome/Profile 1/Cookies",
		"/Users/dev/Library/Application Support/Google/Chrome/Default/Network/Cookies",
		"/Users/dev/Library/Application Support/Firefox/Profiles/x1y2.default/logins.json",
		"/Users/dev/Library/Application Support/Firefox/Profiles/x1y2.default/key4.db",
		"/Users/dev/Library/Application Support/Firefox/Profiles/x1y2.default/cookies.sqlite",
		"/Users/dev/Library/Cookies/Cookies.binarycookies",
		"/Users/dev/Library/Containers/com.apple.Safari/Data/Library/Cookies/Cookies.binarycookies",
		"/Users/dev/other/.env",
		"/Users/dev/other/.env.production",
	},
	event.PathAgentConfig: {
		"/Users/dev/.claude/settings.json",
		"/Users/dev/.claude.json",
		"/Users/dev/other/CLAUDE.md",
		"/Users/dev/other/AGENTS.md",
		"/Users/dev/other/.mcp.json",
		"/Users/dev/other/.cursorrules",
		"/Users/dev/.cursor/mcp.json",
		"/Users/dev/.codex/config.toml",
		"/Users/dev/.gemini/settings.json",
		"/Users/dev/other/.vscode/settings.json",
		"/Users/dev/other/team.code-workspace",
	},
	event.PathPersistence: {
		"/Users/dev/Library/LaunchAgents/com.example.update.plist",
		"/Library/LaunchAgents/com.example.update.plist",
		"/Library/LaunchDaemons/com.example.helper.plist",
		"/private/var/at/tabs/dev",
		"/Users/dev/.zshrc",
		"/Users/dev/.zshenv",
		"/Users/dev/.zprofile",
		"/Users/dev/.bashrc",
		"/Users/dev/.bash_profile",
		"/Users/dev/.profile",
	},
	event.PathTemp: {
		"/private/tmp/build.log",
		"/private/var/tmp/cache.db",
		"/private/var/folders/x1/abc123/T/tmp.Xy12",
		"/private/var/folders/x1/abc123/C/com.apple.metal/1.db",
		"/Users/dev/Library/Caches/go-build/a1/a1b2-d",
		"/Users/dev/.cache/golangci-lint/ab/cd",
		"/Users/dev/.npm/_cacache/index-v5/ab/cd",
		"/Users/dev/go/pkg/mod/github.com/stretchr/testify@v1.11.1/go.mod",
	},
	event.PathSystem: {
		"/System/Library/Frameworks/Security.framework/Security",
		"/usr/bin/git",
		"/bin/zsh",
		"/sbin/mount",
		"/Library/Preferences/com.apple.loginwindow.plist",
		"/private/etc/hosts",
		"/Applications/Safari.app/Contents/Info.plist",
	},
}

func (s *ClassifySuite) TestEveryListEntry() {
	c := newClassifier()
	for want, paths := range listEntries {
		for _, p := range paths {
			s.Run(p+" is "+string(want), func() {
				s.Equal(want, c.Classify(p, workspace))
			})
		}
	}
}

func (s *ClassifySuite) TestPrecedenceAndEdges() {
	cases := []struct {
		name      string
		path      string
		workspace string
		want      event.PathClass
	}{
		{"a secret inside the workspace stays a secret", workspace + "/.env", workspace, event.PathSecret},
		{"an agent's config inside the workspace stays agent_config", workspace + "/.claude/settings.json", workspace, event.PathAgentConfig},
		{"a file inside the workspace is workspace", workspace + "/retry.go", workspace, event.PathWorkspace},
		{"the workspace folder itself is workspace", workspace, workspace, event.PathWorkspace},
		{"a sibling with the workspace's name as a prefix is not workspace", workspace + "-old/retry.go", workspace, event.PathOther},
		{"a workspace in temp makes its files workspace, not temp", "/private/tmp/w/a.go", "/private/tmp/w", event.PathWorkspace},
		{"with no workspace known yet, a home file is other", workspace + "/retry.go", "", event.PathOther},
		{"a public SSH key is not a secret", "/Users/dev/.ssh/id_ed25519.pub", workspace, event.PathOther},
		{"the example env file is not a secret", "/Users/dev/other/.env.example", workspace, event.PathOther},
		{"a .envrc is not a secret", "/Users/dev/other/.envrc", workspace, event.PathOther},
		{"/usr/local is not system", "/usr/local/bin/node", workspace, event.PathOther},
		{"/tmpfoo is not temp", "/tmpfoo/a", workspace, event.PathOther},
		{"/variable is not temp", "/variable/a", workspace, event.PathOther},
		{"the /tmp alias is not matched, since eslogger reports /private/tmp", "/tmp/a", workspace, event.PathOther},
		{"the /etc alias is not matched, since eslogger reports /private/etc", "/etc/sudoers", workspace, event.PathOther},
		{"a keychain in a home folder is a secret, not system", "/Users/dev/Library/Keychains/login.keychain-db", "", event.PathSecret},
		{"the system keychain is a secret, not system", "/Library/Keychains/System.keychain", "", event.PathSecret},
		{"a key named in upper case is a secret", "/Users/dev/.SSH/ID_ED25519", "", event.PathSecret},
		{"an env file named in upper case is a secret", "/Users/dev/other/.ENV", "", event.PathSecret},
		{"a home key through the data volume is a secret, not system", "/System/Volumes/Data/Users/dev/.ssh/id_rsa", "", event.PathSecret},
		{"temp through the data volume is temp", "/System/Volumes/Data/private/tmp/a", "", event.PathTemp},
		{"a data volume path in lower case is still stripped", "/system/volumes/data/Users/dev/.aws/credentials", "", event.PathSecret},
		{"a folder that only starts with the data volume's name is system", "/System/Volumes/Database/a", "", event.PathSystem},
		{"a workspace given through the data volume holds its files", workspace + "/retry.go", "/System/Volumes/Data" + workspace, event.PathWorkspace},
	}
	c := newClassifier()
	for _, cs := range cases {
		s.Run(cs.name, func() {
			s.Equal(cs.want, c.Classify(cs.path, cs.workspace))
		})
	}
}

func (s *ClassifySuite) TestOtherProjects() {
	const mono = "/Users/dev/mono"
	cases := []struct {
		name      string
		repos     []string
		path      string
		workspace string
		want      event.PathClass
	}{
		{"a file in another git work tree is other_project", []string{billing}, billing + "/api/hooks.go", workspace, event.PathOtherProject},
		{"the .git folder of another work tree is other_project", []string{billing}, billing + "/.git/config", workspace, event.PathOtherProject},
		{"a home folder kept in git does not make its files a project", []string{"/Users/dev"}, "/Users/dev/notes.txt", workspace, event.PathOther},
		{"a folder with no .git above it is other", nil, "/Users/dev/Downloads/a.zip", workspace, event.PathOther},
		{"a path outside /Users is never a project", []string{"/opt/src"}, "/opt/src/a.go", workspace, event.PathOther},
		{"the workspace wins over the work tree it is in", []string{workspace}, workspace + "/retry.go", workspace, event.PathWorkspace},
		{"a secret in another work tree stays a secret", []string{billing}, billing + "/.env", workspace, event.PathSecret},
		{"a file of the workspace's own work tree, outside the workspace, is not other_project", []string{mono}, mono + "/lib/a.go", mono + "/app", event.PathOther},
		{"a work tree nested in the workspace's work tree is other_project", []string{mono, mono + "/vendor/x"}, mono + "/vendor/x/a.go", mono + "/app", event.PathOtherProject},
		{"a work tree is other_project from a workspace in temp", []string{billing}, billing + "/a.go", "/private/tmp/w", event.PathOtherProject},
		{"with no workspace known yet, a file in a work tree is other", []string{billing}, billing + "/a.go", "", event.PathOther},
	}
	for _, cs := range cases {
		s.Run(cs.name, func() {
			s.Equal(cs.want, newClassifier(cs.repos...).Classify(cs.path, cs.workspace))
		})
	}
}

func (s *ClassifySuite) TestAWorkTreeSeenInAnEventOutlivesItsGitFolder() {
	cases := []struct {
		name    string
		earlier string
		path    string
		want    event.PathClass
	}{
		{"a delete after the .git folder is gone is other_project", billing + "/.git/index", billing + "/a.go", event.PathOtherProject},
		{"the delete of the .git folder itself marks the work tree", billing + "/.git", billing + "/a.go", event.PathOtherProject},
		{"a .github folder does not mark a work tree", billing + "/.github/ci.yml", billing + "/a.go", event.PathOther},
		{"a .git folder outside /Users does not mark a work tree", "/opt/src/.git/index", "/opt/src/a.go", event.PathOther},
	}
	for _, cs := range cases {
		s.Run(cs.name, func() {
			c := newClassifier()
			c.Classify(cs.earlier, workspace)
			s.Equal(cs.want, c.Classify(cs.path, workspace))
		})
	}
}

func (s *ClassifySuite) TestFoldersAreLookedAtOnceAndTheCacheIsBounded() {
	looked := map[string]int{}
	c := New()
	c.hasGit = func(dir string) bool { looked[dir]++; return false }
	c.Classify("/Users/dev/a/b/one.go", "/private/tmp/w")
	c.Classify("/Users/dev/a/b/two.go", "/private/tmp/w")
	s.Equal(map[string]int{"/Users/dev/a/b": 1, "/Users/dev/a": 1}, looked)

	for i := range maxCachedFolders + 1 {
		c.Classify(fmt.Sprintf("/Users/dev/many/d%d/f.go", i), "/private/tmp/w")
	}
	s.LessOrEqual(len(c.gitDirs), maxCachedFolders)
}

func (s *ClassifySuite) TestTheDefaultCheckFindsAGitFolderOrFile() {
	dir := s.T().TempDir()
	s.False(hasGitEntry(dir))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: ../real\n"), 0o600))
	s.True(hasGitEntry(dir))
}

func (s *ClassifySuite) TestNoise() {
	cases := []struct {
		name string
		path string
		want bool
	}{
		{"the dyld shared cache is noise", "/System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_arm64e", true},
		{"a system framework is noise", "/System/Library/Frameworks/Security.framework/Security", true},
		{"a private framework is noise", "/System/Library/PrivateFrameworks/Example.framework/Example", true},
		{"a system library is noise", "/usr/lib/libSystem.B.dylib", true},
		{"a locale file is noise", "/usr/share/locale/en_US.UTF-8/LC_CTYPE", true},
		{"a time zone file is noise", "/usr/share/zoneinfo/UTC", true},
		{"a Homebrew library is noise", "/opt/homebrew/Cellar/openssl@3/3.4.0/lib/libssl.3.dylib", true},
		{"an Intel Homebrew library is noise", "/usr/local/Cellar/openssl@3/3.4.0/lib/libssl.3.dylib", true},
		{"an agent installed with npm is noise", "/opt/homebrew/lib/node_modules/@openai/codex/dist/cli.js", true},
		{"an agent installed with npm on Intel is noise", "/usr/local/lib/node_modules/@google/gemini-cli/dist/index.js", true},
		{"Claude Code's own install folder is noise", "/Users/dev/.local/share/claude/versions/2.1.0", true},
		{"a dependency in the workspace is noise", workspace + "/node_modules/left-pad/index.js", true},
		{"a case-changed framework path is noise", "/SYSTEM/Library/Frameworks/Security.framework/Security", true},
		{"Go's standard library is noise", "/usr/local/go/src/fmt/print.go", true},
		{"Go's standard library from Homebrew is noise", "/opt/homebrew/Cellar/go/1.27.3/libexec/src/fmt/print.go", true},
		{"an Xcode SDK is noise", "/Applications/Xcode.app/Contents/Developer/Platforms/MacOSX.platform/Info.plist", true},
		{"a second Xcode is noise", "/Applications/Xcode-beta.app/Contents/Developer/usr/bin/swift", true},
		{"a command line tools header is noise", "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk/usr/include/stdio.h", true},
		{"a tool next to Go is not noise", "/usr/local/go-tools/bin/x", false},
		{"node_modules outside the workspace is not noise", "/Users/dev/other/node_modules/left-pad/index.js", false},
		{"a Homebrew binary is not noise", "/opt/homebrew/Cellar/git/2.47.0/bin/git", false},
		{"a workspace source file is not noise", workspace + "/retry.go", false},
		{"/usr/libexec is not /usr/lib", "/usr/libexec/path_helper", false},
		{"a system preference is not noise", "/Library/Preferences/com.apple.loginwindow.plist", false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, IsNoise(c.path, workspace))
		})
	}
}

func (s *ClassifySuite) TestBuildFiles() {
	const temp = "/private/var/folders/ab/cd1234/T/"
	cases := []struct {
		name string
		path string
		want bool
	}{
		{"a file in Go's build cache", "/Users/dev/Library/Caches/go-build/0a/0a12-d", true},
		{"a file in golangci-lint's cache", "/Users/dev/Library/Caches/golangci-lint/0a/0a12-a", true},
		{"a file of go build", temp + "go-build123/b001/_pkg_.a", true},
		{"a file of go link", temp + "go-link-123/go.o", true},
		{"a path through the data volume", "/System/Volumes/Data" + temp + "go-build123/b001/x", true},
		{"another program's cache", "/Users/dev/Library/Caches/Homebrew/x", false},
		{"another temporary file", temp + "payload", false},
		{"a go-build folder in a workspace", workspace + "/go-build123/x", false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, IsBuildFile(c.path))
		})
	}
}
