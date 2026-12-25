package store

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

// Alert rules, the things they can switch on elsewhere, and the two settings that go with them.

const (
	MaxRules       = 50
	MaxActions     = 20
	MaxStrictness  = 5  // how many times "that was wrong" can tighten one thing
	MaxSay         = 80 // characters a camera phone is asked to speak
	DefaultEveryMn = 5  // a rule fires at most this often per camera, in minutes
)

// Things is what a camera can be asked to notice, by the word a rule uses. Areas and lines drawn on a
// phone are "area:NAME" and "line:NAME".
var Things = []string{"person", "car", "dog", "cat", "bicycle", "bird", "motion"}

var (
	clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	spotRe  = regexp.MustCompile(`^(area|line):[A-Za-z0-9 _-]{1,32}$`)
)

// ValidThing reports whether a rule may be about t.
func ValidThing(t string) bool {
	for _, k := range Things {
		if t == k {
			return true
		}
	}
	return spotRe.MatchString(t)
}

// Rule says: when this camera (any, when CameraID is empty) notices Thing, within these hours, do this.
type Rule struct {
	ID       string    `json:"id"`
	CameraID string    `json:"camera_id,omitempty"`
	Thing    string    `json:"thing"`
	From     string    `json:"from,omitempty"` // "22:00"; with To, only between them (over midnight is fine)
	To       string    `json:"to,omitempty"`
	TZ       string    `json:"tz,omitempty"` // the time zone From and To are in
	OnlyAway bool      `json:"only_away"`
	Notify   bool      `json:"notify"`
	Photo    bool      `json:"photo"`
	Beep     bool      `json:"beep"`
	Say      string    `json:"say,omitempty"`
	ActionID string    `json:"action_id,omitempty"`
	EveryMin int       `json:"every_min"`
	Off      bool      `json:"off"`
	Created  time.Time `json:"created"`
}

// Action is an address camhub calls when a rule fires: a Home Assistant webhook, or anything that takes a POST.
type Action struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	URL     string    `json:"url"` // may carry a secret: shown only as its host, never logged
	Created time.Time `json:"created"`
}

// Settings are the few things that hold for the whole service.
type Settings struct {
	// Home: somebody is in, so rules marked "only when away" stay quiet.
	Home bool `json:"home,omitempty"`
	// SummaryAt ("21:00", in SummaryTZ) sends one notification a day saying what was seen; "" is off.
	SummaryAt   string `json:"summary_at,omitempty"`
	SummaryTZ   string `json:"summary_tz,omitempty"`
	SummarySent string `json:"summary_sent,omitempty"` // the day it last went out
}

// ValidTZ accepts an IANA time zone name ("" means UTC).
func ValidTZ(tz string) bool {
	if len(tz) > 64 {
		return false
	}
	if tz == "" {
		return true
	}
	_, err := time.LoadLocation(tz)
	return err == nil && tz != "Local"
}

func invalid(msg string) error { return fmt.Errorf("%w: %s", ErrInvalid, msg) }

// checkRule validates and tidies a rule. The caller holds s.mu.
func (s *Store) checkRule(r *Rule) error {
	r.Say = strings.TrimSpace(r.Say)
	switch {
	case !ValidThing(r.Thing):
		return invalid("choose what the camera should notice")
	case (r.From == "") != (r.To == ""):
		return invalid("give both a start and an end time, or neither")
	case r.From != "" && (!clockRe.MatchString(r.From) || !clockRe.MatchString(r.To) || r.From == r.To):
		return invalid("times are like 22:00, and the two must differ")
	case !ValidTZ(r.TZ):
		return invalid("unknown time zone")
	case r.EveryMin < 1 || r.EveryMin > 24*60:
		return invalid("how often is 1 minute to a day")
	case len([]rune(r.Say)) > MaxSay || strings.ContainsFunc(r.Say, func(c rune) bool { return c < ' ' || c == 0x7f }):
		return invalid("the sentence to say is at most 80 characters, on one line")
	case !r.Notify && !r.Photo && !r.Beep && r.Say == "" && r.ActionID == "":
		return invalid("choose at least one thing to do")
	}
	if r.CameraID != "" {
		if _, ok := s.d.Devices[r.CameraID]; !ok {
			return invalid("that camera is not here")
		}
	}
	if r.ActionID != "" {
		if _, ok := s.d.Actions[r.ActionID]; !ok {
			return invalid("that action is not here")
		}
	}
	return nil
}

// Rules lists the rules, oldest first.
func (s *Store) Rules() []Rule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Rule, 0, len(s.d.Rules))
	for _, r := range s.d.Rules {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.Before(out[j].Created)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// PutRule adds a rule (empty ID) or replaces one.
func (s *Store) PutRule(r Rule) (Rule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkRule(&r); err != nil {
		return Rule{}, err
	}
	if r.ID == "" {
		if len(s.d.Rules) >= MaxRules {
			return Rule{}, ErrLimit
		}
		r.ID, r.Created = newID(), s.now().UTC()
	} else {
		old, ok := s.d.Rules[r.ID]
		if !ok {
			return Rule{}, ErrNotFound
		}
		r.Created = old.Created
	}
	c := r
	s.d.Rules[r.ID] = &c
	return r, s.saveLocked()
}

// DeleteRule forgets a rule.
func (s *Store) DeleteRule(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Rules[id]; !ok {
		return ErrNotFound
	}
	delete(s.d.Rules, id)
	return s.saveLocked()
}

// Actions lists the actions, oldest first.
func (s *Store) Actions() []Action {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Action, 0, len(s.d.Actions))
	for _, a := range s.d.Actions {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// Action returns one action.
func (s *Store) Action(id string) (Action, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.d.Actions[id]
	if !ok {
		return Action{}, false
	}
	return *a, true
}

// AddAction remembers an address to call. The caller has checked that it may be called.
func (s *Store) AddAction(name, address string) (Action, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 40 || strings.ContainsAny(name, "\x00\r\n") {
		return Action{}, invalid("give it a name of 1 to 40 characters")
	}
	if u, err := url.Parse(address); err != nil || u.Host == "" || len(address) > 1024 {
		return Action{}, invalid("that is not a web address")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.d.Actions) >= MaxActions {
		return Action{}, ErrLimit
	}
	for _, a := range s.d.Actions {
		if strings.EqualFold(a.Name, name) {
			return Action{}, ErrExists
		}
	}
	a := &Action{ID: newID(), Name: name, URL: address, Created: s.now().UTC()}
	s.d.Actions[a.ID] = a
	return *a, s.saveLocked()
}

// DeleteAction forgets an action. Rules that used it keep their other things to do; one that did
// nothing else is switched off.
func (s *Store) DeleteAction(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Actions[id]; !ok {
		return ErrNotFound
	}
	delete(s.d.Actions, id)
	for _, r := range s.d.Rules {
		if r.ActionID != id {
			continue
		}
		r.ActionID = ""
		if !r.Notify && !r.Photo && !r.Beep && r.Say == "" {
			r.Off = true
		}
	}
	return s.saveLocked()
}

// Settings returns the service-wide settings.
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.Settings
}

// SetHome switches between "somebody is in" and "away".
func (s *Store) SetHome(home bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Settings.Home = home
	return s.saveLocked()
}

// SetSummary turns the daily summary on (at "21:00" in tz) or off (at "").
func (s *Store) SetSummary(at, tz string) error {
	if at != "" && !clockRe.MatchString(at) {
		return invalid("the time is like 21:00")
	}
	if !ValidTZ(tz) {
		return invalid("unknown time zone")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Settings.SummaryAt, s.d.Settings.SummaryTZ, s.d.Settings.SummarySent = at, tz, ""
	return s.saveLocked()
}

// SummarySent remembers that the summary for day went out.
func (s *Store) SummarySent(day string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Settings.SummarySent = day
	return s.saveLocked()
}

// SetAreas replaces the areas, lines and lights checks a camera's phone has drawn.
func (s *Store) SetAreas(id string, areas []protocol.Check) (*Device, error) {
	for _, c := range areas {
		if c.Type != protocol.TypeZone && c.Type != protocol.TypeLineCrossing && c.Type != protocol.TypeLights {
			return nil, invalid("only areas, lines and lights are drawn on a phone")
		}
	}
	if len(areas) > 8 {
		return nil, invalid("at most 8 areas and lines per camera")
	}
	if err := protocol.ValidateChecks(areas); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	// a phone sends back what it runs, which may already be tightened: that is added again by the server
	clean := make([]protocol.Check, len(areas))
	for i, c := range areas {
		p := map[string]any{}
		for k, v := range c.Params {
			if k != "minConfidence" {
				p[k] = v
			}
		}
		c.Params = p
		clean[i] = c
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, ErrNotFound
	}
	d.Areas = clean
	return cloneDevice(d), s.saveLocked()
}

// Tighten moves how sure a camera must be about thing by delta steps (0 puts it back to normal).
func (s *Store) Tighten(id, thing string, delta int) (*Device, int, error) {
	if !ValidThing(thing) {
		return nil, 0, invalid("unknown thing")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, 0, ErrNotFound
	}
	strict := make(map[string]int, len(d.Strict)+1) // a new map: clones share the old one
	for k, v := range d.Strict {
		strict[k] = v
	}
	n := min(max(strict[thing]+delta, 0), MaxStrictness)
	if delta == 0 {
		n = 0
	}
	if n == 0 {
		delete(strict, thing)
	} else {
		strict[thing] = n
	}
	d.Strict = strict
	return cloneDevice(d), n, s.saveLocked()
}

// SetSent remembers the checks a camera's phone was last told, and bumps the revision when they change.
func (s *Store) SetSent(id string, checks []protocol.Check, photos bool) (*Device, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, false, ErrNotFound
	}
	same := d.Photos == photos && sameChecks(d.Sent, checks)
	if same {
		return cloneDevice(d), false, nil
	}
	if d.Sent != nil { // the first time there is nothing to replace: a phone already running keeps its own
		d.Rev++
	}
	d.Sent, d.Photos = checks, photos
	return cloneDevice(d), true, s.saveLocked()
}
