package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Placeholders that replace machine-specific values in fixtures (doc/phase-0.md, D13).
const (
	fakeUser = "dev"
	fakeHost = "dev-mac"
	fakeUID  = 501
	fakeGID  = 20
	// fakeWorkdir replaces the folder the spike runs from, the repository checkout.
	fakeWorkdir = "/Users/dev/dashcam"
)

var (
	userHome   = regexp.MustCompile(`/Users/[^/"\s]+`)
	tempFolder = regexp.MustCompile(`/var/folders/[^/"\s]+/[^/"\s]+`)
	ttyDevice  = regexp.MustCompile(`/dev/ttys\d+`)
	uidKeys    = map[string]bool{"uid": true, "euid": true, "ruid": true, "auid": true, "st_uid": true}
	gidKeys    = map[string]bool{"gid": true, "egid": true, "rgid": true, "st_gid": true}
	// deviceKeys hold values that identify this disk, file or login session.
	deviceKeys = map[string]bool{"st_dev": true, "st_ino": true, "st_rdev": true, "asid": true, "session_id": true}
)

// sanitizer rewrites one eslogger JSON line so it holds nothing from the recording machine:
// the repository checkout path, home folders, per-user temp folders, the terminal device, the
// username, the hostname, the user's UID and GID, device and session numbers, and environment
// variable values.
type sanitizer struct {
	names    *regexp.Regexp
	replace  map[string]string
	workdir  string
	uid, gid string
}

func newSanitizer(user string, hosts []string, workdir string, uid, gid int) *sanitizer {
	s := &sanitizer{replace: map[string]string{user: fakeUser}, workdir: workdir,
		uid: strconv.Itoa(uid), gid: strconv.Itoa(gid)}
	quoted := []string{regexp.QuoteMeta(user)}
	for _, h := range hosts {
		if h != "" {
			s.replace[h] = fakeHost
			quoted = append(quoted, regexp.QuoteMeta(h))
		}
	}
	s.names = regexp.MustCompile(`\b(` + strings.Join(quoted, "|") + `)\b`)
	return s
}

func (s *sanitizer) line(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode fixture line: %w", err)
	}
	out, err := json.Marshal(s.walk(v, ""))
	if err != nil {
		return nil, fmt.Errorf("encode fixture line: %w", err)
	}
	return out, nil
}

func (s *sanitizer) walk(v any, key string) any {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			if k == "env" {
				val[k] = redactEnv(child)
				continue
			}
			val[k] = s.walk(child, k)
		}
		return val
	case []any:
		for i, child := range val {
			val[i] = s.walk(child, key)
		}
		return val
	case string:
		return s.text(val)
	case json.Number:
		return s.number(val, key)
	default:
		return v
	}
}

func (s *sanitizer) text(v string) string {
	if s.workdir != "" {
		v = strings.ReplaceAll(v, s.workdir, fakeWorkdir)
	}
	v = userHome.ReplaceAllStringFunc(v, func(home string) string {
		if home == "/Users/Shared" {
			return home
		}
		return "/Users/" + fakeUser
	})
	v = tempFolder.ReplaceAllString(v, "/var/folders/xx/"+fakeUser)
	v = ttyDevice.ReplaceAllString(v, "/dev/ttys000")
	return s.names.ReplaceAllStringFunc(v, func(name string) string { return s.replace[name] })
}

func (s *sanitizer) number(v json.Number, key string) json.Number {
	switch {
	case deviceKeys[key]:
		return "0"
	case uidKeys[key] && v.String() == s.uid:
		return json.Number(strconv.Itoa(fakeUID))
	case gidKeys[key] && v.String() == s.gid:
		return json.Number(strconv.Itoa(fakeGID))
	default:
		return v
	}
}

// redactEnv keeps variable names, which show what a process was given, and drops every value,
// which may hold a token.
func redactEnv(v any) any {
	list, ok := v.([]any)
	if !ok {
		return []any{}
	}
	for i, entry := range list {
		text, _ := entry.(string)
		name, _, _ := strings.Cut(text, "=")
		list[i] = name + "=<redacted>"
	}
	return list
}
