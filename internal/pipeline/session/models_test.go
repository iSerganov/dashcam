package session

import (
	"strconv"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	anthropic = "anthropic"
	openai    = "openai"
	opus      = "claude-opus-5-5"
	sonnet    = "claude-sonnet-5-5"
	haiku     = "claude-haiku-5-5"
)

func fromFile(name string) event.Model {
	return event.Model{Provider: anthropic, Name: name, Source: event.SourceSessionFile}
}

func fromFlag(provider, name string) event.Model {
	return event.Model{Provider: provider, Name: name, Source: event.SourceCLIFlag}
}

func fromHost(provider string) event.Model {
	return event.Model{Provider: provider, Source: event.SourceAPIHost}
}

// step is one SetModel call.
type step struct {
	model    event.Model
	subagent bool
}

func (s *SessionSuite) TestSetModelKeepsTheBestCurrentModelAndListsEveryModelUsed() {
	unknown := event.Model{Name: "mystery-2", Source: event.SourceSessionFile}
	cases := []struct {
		name        string
		steps       []step
		wantCurrent *event.Model
		wantList    []event.Model
	}{
		{"no model leaves both empty", nil, nil, nil},
		{"an api host gives the provider only", []step{{model: fromHost(anthropic)}},
			new(fromHost(anthropic)), []event.Model{fromHost(anthropic)}},
		{"a session file replaces the provider in both", []step{{model: fromHost(anthropic)}, {model: fromFile(opus)}},
			new(fromFile(opus)), []event.Model{fromFile(opus)}},
		{"a provider seen after its named model is not listed", []step{{model: fromFile(opus)}, {model: fromHost(anthropic)}},
			new(fromFile(opus)), []event.Model{fromFile(opus)}},
		{"another provider's host is listed but does not replace a named model",
			[]step{{model: fromFile(opus)}, {model: fromHost(openai)}},
			new(fromFile(opus)), []event.Model{fromFile(opus), fromHost(openai)}},
		{"a switch in the session file moves the current model", []step{{model: fromFile(opus)}, {model: fromFile(sonnet)}},
			new(fromFile(sonnet)), []event.Model{fromFile(opus), fromFile(sonnet)}},
		{"switching back lists each model once", []step{{model: fromFile(opus)}, {model: fromFile(sonnet)}, {model: fromFile(opus)}},
			new(fromFile(opus)), []event.Model{fromFile(opus), fromFile(sonnet)}},
		{"a flag replaces an api host", []step{{model: fromHost(openai)}, {model: fromFlag(openai, "gpt-5.2")}},
			new(fromFlag(openai, "gpt-5.2")), []event.Model{fromFlag(openai, "gpt-5.2")}},
		{"a session file replaces a flag in both", []step{{model: fromFlag(anthropic, "opus")}, {model: fromFile(opus)}},
			new(fromFile(opus)), []event.Model{fromFile(opus)}},
		{"a session file naming the flag's model lists it once, from the file",
			[]step{{model: fromFlag(anthropic, opus)}, {model: fromFile(opus)}},
			new(fromFile(opus)), []event.Model{fromFile(opus)}},
		{"a flag seen after a session file is neither current nor listed",
			[]step{{model: fromFile(opus)}, {model: fromFlag(anthropic, "opus")}},
			new(fromFile(opus)), []event.Model{fromFile(opus)}},
		{"another provider's flag is listed beside a session file",
			[]step{{model: fromFile(opus)}, {model: fromFlag(openai, "gpt-5.2")}},
			new(fromFile(opus)), []event.Model{fromFile(opus), fromFlag(openai, "gpt-5.2")}},
		{"a subagent's model is listed but never current", []step{{model: fromFile(opus)}, {model: fromFile(haiku), subagent: true}},
			new(fromFile(opus)), []event.Model{fromFile(opus), fromFile(haiku)}},
		{"a subagent's model alone leaves no current model", []step{{model: fromFile(haiku), subagent: true}},
			nil, []event.Model{fromFile(haiku)}},
		{"a model of an unknown provider is kept by name", []step{{model: fromFlag("", "mystery-1")}},
			new(fromFlag("", "mystery-1")), []event.Model{fromFlag("", "mystery-1")}},
		{"models of unknown providers are not taken for one another",
			[]step{{model: fromFlag("", "mystery-1")}, {model: unknown}},
			new(unknown), []event.Model{fromFlag("", "mystery-1"), unknown}},
		{"an empty model is ignored", []step{{model: event.Model{Source: event.SourceAPIHost}}}, nil, nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tr := New(10)
			tr.Apply(opened(sid, t0), t0)
			for _, st := range c.steps {
				tr.SetModel(sid, st.model, st.subagent)
			}

			s.Equal(c.wantCurrent, tr.Model(sid))
			s.Equal(c.wantList, tr.Due(at(1))[0].Models)
		})
	}
}

func (s *SessionSuite) TestAStampedModelNeverChangesAfterASwitch() {
	tr := New(10)
	tr.Apply(opened(sid, t0), t0)
	tr.SetModel(sid, fromFile(opus), false)
	stamped := tr.Model(sid)

	tr.SetModel(sid, fromFile(sonnet), false)

	s.Equal(opus, stamped.Name)
	s.Equal(sonnet, tr.Model(sid).Name)
}

func (s *SessionSuite) TestAHandedOutRecordKeepsItsModelsWhenTheListChanges() {
	tr := New(10)
	tr.Apply(opened(sid, t0), t0)
	tr.SetModel(sid, fromHost(anthropic), false)
	tr.SetModel(sid, fromHost(openai), false)
	first := tr.Due(at(1))[0]

	tr.SetModel(sid, fromFile(opus), false)

	s.Equal([]event.Model{fromHost(anthropic), fromHost(openai)}, first.Models)
}

func (s *SessionSuite) TestANewModelMakesTheSessionDueAndARepeatDoesNot() {
	tr := New(10)
	tr.Apply(opened(sid, t0), t0)
	tr.SetModel(sid, fromFile(opus), false)
	tr.Due(at(1))

	tr.SetModel(sid, fromFile(opus), false)
	s.Empty(tr.Due(at(120)))

	tr.SetModel(sid, fromFile(sonnet), false)
	s.Len(tr.Due(at(240)), 1)
}

func (s *SessionSuite) TestTheListStopsAtItsCap() {
	tr := New(10)
	tr.Apply(opened(sid, t0), t0)
	for i := range maxModels + 1 {
		tr.SetModel(sid, fromFile("m-"+strconv.Itoa(i)), false)
	}

	models := tr.Due(at(1))[0].Models
	s.Len(models, maxModels)
	s.Equal("m-0", models[0].Name)
	s.Equal("m-"+strconv.Itoa(maxModels), tr.Model(sid).Name)
}

func (s *SessionSuite) TestSetModelIgnoresASessionThatIsNotOpen() {
	tr := New(10)
	tr.SetModel("unknown", fromFile(opus), false)
	tr.Apply(opened(sid, t0), t0)
	tr.Apply(closedChange(sid), at(5))
	tr.SetModel(sid, fromFile(opus), false)

	s.Nil(tr.Model("unknown"))
	s.Nil(tr.Model(sid))
	s.Empty(tr.Due(at(6))[0].Models)
}
