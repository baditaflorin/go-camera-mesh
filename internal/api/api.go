// Package api is the hub's local HTTP surface: an event stream, the device list,
// check assignment, and join-link creation.
package api

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/baditaflorin/go-common/qrterm"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

// Hooks are what the API needs from the running hub.
type Hooks struct {
	Hub  *hub.Hub
	Bus  *hub.Bus
	Room string // room id (the capability)
	// PageURL is the camera node page a join link opens, without fragment.
	PageURL string
	// Assign publishes new checks for devices by name (hub awareness, rev+1).
	Assign func(map[string][]protocol.Check) error
	Token  string // bearer token; empty only when listening on loopback
	// Password is the room password (empty: none); it goes into the links /invite makes.
	Password string
}

// Handler returns the HTTP handler.
func Handler(k Hooks) http.Handler {
	s := &server{Hooks: k}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.Handle("GET /devices", s.auth(http.HandlerFunc(s.devices)))
	mux.Handle("GET /events", s.auth(http.HandlerFunc(s.events)))
	mux.Handle("POST /assign", s.auth(http.HandlerFunc(s.assign)))
	mux.Handle("GET /invite", s.auth(http.HandlerFunc(s.invite)))
	return mux
}

type server struct {
	Hooks
	assignMu sync.Mutex
}

func (s *server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="camhub"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) devices(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"devices": s.Hub.Devices()})
}

// events is a Server-Sent Events stream. ?device=name and ?type=person_presence filter it.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	device, typ := r.URL.Query().Get("device"), r.URL.Query().Get("type")
	ch, cancel := s.Bus.Subscribe()
	defer cancel()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, ": camhub\n\n")
	fl.Flush()
	keep := time.NewTicker(25 * time.Second)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keep.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		case e, ok := <-ch:
			if !ok {
				return
			}
			if !Match(e, device, typ) {
				continue
			}
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, b)
			fl.Flush()
		}
	}
}

// Match reports whether e passes a device-name and event-type filter ("" matches all).
func Match(e hub.Envelope, device, typ string) bool {
	if device != "" && e.Device != device {
		return false
	}
	if typ != "" {
		if e.Event == nil || e.Event.Type != typ {
			return false
		}
	}
	return true
}

// assign replaces the checks of named devices: {"kitchen":[{"id":"c1","type":"person_presence"}]}.
func (s *server) assign(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var in map[string][]protocol.Check
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || len(in) == 0 || len(in) > 64 {
		http.Error(w, "body must be {\"<device>\": [<check>...]}", http.StatusBadRequest)
		return
	}
	for name, cs := range in {
		if !protocol.ValidName(name) {
			http.Error(w, fmt.Sprintf("bad device name %q", name), http.StatusBadRequest)
			return
		}
		if err := protocol.ValidateChecks(cs); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	s.assignMu.Lock()
	err := s.Assign(in)
	s.assignMu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "assigned": len(in)})
}

// invite makes a join link: /invite?name=kitchen&check=person_presence&check=motion
// (a check is "type" or "type:key=value,key=value"; zone:name=door,x=0.6,y=0.2,w=0.3,h=0.7). Add &qr (or &qr=png) for a QR code.
func (s *server) invite(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	checks, err := ParseChecks(q["check"])
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	link, err := protocol.MakeLink(s.PageURL, s.Room, q.Get("name"), s.Password, checks)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if f := qrterm.QueryFormat(r); f != "" {
		if err := qrterm.Write(w, f, link); err != nil {
			http.Error(w, "qr encode failed", http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, map[string]any{"name": q.Get("name"), "link": link, "checks": checks})
}

// ParseChecks reads "type" or "type:key=value,key=value" specs; ids are c1, c2, ….
func ParseChecks(specs []string) ([]protocol.Check, error) {
	var out []protocol.Check
	for i, spec := range specs {
		typ, rest, _ := strings.Cut(spec, ":")
		if typ == "line" || typ == "entries" { // shorthand for line_crossing
			typ = protocol.TypeLineCrossing
		}
		c := protocol.Check{ID: fmt.Sprintf("c%d", i+1), Type: typ}
		if rest != "" {
			c.Params = map[string]any{}
			for _, kv := range strings.Split(rest, ",") {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return nil, fmt.Errorf("check %q: parameters look like key=value,key=value", spec)
				}
				c.Params[k] = parseValue(v)
			}
		}
		if err := c.Validate(); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func parseValue(v string) any {
	switch v {
	case "true":
		return true
	case "false":
		return false
	}
	var n float64
	if _, err := fmt.Sscanf(v, "%g", &n); err == nil && fmt.Sprint(n) == v {
		return n
	}
	return v
}
