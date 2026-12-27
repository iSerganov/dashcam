package service

import (
	"os"
	"strings"
)

// rulePlist is what security prints for the right that dashcamd defines, with its message before it.
const rulePlist = `YES (0)
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>allow-root</key>
	<false/>
	<key>authenticate-user</key>
	<true/>
	<key>class</key>
	<string>user</string>
	<key>default-prompt</key>
	<dict>
		<key></key>
		<string>Pause or resume Dashcam's recording.</string>
	</dict>
	<key>group</key>
	<string>admin</string>
	<key>session-owner</key>
	<false/>
	<key>shared</key>
	<false/>
	<key>timeout</key>
	<integer>10</integer>
</dict>
</plist>
`

func (s *ServiceSuite) TestInspectFindsNothingWrongWithAFreshInstall() {
	i := s.inspected()
	calls := len(s.mac.calls)
	s.Equal(Inspection{}, i.Inspect(s.T().Context()))
	for _, call := range s.mac.calls[calls:] {
		s.Regexp(`^(launchctl print|pgrep|security authorizationdb read) `, call, "it only looks")
	}
}

func (s *ServiceSuite) TestInspectFindsFilesThatOthersThanRootCanChange() {
	cases := []struct {
		name   string
		change func(i *Installer)
		want   string
	}{
		{"a missing program", func(*Installer) { s.Require().NoError(os.Remove(s.at(daemonPath))) }, daemonPath + " is missing"},
		{"a program its group can write to", func(*Installer) {
			s.Require().NoError(os.Chmod(s.at(daemonPath), 0o775)) //nolint:gosec // the mode the check must find
		}, daemonPath + " can be changed by others than root"},
		{"a folder everyone can write to", func(*Installer) {
			s.Require().NoError(os.Chmod(s.at(binDir), 0o777)) //nolint:gosec // the mode the check must find
		}, binDir + " can be changed by others than root"},
		{"a plist that is a link", func(*Installer) {
			s.Require().NoError(os.Remove(s.at(plistPath)))
			s.Require().NoError(os.Symlink(s.at(pathsPath), s.at(plistPath)))
		}, plistPath + " is a link"},
		{"files of another user", func(i *Installer) { i.owner++ }, programDir + " does not belong to root"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			i := s.inspected()
			c.change(i)
			err := i.Inspect(s.T().Context()).Files
			s.Require().ErrorIs(err, ErrFiles)
			s.Contains(err.Error(), c.want)
		})
	}
}

func (s *ServiceSuite) TestInspectTellsAServiceThatIsGoneFromOneThatKeepsEnding() {
	i := s.inspected()
	s.mac.ended = true
	s.Require().ErrorIs(i.Inspect(s.T().Context()).Service, ErrNotRunning)
	s.mac.loaded = false
	s.Require().ErrorIs(i.Inspect(s.T().Context()).Service, ErrNotLoaded)
}

func (s *ServiceSuite) TestInspectFindsARuleThatIsNotDashcamds() {
	cases := []struct{ name, rule string }{
		{"no rule", ""},
		{"a rule that lets root approve", strings.Replace(rulePlist, "<false/>", "<true/>", 1)},
		{"a rule with a longer timeout", strings.Replace(rulePlist, "<integer>10<", "<integer>300<", 1)},
		{"a rule that lacks a key", strings.Replace(rulePlist, "<key>shared</key>", "<key>other</key>", 1)},
		{"something that is no plist", "nothing"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			i := s.inspected()
			s.mac.rule = c.rule
			s.mac.right = c.rule != ""
			s.Require().ErrorIs(i.Inspect(s.T().Context()).Right, ErrRight)
		})
	}
}

// inspected is the installer of a finished install, whose files belong to the user of the test.
func (s *ServiceSuite) inspected() *Installer {
	s.install()
	s.mac.right, s.mac.rule = true, rulePlist
	i := s.installer()
	i.owner = uint32(os.Geteuid()) //nolint:gosec // a UID fits in 32 bits
	return i
}
