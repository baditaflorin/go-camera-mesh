package server

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // rules are written in the owner's own time zone, wherever the server is

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// The engine follows what cameras report, counts it for the daily summary, and carries out the rules.

const (
	photoWait  = 6 * time.Second // how long an alert waits for its picture
	countAgain = time.Minute     // someone moving in and out of view within this is one visit
)

type engine struct {
	mu     sync.Mutex
	fired  map[string]time.Time // rule id + camera id → when it last fired
	counts map[string]int       // camera id → people last reported by a count check
	slots  chan struct{}        // alerts being carried out at once
}

func newEngine() *engine {
	return &engine{fired: map[string]time.Time{}, counts: map[string]int{}, slots: make(chan struct{}, 16)}
}

// noticed says what an event is news of: a person who appeared, a car that arrived, an area entered.
func (g *engine) noticed(cameraID string, e hub.Envelope) string {
	ev := e.Event
	switch ev.Type {
	case protocol.TypePersonCount:
		if ev.Count == nil {
			return ""
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		was := g.counts[cameraID]
		g.counts[cameraID] = *ev.Count
		if was == 0 && *ev.Count > 0 {
			return "person"
		}
		return ""
	case protocol.TypeLineCrossing:
		if ev.State == "in" || ev.State == "out" {
			return "line:" + e.Label
		}
		return ""
	}
	if ev.State != "present" {
		return ""
	}
	switch ev.Type {
	case protocol.TypePersonPresence:
		return "person"
	case protocol.TypeMotion:
		return "motion"
	case protocol.TypeObject:
		return e.Label
	case protocol.TypeZone:
		return "area:" + e.Label
	}
	return ""
}

// within reports whether t falls in the rule's hours, which may run over midnight.
func within(r store.Rule, t time.Time) bool {
	if r.From == "" {
		return true
	}
	loc, err := time.LoadLocation(r.TZ)
	if err != nil {
		loc = time.UTC
	}
	now := t.In(loc).Format("15:04")
	if r.From < r.To {
		return now >= r.From && now < r.To
	}
	return now >= r.From || now < r.To
}

func (s *Server) cameraByName(name string) (store.Device, bool) {
	for _, d := range s.Store.Devices() {
		if strings.EqualFold(d.Name, name) {
			return d, true
		}
	}
	return store.Device{}, false
}

// follow runs for the life of the server.
func (s *Server) follow(events <-chan hub.Envelope) {
	for e := range events {
		if e.Type != hub.TypeEvent || e.Event == nil {
			continue
		}
		d, ok := s.cameraByName(e.Device)
		if !ok {
			continue
		}
		thing := s.engine.noticed(d.ID, e)
		if thing == "" {
			continue
		}
		now := s.now()
		s.stats.add(d.ID, thing, now)
		s.apply(d, thing, now)
	}
}

// apply carries out every rule that is about this.
func (s *Server) apply(d store.Device, thing string, now time.Time) {
	if d.MutedUntil > now.UnixMilli() {
		return // the owner paused this camera's alerts
	}
	home := s.Store.Settings().Home
	for _, r := range s.Store.Rules() {
		if r.Off || r.Thing != thing || (r.CameraID != "" && r.CameraID != d.ID) || (r.OnlyAway && home) || !within(r, now) {
			continue
		}
		key := r.ID + " " + d.ID
		s.engine.mu.Lock()
		last, seen := s.engine.fired[key]
		due := !seen || now.Sub(last) >= time.Duration(r.EveryMin)*time.Minute
		if due {
			s.engine.fired[key] = now
		}
		s.engine.mu.Unlock()
		if !due {
			continue
		}
		select {
		case s.engine.slots <- struct{}{}:
			go func() {
				defer func() { <-s.engine.slots }()
				s.carryOut(r, d, thing, now)
			}()
		default:
			s.log.Warn("too many alerts at once: one was dropped", "camera", d.Name)
		}
	}
}

// labelOf says what an area or line watches for ("car"); "" means people, or not an area.
func labelOf(d store.Device, thing string) string {
	for _, c := range d.Sent {
		if thingOf(c) != thing || (c.Type != protocol.TypeZone && c.Type != protocol.TypeLineCrossing) {
			continue
		}
		if l, _ := c.Params["label"].(string); l != "person" {
			return l
		}
	}
	return ""
}

// phrase is the thing in words: "Someone", "A car", "Someone in driveway", "A car in driveway".
func phrase(thing, label string) string {
	if kind, name, ok := strings.Cut(thing, ":"); ok {
		who := "Someone"
		if label != "" {
			who = "A " + label
		}
		if kind == "line" {
			return who + " crossed " + name
		}
		return who + " in " + name
	}
	switch thing {
	case "person":
		return "Someone"
	case "motion":
		return "Movement"
	}
	return "A " + thing
}

func (s *Server) carryOut(r store.Rule, d store.Device, thing string, now time.Time) {
	phone := s.conn(d.ID)
	act := map[string]any{"t": "act"}
	if r.Beep {
		act["beep"] = true
	}
	if r.Say != "" {
		act["say"] = r.Say
	}
	photo, arrived := "", (<-chan struct{})(nil)
	if r.Photo && phone != nil {
		photo, arrived = s.photos.expect(d.ID, now)
		act["photo"] = photo
	}
	if phone != nil && len(act) > 1 {
		if err := phone.send(context.Background(), act); err != nil {
			photo, arrived = "", nil
		}
	}
	if photo != "" {
		select {
		case <-arrived:
		case <-time.After(photoWait):
			photo = "" // no picture came: the alert still goes out
		}
	}
	s.log.Info("alert", "camera", d.Name, "thing", thing)
	label := labelOf(d, thing)
	s.Bus.Publish(hub.Envelope{Type: hub.TypeAlert, T: now.UnixMilli(), Device: d.Name, Detail: thing, Label: label, Photo: photo, Notify: r.Notify})
	if r.ActionID == "" {
		return
	}
	a, ok := s.Store.Action(r.ActionID)
	if !ok {
		return
	}
	body := map[string]any{"type": "alert", "camera": d.Name, "thing": thing, "text": phrase(thing, label) + " at " + d.Name, "time": now.UTC().Format(time.RFC3339)}
	if err := s.callAction(context.Background(), a, body); err != nil {
		s.log.Warn("an action did not work", "action", a.Name, "err", err)
		s.Bus.Publish(hub.Envelope{Type: hub.TypeActionFailed, T: s.now().UnixMilli(), Device: d.Name, Detail: a.Name})
	}
}

// ---- daily summary ----

// summaryText says what was seen in one line.
func summaryText(totals map[string]int) string {
	order := []struct{ thing, one, many string }{
		{"person", "visit by a person", "visits by people"},
		{"car", "car", "cars"}, {"dog", "dog", "dogs"}, {"cat", "cat", "cats"},
		{"bicycle", "bicycle", "bicycles"}, {"bird", "bird", "birds"},
	}
	var bits []string
	for _, o := range order {
		if n := totals[o.thing]; n > 0 {
			word := o.many
			if n == 1 {
				word = o.one
			}
			bits = append(bits, strconv.Itoa(n)+" "+word)
		}
	}
	if len(bits) == 0 {
		if n := totals["motion"]; n > 0 {
			return "Only movement: " + strconv.Itoa(n) + " times."
		}
		return "Nothing was seen today."
	}
	return "Today: " + strings.Join(bits, ", ") + "."
}

// sendSummary sends the day's one notification when its time has come.
func (s *Server) sendSummary(now time.Time) {
	set := s.Store.Settings()
	if set.SummaryAt == "" {
		return
	}
	loc, err := time.LoadLocation(set.SummaryTZ)
	if err != nil {
		loc = time.UTC
	}
	local := now.In(loc)
	day := local.Format("2006-01-02")
	if set.SummarySent == day || local.Format("15:04") < set.SummaryAt {
		return
	}
	if err := s.Store.SummarySent(day); err != nil {
		s.log.Warn("could not save that the summary went out", "err", err)
		return
	}
	_, totals := s.stats.day(local)
	s.notifyAll(notification{Title: "What the cameras saw", Body: summaryText(totals), Tag: "summary", URL: "/events"})
}
