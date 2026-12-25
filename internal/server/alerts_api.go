package server

import (
	"net/http"
	"net/url"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

func (s *Server) alertRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/settings", s.guard("login", s.getSettings))
	mux.Handle("PUT /api/mode", s.guard("owner", s.setMode))
	mux.Handle("PUT /api/summary-settings", s.guard("owner", s.setSummary))
	mux.Handle("GET /api/summary", s.guard("read", s.summary))

	mux.Handle("GET /api/rules", s.guard("login", s.listRules))
	mux.Handle("POST /api/rules", s.guard("owner", s.saveRule))
	mux.Handle("PUT /api/rules/{id}", s.guard("owner", s.saveRule))
	mux.Handle("DELETE /api/rules/{id}", s.guard("owner", s.deleteRule))

	mux.Handle("GET /api/actions", s.guard("owner", s.listActions))
	mux.Handle("POST /api/actions", s.guard("owner", s.addAction))
	mux.Handle("POST /api/actions/{id}/test", s.guard("owner", s.testAction))
	mux.Handle("DELETE /api/actions/{id}", s.guard("owner", s.deleteAction))

	mux.Handle("PUT /api/devices/{id}/areas", s.guard("owner", s.setAreas))
	mux.Handle("POST /api/devices/{id}/feedback", s.guard("owner", s.feedback))

	mux.Handle("GET /api/photos/{id}", s.guard("login", s.photo))
	mux.Handle("DELETE /api/photos", s.guard("owner", s.deletePhotos))
}

type settingsView struct {
	Home      bool   `json:"home"`
	SummaryAt string `json:"summary_at"`
	Photos    int    `json:"photos"`
}

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request, _ who) {
	set := s.Store.Settings()
	writeJSON(w, http.StatusOK, settingsView{Home: set.Home, SummaryAt: set.SummaryAt, Photos: s.photos.count()})
}

func (s *Server) setMode(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Home *bool `json:"home"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Home == nil {
		writeErr(w, http.StatusBadRequest, "say whether somebody is home")
		return
	}
	if err := s.Store.SetHome(*in.Home); err != nil {
		storeErr(w, err)
		return
	}
	action := "mode_away"
	if *in.Home {
		action = "mode_home"
	}
	s.audit.Log(c.user.Name, s.ip(r), action, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) setSummary(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		At string `json:"at"`
		TZ string `json:"tz"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Store.SetSummary(in.At, in.TZ); err != nil {
		storeErr(w, err)
		return
	}
	// chosen after today's time has passed: the first one comes tomorrow
	if loc, err := time.LoadLocation(in.TZ); err == nil && in.At != "" {
		if now := s.now().In(loc); now.Format("15:04") >= in.At {
			_ = s.Store.SummarySent(now.Format("2006-01-02"))
		}
	}
	s.audit.Log(c.user.Name, s.ip(r), "daily_summary", in.At)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// summary is what was seen today, in the asker's time zone (?tz=Europe/Bucharest).
func (s *Server) summary(w http.ResponseWriter, r *http.Request, _ who) {
	tz := r.URL.Query().Get("tz")
	if !store.ValidTZ(tz) {
		writeErr(w, http.StatusBadRequest, "unknown time zone")
		return
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	byID, totals := s.stats.day(s.now().In(loc))
	type camera struct {
		Name string         `json:"name"`
		Seen map[string]int `json:"seen"`
	}
	cameras := []camera{}
	for _, d := range s.Store.Devices() {
		if seen, ok := byID[d.ID]; ok {
			cameras = append(cameras, camera{d.Name, seen})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": summaryText(totals), "totals": totals, "cameras": cameras})
}

// ---- rules ----

func (s *Server) listRules(w http.ResponseWriter, _ *http.Request, c who) {
	writeJSON(w, http.StatusOK, map[string]any{"rules": s.Store.Rules(), "things": store.Things})
}

func (s *Server) saveRule(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		CameraID string `json:"camera_id"`
		Thing    string `json:"thing"`
		From     string `json:"from"`
		To       string `json:"to"`
		TZ       string `json:"tz"`
		OnlyAway bool   `json:"only_away"`
		Notify   bool   `json:"notify"`
		Photo    bool   `json:"photo"`
		Beep     bool   `json:"beep"`
		Say      string `json:"say"`
		ActionID string `json:"action_id"`
		EveryMin int    `json:"every_min"`
		Off      bool   `json:"off"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.EveryMin == 0 {
		in.EveryMin = store.DefaultEveryMn
	}
	id := r.PathValue("id")
	rule, err := s.Store.PutRule(store.Rule{ID: id, CameraID: in.CameraID, Thing: in.Thing, From: in.From, To: in.To, TZ: in.TZ,
		OnlyAway: in.OnlyAway, Notify: in.Notify, Photo: in.Photo, Beep: in.Beep, Say: in.Say, ActionID: in.ActionID, EveryMin: in.EveryMin, Off: in.Off})
	if err != nil {
		storeErr(w, err)
		return
	}
	s.recomposeAll() // the cameras learn what the rule needs
	action := "rule_added"
	if id != "" {
		action = "rule_changed"
	}
	what := rule.Thing
	if rule.Photo {
		what += ", with photo"
	}
	s.audit.Log(c.user.Name, s.ip(r), action, what)
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request, c who) {
	if err := s.Store.DeleteRule(r.PathValue("id")); err != nil {
		storeErr(w, err)
		return
	}
	s.recomposeAll()
	s.audit.Log(c.user.Name, s.ip(r), "rule_removed", r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- actions ----

type actionView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Host string `json:"host"` // the rest of the address may be a secret
}

func viewAction(a store.Action) actionView {
	v := actionView{ID: a.ID, Name: a.Name}
	if u, err := url.Parse(a.URL); err == nil {
		v.Host = u.Host
	}
	return v
}

func (s *Server) listActions(w http.ResponseWriter, _ *http.Request, _ who) {
	out := []actionView{}
	for _, a := range s.Store.Actions() {
		out = append(out, viewAction(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": out})
}

func (s *Server) addAction(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.actionURLOK(in.URL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	a, err := s.Store.AddAction(in.Name, in.URL)
	if err != nil {
		storeErr(w, err)
		return
	}
	v := viewAction(a)
	s.audit.Log(c.user.Name, s.ip(r), "action_added", a.Name+" at "+v.Host)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) testAction(w http.ResponseWriter, r *http.Request, c who) {
	a, ok := s.Store.Action(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	body := map[string]any{"type": "test", "camera": "test", "thing": "person", "text": "A test from camhub", "time": s.now().UTC().Format(time.RFC3339)}
	if err := s.callAction(r.Context(), a, body); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) deleteAction(w http.ResponseWriter, r *http.Request, c who) {
	a, ok := s.Store.Action(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.Store.DeleteAction(a.ID); err != nil {
		storeErr(w, err)
		return
	}
	s.recomposeAll()
	s.audit.Log(c.user.Name, s.ip(r), "action_removed", a.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- areas and false alarms ----

func (s *Server) setAreas(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Areas []protocol.Check `json:"areas"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	d, err := s.Store.SetAreas(r.PathValue("id"), in.Areas)
	if err != nil {
		storeErr(w, err)
		return
	}
	s.recompose(d.ID, true)
	s.audit.Log(c.user.Name, s.ip(r), "device_areas", d.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// feedback is "that was wrong" (delta 1), its undo (-1), and "back to normal" (0).
func (s *Server) feedback(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Thing string `json:"thing"`
		Delta int    `json:"delta"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Delta < -1 || in.Delta > 1 {
		writeErr(w, http.StatusBadRequest, "delta is -1, 0 or 1")
		return
	}
	d, level, err := s.Store.Tighten(r.PathValue("id"), in.Thing, in.Delta)
	if err != nil {
		storeErr(w, err)
		return
	}
	s.recompose(d.ID, false)
	s.audit.Log(c.user.Name, s.ip(r), "camera_strictness", d.Name+": "+in.Thing)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "level": level, "max": store.MaxStrictness})
}

// ---- photos ----

func (s *Server) photo(w http.ResponseWriter, r *http.Request, _ who) {
	b, ok := s.photos.read(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(b)
}

func (s *Server) deletePhotos(w http.ResponseWriter, r *http.Request, c who) {
	if err := s.photos.removeAll(); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "photos_deleted", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
