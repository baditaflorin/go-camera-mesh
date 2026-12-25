package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/baditaflorin/go-common/qrterm"

	"github.com/baditaflorin/go-camera-mesh/internal/api"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

func (s *Server) routes(mux *http.ServeMux) {
	mux.Handle("GET /api/hello", s.open(s.hello))
	mux.Handle("POST /api/setup", s.open(s.join(store.KindSetup)))
	mux.Handle("POST /api/join", s.open(s.join(store.KindUser)))
	mux.Handle("POST /api/login", s.open(s.apiLogin))
	mux.Handle("POST /api/enroll", s.open(s.enroll))
	mux.Handle("POST /api/logout", s.guard("login", s.logout))
	mux.Handle("GET /api/me", s.guard("login", s.me))

	mux.Handle("GET /api/push", s.guard("login", s.pushInfo))
	mux.Handle("POST /api/push/subscribe", s.guard("login", s.pushSubscribe))
	mux.Handle("POST /api/push/unsubscribe", s.guard("login", s.pushUnsubscribe))
	mux.Handle("POST /api/push/test", s.guard("login", s.pushTest))

	mux.Handle("GET /api/devices", s.guard("read", s.devices))
	mux.Handle("GET /api/events", s.guard("read", s.events))
	mux.Handle("GET /api/stream", s.guard("read", s.stream))

	mux.Handle("POST /api/device-invites", s.guard("owner", s.deviceInvite))
	mux.Handle("PUT /api/devices/{id}/checks", s.guard("owner", s.setChecks))
	mux.Handle("PATCH /api/devices/{id}", s.guard("owner", s.patchDevice))
	mux.Handle("POST /api/devices/{id}/link", s.guard("owner", s.relinkDevice))
	mux.Handle("DELETE /api/devices/{id}", s.guard("owner", s.revokeDevice))

	mux.Handle("GET /api/users", s.guard("owner", s.users))
	mux.Handle("POST /api/user-invites", s.guard("owner", s.userInvite))
	mux.Handle("PATCH /api/users/{id}", s.guard("owner", s.patchUser))
	mux.Handle("DELETE /api/users/{id}", s.guard("owner", s.deleteUser))

	mux.Handle("GET /api/tokens", s.guard("owner", s.tokens))
	mux.Handle("POST /api/tokens", s.guard("owner", s.newToken))
	mux.Handle("DELETE /api/tokens/{id}", s.guard("owner", s.deleteToken))

	s.alertRoutes(mux)
	mux.Handle("GET /api/audit", s.guard("owner", s.auditLog))
	mux.Handle("POST /api/qr", s.guard("owner", s.qr))
	mux.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeErr(w, http.StatusNotFound, "not found") }))
}

func (s *Server) hello(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"camhub": true, "version": s.cfg.Version, "setup": !s.Store.HasUsers()})
}

type userView struct {
	ID       string     `json:"id,omitempty"`
	Name     string     `json:"name"`
	Role     store.Role `json:"role"`
	Created  *time.Time `json:"created,omitempty"`
	Disabled bool       `json:"disabled,omitempty"`
}

func (s *Server) me(w http.ResponseWriter, _ *http.Request, c who) {
	writeJSON(w, http.StatusOK, userView{ID: c.user.ID, Name: c.user.Name, Role: c.user.Role})
}

// startSession logs a person in: a new cookie.
func (s *Server) startSession(w http.ResponseWriter, u *store.User) bool {
	secret, err := s.Store.NewSession(u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return false
	}
	s.setSession(w, secret)
	return true
}

func throttled(w http.ResponseWriter, wait time.Duration) {
	secs := int(wait.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("too many tries, wait %d seconds", secs))
}

func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Password string }
	if !readJSON(w, r, &in) {
		return
	}
	ip := s.ip(r)
	// Every attempt is counted before the slow password check, so a burst of parallel guesses cannot
	// slip through. A good login gives the charge back. The per-account key exists only for names that
	// can be accounts (ASCII), so look-alike spellings cannot get a throttle key of their own.
	if wait, ok := s.login.take("ip:" + ip); !ok {
		throttled(w, wait)
		return
	}
	nameKey := ""
	if store.ValidUserName(in.Name) {
		nameKey = "name:" + strings.ToLower(in.Name)
		if wait, ok := s.nameFail.take(nameKey); !ok {
			s.login.refund("ip:" + ip)
			throttled(w, wait)
			return
		}
	}
	u, err := s.Store.Authenticate(in.Name, in.Password)
	if err != nil {
		s.audit.Log(truncate(in.Name, 64), ip, "login_failed", "")
		writeErr(w, http.StatusUnauthorized, "wrong name or password")
		return
	}
	s.login.refund("ip:" + ip)
	s.nameFail.ok(nameKey)
	if !s.startSession(w, u) {
		return
	}
	s.audit.Log(u.Name, ip, "login", "")
	writeJSON(w, http.StatusOK, userView{ID: u.ID, Name: u.Name, Role: u.Role})
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, c who) {
	if ck, err := r.Cookie(s.cookieName()); err == nil {
		s.Store.EndSession(ck.Value)
	}
	s.clearSession(w)
	s.audit.Log(c.user.Name, s.ip(r), "logout", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// join turns a setup or user invite into an account and logs it in.
func (s *Server) join(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Token, Name, Password string }
		if !readJSON(w, r, &in) {
			return
		}
		ip := s.ip(r)
		if wait, ok := s.login.take("ip:" + ip); !ok {
			throttled(w, wait)
			return
		}
		u, err := s.Store.Join(in.Token, kind, in.Name, in.Password)
		if err == nil || err != store.ErrNotFound {
			s.login.refund("ip:" + ip) // a real token: only wrong tokens count against the address
		}
		if err != nil {
			if err == store.ErrNotFound {
				s.audit.Log("-", ip, kind+"_token_refused", "")
				writeErr(w, http.StatusForbidden, "this link is not valid any more")
				return
			}
			storeErr(w, err)
			return
		}
		if !s.startSession(w, u) {
			return
		}
		s.audit.Log(u.Name, ip, "account_created", string(u.Role))
		writeJSON(w, http.StatusOK, userView{ID: u.ID, Name: u.Name, Role: u.Role})
	}
}

// enroll swaps a phone invite for the phone's own key.
func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token string }
	if !readJSON(w, r, &in) {
		return
	}
	ip := s.ip(r)
	if wait, ok := s.devFail.take("ip:" + ip); !ok {
		throttled(w, wait)
		return
	}
	d, secret, err := s.Store.Enroll(in.Token)
	if err == nil || err != store.ErrNotFound {
		s.devFail.refund("ip:" + ip)
	}
	if err != nil {
		if err == store.ErrNotFound {
			s.audit.Log("-", ip, "enroll_refused", "")
			writeErr(w, http.StatusForbidden, "this link is not valid any more")
			return
		}
		storeErr(w, err)
		return
	}
	s.kickDevice(d.ID) // a new link for this camera: the phone that had it before stops
	s.recompose(d.ID, false)
	s.audit.Log("phone:"+d.Name, ip, "device_enrolled", d.Name)
	writeJSON(w, http.StatusOK, map[string]string{"id": d.ID, "secret": secret, "name": d.Name})
}

// ---- reading ----

type deviceView struct {
	ID       string                     `json:"id"`
	Name     string                     `json:"name"`
	Rev      int                        `json:"rev"`
	Created  time.Time                  `json:"created"`
	Checks   []protocol.Check           `json:"checks"`
	Online   bool                       `json:"online"`
	Status   string                     `json:"status,omitempty"`
	LastSeen int64                      `json:"last_seen,omitempty"`
	Caps     []string                   `json:"caps,omitempty"`
	State    map[string]json.RawMessage `json:"state,omitempty"`
	// Watching: the camera is running and answering. When not, Reason says why and BlindSince since when.
	Watching   bool   `json:"watching"`
	Watched    bool   `json:"watched"` // it has watched before
	Reason     string `json:"reason,omitempty"`
	BlindSince int64  `json:"blind_since,omitempty"`
	Battery    *int   `json:"battery,omitempty"`
	Charging   *bool  `json:"charging,omitempty"`
	// PausedUntil: the owner asked for no alerts about this camera before then (ms).
	PausedUntil int64 `json:"paused_until,omitempty"`
	// Chosen is what the owner picked; Areas what was drawn on the phone; Strict how often "that was wrong".
	Chosen []protocol.Check `json:"chosen"`
	Areas  []protocol.Check `json:"areas"`
	Strict map[string]int   `json:"strict,omitempty"`
	Photos bool             `json:"photos,omitempty"`
}

func (s *Server) deviceViews() []deviceView {
	live := s.liveByName()
	now := s.now()
	out := []deviceView{}
	for _, d := range s.Store.Devices() {
		v := deviceView{ID: d.ID, Name: d.Name, Rev: d.Rev, Created: d.Created, Checks: d.Sent, Watched: d.Watched, Chosen: d.Checks, Areas: d.Areas, Strict: d.Strict, Photos: d.Photos}
		if v.Chosen == nil {
			v.Chosen = []protocol.Check{}
		}
		if v.Areas == nil {
			v.Areas = []protocol.Check{}
		}
		if d.MutedUntil > now.UnixMilli() {
			v.PausedUntil = d.MutedUntil
		}
		if v.Checks == nil {
			v.Checks = []protocol.Check{}
		}
		in := live[strings.ToLower(d.Name)]
		if in != nil {
			v.Online, v.Status, v.LastSeen, v.Caps, v.State = true, in.Status, in.LastSeen, in.Caps, in.State
			if len(in.Checks) > 0 { // what the phone runs now, including zones and lines drawn on it
				v.Checks = in.Checks
			}
			if in.Health != nil {
				v.Battery, v.Charging = in.Health.Battery, in.Health.Charging
			}
		}
		if v.Reason = blindReason(in, now); v.Reason == "" {
			v.Watching = true
		} else {
			v.BlindSince = s.blindSince(d.ID)
		}
		out = append(out, v)
	}
	return out
}

// devices also says whether anyone is home and whether there is an alert that Home/Away would matter to,
// so the cameras screen asks once.
func (s *Server) devices(w http.ResponseWriter, _ *http.Request, _ who) {
	alerts := slices.ContainsFunc(s.Store.Rules(), func(r store.Rule) bool { return !r.Off })
	writeJSON(w, http.StatusOK, map[string]any{"devices": s.deviceViews(), "home": s.Store.Settings().Home, "alerts": alerts})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, _ who) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": s.history.Recent(limit)})
}

// stream is the live feed (Server-Sent Events). ?device= and ?type= filter it, as with `camhub up`.
// It stops when the login or token behind it stops working, and a reader that stops reading is dropped.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, c who) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	who := "token:" + store.Hash(r.Header.Get("Authorization"))[:16]
	if c.user != nil {
		who = "user:" + c.user.ID
	}
	if !s.openStream(who) {
		writeErr(w, http.StatusServiceUnavailable, "too many open streams")
		return
	}
	defer s.closeStream(who)
	device, typ := r.URL.Query().Get("device"), r.URL.Query().Get("type")
	ch, cancel := s.Bus.Subscribe()
	defer cancel()
	rc := http.NewResponseController(w)
	write := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	if !write(": camhub\n\n") {
		return
	}
	keep := time.NewTicker(s.streamCheck)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keep.C:
			if _, ok := s.identify(r, true); !ok { // logged out, disabled, deleted or token removed
				return
			}
			if !write(": keepalive\n\n") {
				return
			}
		case e, ok := <-ch:
			if !ok {
				return
			}
			if !api.Match(e, device, typ) {
				continue
			}
			b, _ := json.Marshal(e)
			if !write("event: %s\ndata: %s\n\n", e.Type, b) {
				return
			}
		}
	}
}

const maxStreamsPer = 5 // open streams per login or token

func (s *Server) openStream(who string) bool {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.streamN >= maxStreams || s.streamBy[who] >= maxStreamsPer {
		return false
	}
	s.streamN++
	s.streamBy[who]++
	return true
}

func (s *Server) closeStream(who string) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	s.streamN--
	if s.streamBy[who]--; s.streamBy[who] <= 0 {
		delete(s.streamBy, who)
	}
}

// ---- phones ----

func (s *Server) deviceInvite(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Name   string           `json:"name"`
		Checks []protocol.Check `json:"checks"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Checks) == 0 {
		in.Checks = []protocol.Check{{ID: "presence", Type: protocol.TypePersonPresence}}
	}
	tok, exp, err := s.Store.NewInvite(store.KindDevice, in.Name, "", in.Checks, c.user.Name)
	if err != nil {
		storeErr(w, err)
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "device_invite", in.Name)
	writeJSON(w, http.StatusOK, map[string]any{"link": s.baseURL(r) + PagePath + "#enroll=" + tok, "expires": exp})
}

func (s *Server) setChecks(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Checks []protocol.Check `json:"checks"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	d, err := s.Store.SetChecks(r.PathValue("id"), in.Checks)
	if err != nil {
		storeErr(w, err)
		return
	}
	if n := s.recompose(d.ID, true); n != nil {
		d = n
	}
	s.audit.Log(c.user.Name, s.ip(r), "device_checks", d.Name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": d.Rev})
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request, c who) {
	id := r.PathValue("id")
	d, ok := s.Store.Device(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.Store.RevokeDevice(id); err != nil {
		storeErr(w, err)
		return
	}
	s.kickDevice(id)
	s.audit.Log(c.user.Name, s.ip(r), "device_revoked", d.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

const maxPauseMinutes = 24 * 60

// patchDevice renames a camera or pauses its alerts.
func (s *Server) patchDevice(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Name         *string `json:"name"`
		PauseMinutes *int    `json:"pause_minutes"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if (in.Name == nil) == (in.PauseMinutes == nil) {
		writeErr(w, http.StatusBadRequest, "give name or pause_minutes")
		return
	}
	id := r.PathValue("id")
	if in.PauseMinutes != nil {
		m := *in.PauseMinutes
		if m < 0 || m > maxPauseMinutes {
			writeErr(w, http.StatusBadRequest, "pause_minutes is 0 to 1440")
			return
		}
		var until int64
		if m > 0 {
			until = s.now().Add(time.Duration(m) * time.Minute).UnixMilli()
		}
		d, err := s.Store.MuteDevice(id, until)
		if err != nil {
			storeErr(w, err)
			return
		}
		action := "alerts_paused"
		if m == 0 {
			action = "alerts_resumed"
		}
		s.audit.Log(c.user.Name, s.ip(r), action, d.Name)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	old, ok := s.Store.Device(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	d, err := s.Store.RenameDevice(id, strings.TrimSpace(*in.Name))
	if err != nil {
		storeErr(w, err)
		return
	}
	s.renameConnected(d)
	s.audit.Log(c.user.Name, s.ip(r), "device_renamed", old.Name+" to "+d.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// relinkDevice makes a new one-time link for a camera: for a replacement phone, or one that forgot.
func (s *Server) relinkDevice(w http.ResponseWriter, r *http.Request, c who) {
	tok, exp, name, err := s.Store.NewRelink(r.PathValue("id"), c.user.Name)
	if err != nil {
		storeErr(w, err)
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "device_invite", name)
	writeJSON(w, http.StatusOK, map[string]any{"link": s.baseURL(r) + PagePath + "#enroll=" + tok, "expires": exp})
}

// ---- people ----

func (s *Server) users(w http.ResponseWriter, _ *http.Request, _ who) {
	out := []userView{}
	for _, u := range s.Store.Users() {
		u := u
		out = append(out, userView{ID: u.ID, Name: u.Name, Role: u.Role, Created: &u.Created, Disabled: u.Disabled})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) userInvite(w http.ResponseWriter, r *http.Request, c who) {
	var in struct{ Role store.Role }
	if !readJSON(w, r, &in) {
		return
	}
	tok, exp, err := s.Store.NewInvite(store.KindUser, "", in.Role, nil, c.user.Name)
	if err != nil {
		storeErr(w, err)
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "user_invite", string(in.Role))
	writeJSON(w, http.StatusOK, map[string]any{"link": s.baseURL(r) + "/join#" + tok, "expires": exp})
}

func (s *Server) patchUser(w http.ResponseWriter, r *http.Request, c who) {
	var in struct{ Disabled *bool }
	if !readJSON(w, r, &in) {
		return
	}
	if in.Disabled == nil {
		writeErr(w, http.StatusBadRequest, "nothing to change")
		return
	}
	id := r.PathValue("id")
	if err := s.Store.SetDisabled(id, *in.Disabled); err != nil {
		storeErr(w, err)
		return
	}
	action := "user_enabled"
	if *in.Disabled {
		action = "user_disabled"
	}
	s.audit.Log(c.user.Name, s.ip(r), action, s.userName(id))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) userName(id string) string {
	for _, u := range s.Store.Users() {
		if u.ID == id {
			return u.Name
		}
	}
	return id
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request, c who) {
	id := r.PathValue("id")
	name := s.userName(id)
	if err := s.Store.DeleteUser(id); err != nil {
		storeErr(w, err)
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "user_deleted", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- API tokens ----

func (s *Server) tokens(w http.ResponseWriter, _ *http.Request, _ who) {
	list := s.Store.Tokens()
	if list == nil {
		list = []store.Token{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list})
}

func (s *Server) newToken(w http.ResponseWriter, r *http.Request, c who) {
	var in struct{ Name string }
	if !readJSON(w, r, &in) {
		return
	}
	t, secret, err := s.Store.NewToken(in.Name)
	if err != nil {
		storeErr(w, err)
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "token_created", t.Name)
	writeJSON(w, http.StatusOK, map[string]any{"id": t.ID, "name": t.Name, "token": secret})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request, c who) {
	if err := s.Store.DeleteToken(r.PathValue("id")); err != nil {
		storeErr(w, err)
		return
	}
	s.audit.Log(c.user.Name, s.ip(r), "token_deleted", r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- audit, qr ----

func (s *Server) auditLog(w http.ResponseWriter, r *http.Request, _ who) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rec := s.audit.Recent(limit)
	if rec == nil {
		rec = []AuditRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": rec})
}

// qr draws a QR code for a link of this site (the link goes in the body, never in a URL).
func (s *Server) qr(w http.ResponseWriter, r *http.Request, _ who) {
	var in struct{ Text string }
	if !readJSON(w, r, &in) {
		return
	}
	if !strings.HasPrefix(in.Text, s.baseURL(r)+"/") || len(in.Text) > 512 {
		writeErr(w, http.StatusBadRequest, "only links of this site")
		return
	}
	png, err := qrterm.PNG(in.Text)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}
