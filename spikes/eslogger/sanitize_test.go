package main

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type SanitizeSuite struct {
	suite.Suite
}

func TestSanitizeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SanitizeSuite))
}

func (s *SanitizeSuite) TestLine() {
	clean := newSanitizer("jdoe", []string{"jdoes-mbp.local", "jdoes-mbp"}, "/Users/jdoe/code/dashcam", 502, 21)
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"the repository checkout path becomes /Users/dev/dashcam",
			`{"path":"/Users/jdoe/code/dashcam/bin/spike-eslogger"}`, `{"path":"/Users/dev/dashcam/bin/spike-eslogger"}`},
		{"the terminal device number is replaced",
			`{"path":"/dev/ttys006"}`, `{"path":"/dev/ttys000"}`},
		{"own home folder becomes /Users/dev",
			`{"path":"/Users/jdoe/work/x.go"}`, `{"path":"/Users/dev/work/x.go"}`},
		{"another user's home folder is replaced too",
			`{"path":"/Users/alice/.ssh/id_rsa"}`, `{"path":"/Users/dev/.ssh/id_rsa"}`},
		{"the shared folder is kept",
			`{"path":"/Users/Shared/file"}`, `{"path":"/Users/Shared/file"}`},
		{"per-user temp folder ID is replaced",
			`{"path":"/private/var/folders/q1/zx9_abc/T/dashcam-replay.1/a"}`,
			`{"path":"/private/var/folders/xx/dev/T/dashcam-replay.1/a"}`},
		{"username in free text is replaced as a whole word",
			`{"args":["chown","jdoe:staff","f"]}`, `{"args":["chown","dev:staff","f"]}`},
		{"a word that only contains the username is kept",
			`{"args":["jdoemail"]}`, `{"args":["jdoemail"]}`},
		{"full and short hostname are replaced",
			`{"a":"jdoes-mbp.local","b":"ssh jdoes-mbp"}`, `{"a":"dev-mac","b":"ssh dev-mac"}`},
		{"the user's UID and GID become the defaults",
			`{"audit_token":{"euid":502,"ruid":502,"egid":21},"stat":{"st_uid":502,"st_gid":21}}`,
			`{"audit_token":{"egid":20,"euid":501,"ruid":501},"stat":{"st_gid":20,"st_uid":501}}`},
		{"root's UID is kept",
			`{"euid":0}`, `{"euid":0}`},
		{"device, inode and session numbers are zeroed",
			`{"st_dev":16777234,"st_ino":9876543,"asid":100123}`, `{"asid":0,"st_dev":0,"st_ino":0}`},
		{"environment values are redacted and names kept",
			`{"env":["GITHUB_TOKEN=ghp_secret","PATH=/usr/bin","EMPTY="]}`,
			`{"env":["GITHUB_TOKEN=<redacted>","PATH=<redacted>","EMPTY=<redacted>"]}`},
		{"PIDs and other numbers are kept",
			`{"pid":4242,"pidversion":7}`, `{"pid":4242,"pidversion":7}`},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got, err := clean.line([]byte(c.in))
			s.Require().NoError(err)
			s.JSONEq(c.want, string(got))
		})
	}
}

func (s *SanitizeSuite) TestLineRejectsInvalidJSON() {
	_, err := newSanitizer("jdoe", nil, "", 502, 21).line([]byte("{not json"))
	s.Error(err)
}
