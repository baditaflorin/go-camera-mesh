package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/push"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// Notifications: a person turns them on in the dashboard, their browser gives us an address at its
// maker's push service, and camera_lost / camera_back / battery_low are sent there, encrypted for that browser only.

const pushTTL = 6 * time.Hour // a phone that was off still hears about it for this long

// pushEndpointOK: we send requests to the address a browser gave us, so it must be one of the push
// services browsers really use (or one the operator added with -push-host), never an address of choice.
func (s *Server) pushEndpointOK(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || len(endpoint) > 1024 || u.User != nil || u.Fragment != "" || u.Host == "" {
		return false
	}
	name := strings.ToLower(u.Hostname())
	if slices.ContainsFunc(s.cfg.PushHosts, func(h string) bool { return strings.EqualFold(h, u.Host) }) {
		ip := net.ParseIP(name)
		return u.Scheme == "https" || (u.Scheme == "http" && (name == "localhost" || (ip != nil && ip.IsLoopback())))
	}
	if u.Scheme != "https" || u.Port() != "" {
		return false
	}
	return name == "fcm.googleapis.com" || name == "updates.push.services.mozilla.com" ||
		strings.HasSuffix(name, ".push.apple.com") || strings.HasSuffix(name, ".notify.windows.com")
}

// pushSubject tells a push service who is sending.
func (s *Server) pushSubject() string {
	switch {
	case s.cfg.Email != "":
		return "mailto:" + s.cfg.Email
	case s.cfg.Domain != "":
		return "https://" + s.cfg.Domain
	}
	return "mailto:camhub@example.org"
}

type notification struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Tag   string `json:"tag"` // one per camera: "watching again" replaces "not watching"
	Alert bool   `json:"alert,omitempty"`
	URL   string `json:"url"`
	Image string `json:"image,omitempty"`
}

func notificationFor(e hub.Envelope) (notification, bool) {
	n := notification{Tag: "camera:" + e.Device, URL: "/cameras"}
	switch e.Type {
	case hub.TypeCameraLost:
		n.Title, n.Body, n.Alert = e.Device+" is not watching", e.Detail, true
		if len(n.Body) > 0 {
			n.Body = strings.ToUpper(n.Body[:1]) + n.Body[1:] + "."
		}
	case hub.TypeCameraBack:
		n.Title = e.Device + " is watching again"
	case hub.TypeBatteryLow:
		n.Tag, n.Alert = "battery:"+e.Device, true
		n.Title, n.Body = e.Device+" is running out of battery", e.Detail+" left and not charging. Plug the phone in."
	case hub.TypeAlert:
		if !e.Notify {
			return n, false
		}
		n.Tag, n.Alert, n.URL = "alert:"+e.Device+":"+e.Detail, true, "/events"
		n.Title = phrase(e.Detail, e.Label) + " at " + e.Device
		if e.Photo != "" {
			n.Image = "/api/photos/" + e.Photo
		}
	default:
		return n, false
	}
	return n, true
}

func (s *Server) sendPush(ctx context.Context, p store.Push, n notification) error {
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err = push.Send(ctx, s.pushClient, s.pushKey, push.Subscription{Endpoint: p.Endpoint, P256dh: p.P256dh, Auth: p.Auth},
		push.Message{Payload: payload, TTL: pushTTL, Topic: store.Hash(n.Tag)[:32], Subject: s.pushSubject()})
	if errors.Is(err, push.ErrGone) {
		_ = s.Store.RemovePush("", p.Endpoint)
	}
	return err
}

// deliverPushes follows the bus for the life of the server. Each send runs on its own, a few at a time,
// so a slow push service does not hold back the others.
func (s *Server) deliverPushes(events <-chan hub.Envelope) {
	for e := range events {
		if n, ok := notificationFor(e); ok {
			s.notifyAll(n)
		}
	}
}

// notifyAll sends one notification to every browser that asked.
func (s *Server) notifyAll(n notification) {
	for _, p := range s.Store.Pushes() {
		s.pushSlots <- struct{}{}
		go func() {
			defer func() { <-s.pushSlots }()
			if err := s.sendPush(context.Background(), p, n); err != nil {
				s.log.Warn("notification not delivered", "about", n.Tag, "err", err)
			}
		}()
	}
}

// ---- API ----

func (s *Server) pushInfo(w http.ResponseWriter, _ *http.Request, _ who) {
	writeJSON(w, http.StatusOK, map[string]string{"key": s.pushKey.Public()})
}

func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request, c who) {
	var in struct {
		Endpoint       string  `json:"endpoint"`
		ExpirationTime *int64  `json:"expirationTime"` // browsers send it; unused
		Keys           pushKey `json:"keys"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	sub := push.Subscription{Endpoint: in.Endpoint, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth}
	if !s.pushEndpointOK(sub.Endpoint) {
		writeErr(w, http.StatusBadRequest, "this browser's push service is not one camhub knows")
		return
	}
	if err := sub.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, had := s.Store.UserPush(c.user.ID, sub.Endpoint)
	if err := s.Store.AddPush(store.Push{UserID: c.user.ID, Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth}); err != nil {
		storeErr(w, err)
		return
	}
	if !had {
		s.audit.Log(c.user.Name, s.ip(r), "notifications_on", "")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type pushKey struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

func (s *Server) pushUnsubscribe(w http.ResponseWriter, r *http.Request, c who) {
	var in struct{ Endpoint string }
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.Store.RemovePush(c.user.ID, in.Endpoint); err == nil {
		s.audit.Log(c.user.Name, s.ip(r), "notifications_off", "")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) pushTest(w http.ResponseWriter, r *http.Request, c who) {
	var in struct{ Endpoint string }
	if !readJSON(w, r, &in) {
		return
	}
	p, ok := s.Store.UserPush(c.user.ID, in.Endpoint)
	if !ok {
		writeErr(w, http.StatusNotFound, "notifications are not on for this device")
		return
	}
	n := notification{Title: "Notifications work", Body: "camhub will tell you here when an alert fires or a camera stops watching.", Tag: "test", Alert: true, URL: "/cameras"}
	if err := s.sendPush(r.Context(), p, n); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
