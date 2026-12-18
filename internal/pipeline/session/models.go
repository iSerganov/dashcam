package session

import (
	"slices"

	"github.com/iSerganov/dashcam/internal/event"
)

// maxModels caps a session's list of models; past it, a new model is not listed.
const maxModels = 32

// sourceRank orders the sources a session's current model can come from. A model from a higher
// source replaces the current one; one from a lower source does not. A session file says which
// model answered, a flag only which was asked for, and an API host only the provider.
var sourceRank = map[string]int{
	event.SourceAPIHost:     1,
	event.SourceCLIFlag:     2,
	event.SourceSessionFile: 3,
}

// SetModel records that the open session id used m. A model from a subagent's file is only
// listed: the events do not say which subagent caused them, so it never becomes the model stamped
// on them. A provider-only model is dropped from the list once a named model of its provider is
// listed. A session that is not open ignores it.
func (t *Tracker) SetModel(id string, m event.Model, subagent bool) {
	st := t.sessions[id]
	if st == nil || !st.ended.IsZero() || m.Provider == "" && m.Name == "" {
		return
	}
	if st.list(m) {
		st.changed = true
	}
	if !subagent && st.replaces(m) {
		st.model = &m
	}
}

// Model returns the model to stamp on the open session id's events, or nil before one is known.
// The model it points to never changes.
func (t *Tracker) Model(id string) *event.Model {
	if st := t.sessions[id]; st != nil {
		return st.model
	}
	return nil
}

// replaces reports whether m is to become the session's current model: it differs from the
// current one, and comes from a source no lower.
func (st *state) replaces(m event.Model) bool {
	return st.model == nil || *st.model != m && sourceRank[m.Source] >= sourceRank[st.model.Source]
}

// list adds m to the session's models, unless it is already listed or is a provider-only model
// whose provider a named model already gives. It reports whether the list changed.
func (st *state) list(m event.Model) bool {
	for _, have := range st.models {
		if have.Provider == m.Provider && (have.Name == m.Name || m.Name == "") {
			return false
		}
	}
	before := len(st.models)
	if m.Name != "" {
		st.models = slices.DeleteFunc(st.models, func(have event.Model) bool {
			return have.Name == "" && have.Provider == m.Provider
		})
	}
	if len(st.models) < maxModels {
		st.models = append(st.models, m)
		return true
	}
	return len(st.models) != before
}
