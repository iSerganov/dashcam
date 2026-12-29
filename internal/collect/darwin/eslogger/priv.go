package eslogger

import (
	"cmp"
	"encoding/json"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/event"
)

// userChange decodes sudo and su, whose payloads share their field names. A UID eslogger
// prints as null stays nil, so an unknown user is never stored as root.
func userChange(kind event.Kind) decodeFunc {
	return func(raw json.RawMessage, rec *collect.Record) (bool, error) {
		p, err := payload[struct {
			Success bool   `json:"success"`
			FromUID *int   `json:"from_uid"`
			ToUID   *int   `json:"to_uid"`
			ToUser  string `json:"to_username"`
			Command string `json:"command"`
			Shell   string `json:"shell"`
		}](raw)
		if err != nil {
			return false, err
		}
		rec.Event.Kind = kind
		rec.Event.Priv = &event.Priv{
			FromUID: p.FromUID,
			ToUID:   p.ToUID,
			ToUser:  p.ToUser,
			Command: cmp.Or(p.Command, p.Shell),
			Granted: p.Success,
		}
		return true, nil
	}
}

// decodeSetuid records a change from the process's effective UID to the one it set. eslogger
// reports only setuid calls that succeeded.
func decodeSetuid(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		UID *int `json:"uid"`
	}](raw)
	if err != nil {
		return false, err
	}
	if p.UID == nil {
		return false, errMissing("uid")
	}
	from := rec.Event.Proc.UID
	rec.Event.Kind = event.KindPrivSetuid
	rec.Event.Priv = &event.Priv{FromUID: &from, ToUID: p.UID, Granted: true}
	return true, nil
}

// requester names the process that asked for a change a daemon reports, such as authd for
// authorization_judgement or tccd for tcc_modify. eslogger prints null when it is unknown.
type requester struct {
	Petitioner *process `json:"petitioner"`
	Instigator *process `json:"instigator"`
}

// setActor makes the requesting process the event's Proc, so the agent filter sees the
// process that asked, not the daemon. The reporting process stays when no requester is named.
func (r *requester) setActor(rec *collect.Record) {
	for _, p := range []*process{r.Petitioner, r.Instigator} {
		if p != nil && p.AuditToken.PID != 0 {
			setProc(rec, p)
			return
		}
	}
}

// requestedBy decodes the events stored with their kind and the process that requested them.
func requestedBy(kind event.Kind) decodeFunc {
	return func(raw json.RawMessage, rec *collect.Record) (bool, error) {
		p, err := payload[requester](raw)
		if err != nil {
			return false, err
		}
		rec.Event.Kind = kind
		p.setActor(rec)
		return true, nil
	}
}
