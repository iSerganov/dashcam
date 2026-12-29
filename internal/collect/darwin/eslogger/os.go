package eslogger

import (
	"cmp"
	"encoding/json"
	"net/url"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/event"
)

// decodeLaunchItemAdd records the program a new login or launch item runs, or the item's
// plist when it names no program.
func decodeLaunchItemAdd(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		requester

		Item struct {
			URL string `json:"item_url"`
		} `json:"item"`
		ExecutablePath string `json:"executable_path"`
	}](raw)
	if err != nil {
		return false, err
	}
	p.setActor(rec)
	return true, setFile(rec, event.KindOSPersist, "executable_path", file{Path: cmp.Or(p.ExecutablePath, fileURLPath(p.Item.URL))})
}

// fileURLPath returns the path of a file:// URL, or "" for any other string.
func fileURLPath(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	return u.Path
}

// decodeTaskAccess decodes get_task, trace and remote_thread_create: Proc reached into the
// memory of Target.
func decodeTaskAccess(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		Target *process `json:"target"`
	}](raw)
	if err != nil {
		return false, err
	}
	if p.Target == nil || p.Target.AuditToken.PID == 0 {
		return false, errMissing("target.audit_token.pid")
	}
	target := p.Target.proc()
	rec.Event.Kind = event.KindOSTaskAccess
	rec.Event.Target = &target
	return true, nil
}
