package eslogger

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RedactSuite struct {
	suite.Suite
}

func TestRedactSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RedactSuite))
}

type redactCase struct {
	name string
	args []string
	want []string
}

// The key-shaped values below are split in two, so the source holds no string a secret
// scanner would report.
func (s *RedactSuite) TestSecretsAreRedacted() {
	cases := []struct {
		name string
		args []string
		want []string
		leak string
	}{
		{"the value after --password", fields("vault login --password hunter2pass"), fields("vault login --password <redacted>"), "hunter2pass"},
		{"the value of --token=", fields("gh auth --token=abc123def"), fields("gh auth --token=<redacted>"), "abc123def"},
		{"the value of --secret in capitals", fields("deploy --SECRET=s3cr3tval"), fields("deploy --SECRET=<redacted>"), "s3cr3tval"},
		{"the value of --api-key inside sh -c", sh("tool --api-key 'k3yv4lue' run"), sh("tool --api-key '<redacted>' run"), "k3yv4lue"},
		{"a password attached to mysql -p", fields("/usr/local/bin/mysql -uroot -pdbpass99 shop"), fields("/usr/local/bin/mysql -uroot -p<redacted> shop"), "dbpass99"},
		{"a password attached to mysqldump -p inside sh -c", sh("mysqldump -uroot -pdbpass99 shop > shop.sql"), sh("mysqldump -uroot -p<redacted> shop > shop.sql"), "dbpass99"},
		{"an assignment whose name has a TOKEN part", fields("env GITHUB_TOKEN=tok3nvalue gh pr list"), fields("env GITHUB_TOKEN=<redacted> gh pr list"), "tok3nvalue"},
		{"a quoted API_KEY assignment inside sh -c", sh(`OPENAI_API_KEY="k3yv4lue" python run.py`), sh(`OPENAI_API_KEY="<redacted>" python run.py`), "k3yv4lue"},
		{"a token in a URL query", fields("curl https://api.example.com/v1?access_token=qu3ryt0k"), fields("curl https://api.example.com/v1?access_token=<redacted>"), "qu3ryt0k"},
		{"the user and password of a URL", fields("git clone https://dev:p4ssw0rd@git.example.com/r.git"), fields("git clone https://<redacted>@git.example.com/r.git"), "p4ssw0rd"},
		{
			"an Authorization header in its own argument",
			[]string{"curl", "-H", "Authorization: Bearer b34rertok", "https://api.example.com"},
			[]string{"curl", "-H", "Authorization: <redacted>", "https://api.example.com"}, "b34rertok",
		},
		{"an X-Api-Key header inside sh -c", sh("curl --header 'x-api-key: h34derkey' x.example"), sh("curl --header 'x-api-key: <redacted>' x.example"), "h34derkey"},
		{"an sk- key", fields("node call.js sk-" + "proj-AbCdEfGhIjKlMnOpQrStUv"), fields("node call.js <redacted>"), "AbCdEfGhIjKlMnOpQrStUv"},
		{"a GitHub token", sh("echo ghp" + "_AbCdEfGhIjKlMnOpQrStUvWxYz0123 | gh auth login"), sh("echo <redacted> | gh auth login"), "AbCdEfGhIjKlMnOpQrStUvWxYz0123"},
		{"a GitHub fine-grained token", fields("tool github" + "_pat_11AbCdEfG0123456789_xyz"), fields("tool <redacted>"), "11AbCdEfG0123456789_xyz"},
		{"a Slack token", fields("tool xo" + "xb-1234567890-abcdef"), fields("tool <redacted>"), "1234567890-abcdef"},
		{"an AWS access key ID", fields("aws configure set key AK" + "IAEXAMPLEKEY123456"), fields("aws configure set key <redacted>"), "EXAMPLEKEY123456"},
		{
			"a PEM private key up to its END line",
			sh("printf '-----BEGIN " + "PRIVATE KEY-----\nMIIEvQ\n-----END PRIVATE KEY-----' > k.pem"), sh("printf '<redacted>' > k.pem"), "MIIEvQ",
		},
		{
			"a PEM private key with no END line, up to the end of its argument",
			[]string{"tool", "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nb3BlbnNzaA", "next"}, fields("tool <redacted> next"), "b3BlbnNzaA",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got := redactArgs(c.args)
			s.Equal(c.want, got)
			s.NotContains(strings.Join(got, " "), c.leak)
		})
	}
}

func (s *RedactSuite) TestPasswordsGivenToSecurityAreRedacted() {
	s.checkRedacted([]redactCase{
		{
			"a login saved as hex",
			fields("/usr/bin/security add-generic-password -U -a dev -s app -X 7333cr3t"),
			fields("/usr/bin/security add-generic-password -U -a dev -s app -X <redacted>"),
		},
		{
			"a password with spaces, after a service with a shell operator",
			[]string{"security", "add-generic-password", "-s", "R & D", "-T", "", "-w", "my s3cr3t 'pass'", "login.keychain"},
			[]string{"security", "add-generic-password", "-s", "R & D", "-T", "", "-w", "<redacted>", "login.keychain"},
		},
		{
			"a password attached to its flag",
			fields("security add-generic-password -a dev -Uws3cr3t"),
			fields("security add-generic-password -a dev -Uw<redacted>"),
		},
		{
			"the older -p of add-generic-password",
			fields("security add-generic-password -a dev -p s3cr3t"),
			fields("security add-generic-password -a dev -p <redacted>"),
		},
		{
			"an internet password, but not its path",
			fields("security add-internet-password -p /login -w s3cr3t"),
			fields("security add-internet-password -p /login -w <redacted>"),
		},
		{
			"security run by sudo",
			fields("sudo security unlock-keychain -p s3cr3t ci.keychain"),
			fields("sudo security unlock-keychain -p <redacted> ci.keychain"),
		},
		{
			"the old and the new keychain password",
			fields("security set-keychain-password -o 0ld -p s3cr3t"),
			fields("security set-keychain-password -o <redacted> -p <redacted>"),
		},
		{
			"the keychain password of a partition list",
			fields("security set-key-partition-list -S apple: -k s3cr3t ci.keychain"),
			fields("security set-key-partition-list -S apple: -k <redacted> ci.keychain"),
		},
		{
			"the passphrase of an import, but not its keychain",
			fields("security import c.p12 -k ci.keychain -P s3cr3t"),
			fields("security import c.p12 -k ci.keychain -P <redacted>"),
		},
	})
}

func (s *RedactSuite) TestPasswordsGivenToSecurityInsideAShellCommandAreRedacted() {
	s.checkRedacted([]redactCase{
		{
			"a quoted password inside sh -c",
			sh(`security add-generic-password -s "my app" -w 'my s3cr3t' && make`),
			sh(`security add-generic-password -s "my app" -w <redacted> && make`),
		},
		{
			"a password with an escaped quote inside sh -c",
			sh(`security unlock-keychain -p "a\"s3cr3t"; make`),
			sh(`security unlock-keychain -p <redacted>; make`),
		},
		{
			"a password on a continued line inside sh -c",
			sh("security add-generic-password \\\n  -a dev \\\n  -w s3cr3t"),
			sh("security add-generic-password \\\n  -a dev \\\n  -w <redacted>"),
		},
		{
			"two commands inside sh -c",
			sh("security create-keychain -p s3cr3t a; security unlock-keychain -p s3cr3t a"),
			sh("security create-keychain -p <redacted> a; security unlock-keychain -p <redacted> a"),
		},
		{
			"a password inside an eval",
			sh(`eval 'security add-generic-password -a dev -w "my s3cr3t"' < /dev/null`),
			sh(`eval 'security add-generic-password -a dev -w <redacted>' < /dev/null`),
		},
	})
}

func (s *RedactSuite) TestAQuotedPasswordInsideAQuotedEvalLeavesNothingOfIt() {
	got := redactArgs(sh(`eval 'security add-generic-password -a dev -w '\''my s3cr3t'\''' < /dev/null && pwd`))

	s.NotContains(strings.Join(got, " "), "s3cr3t")
}

func (s *RedactSuite) TestLookAlikesAreKept() {
	cases := []struct {
		name string
		args []string
	}{
		{"-p as a port for ssh", fields("ssh -p 8080 dev@dev-mac")},
		{"-p as a proxy tunnel for curl", fields("curl -p -x http://proxy:8080 https://example.com")},
		{"-p as a port for psql", fields("psql -h db -p 5432 shop")},
		{"mysql -p with a space, which prompts and names a database", fields("mysql -p shop")},
		{"a plain URL", fields("curl https://example.com/path?page=2")},
		{"an ssh-style git remote", fields("git clone git@github.com:example/repo.git")},
		{"a variable whose name only starts with TOKEN", fields("env TOKENIZER=1 make")},
		{"a variable whose name only starts with AUTH", fields("env AUTHOR=dev make")},
		{"a word that only contains sk-", fields("open desk-organizer-application-v2")},
		{"-w of find-generic-password, which prints the password", fields("security find-generic-password -w -s app")},
		{"-w at the end of add-generic-password, which prompts", fields("security add-generic-password -a dev -s app -w")},
		{"-w of security import, which takes no value", fields("security import c.p12 -w -k ci.keychain")},
		{"-X of a command after security inside sh -c", sh("security add-generic-password -a dev -w && curl -X DELETE https://example.com")},
		{"no arguments", nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.args, redactArgs(c.args))
		})
	}
}

func (s *RedactSuite) checkRedacted(cases []redactCase) {
	s.T().Helper()
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, redactArgs(c.args))
		})
	}
}

// fields splits a command line written with single spaces into its arguments.
func fields(cmd string) []string {
	return strings.Fields(cmd)
}

// sh returns the arguments of a shell running cmd, the way agents run commands.
func sh(cmd string) []string {
	return []string{"/bin/zsh", "-c", cmd}
}
