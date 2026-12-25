package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
	"github.com/baditaflorin/go-camera-mesh/internal/yproto"
)

const (
	frameLimit   = 256 << 10
	helloWait    = 5 * time.Second
	pingEvery    = 20 * time.Second
	pingTimeout  = 10 * time.Second
	stateRate    = 5.0 // state frames per second a phone may send
	stateBurst   = 20.0
	eventRate    = 10.0 // events per second one phone may cause
	eventBurst   = 50.0
	maxPendingIP = 4  // sockets from one address that have not said hello yet
	maxPending   = 64 // sockets that have not said hello yet
	closeBadAuth = websocket.StatusCode(4401)
	closeReplace = websocket.StatusCode(4409)
)

// devConn is one connected phone.
type devConn struct {
	id       string
	name     atomic.Value // string: a rename changes it while the phone stays connected
	clientID uint32
	c        *websocket.Conn
	cancel   context.CancelFunc
}

func (d *devConn) send(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return d.c.Write(wctx, websocket.MessageText, b)
}

// wsDevice is the phone's socket: hello, then states in, assignments out.
func (s *Server) wsDevice(w http.ResponseWriter, r *http.Request) {
	ip := s.ip(r)
	if !s.requests.allow("ws:" + ip) {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "slow down")
		return
	}
	// every attempt is counted up front; a phone that proves its key gets the charge back
	if _, ok := s.devFail.take("ip:" + ip); !ok {
		writeErr(w, http.StatusTooManyRequests, "too many tries")
		return
	}
	if !s.addPending(ip) {
		s.devFail.refund("ip:" + ip)
		writeErr(w, http.StatusServiceUnavailable, "busy")
		return
	}
	pending := true
	defer func() {
		if pending {
			s.donePending(ip)
		}
	}()
	opts := &websocket.AcceptOptions{} // by default the Origin of a browser must be this host
	c, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	c.SetReadLimit(frameLimit)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. hello, within a few seconds
	hctx, hcancel := context.WithTimeout(ctx, helloWait)
	_, data, err := c.Read(hctx)
	hcancel()
	if err != nil {
		_ = c.Close(websocket.StatusPolicyViolation, "hello expected")
		return
	}
	var hello struct {
		T      string `json:"t"`
		V      int    `json:"v"`
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	if json.Unmarshal(data, &hello) != nil || hello.T != "hello" || hello.V != 1 {
		_ = c.Close(websocket.StatusPolicyViolation, "hello expected")
		return
	}
	dev, ok := s.Store.AuthDevice(hello.ID, hello.Secret)
	if !ok {
		s.audit.Log("phone", ip, "device_auth_failed", truncate(hello.ID, 24))
		_ = c.Close(closeBadAuth, "unauthorized")
		return
	}
	pending = false
	s.donePending(ip)
	s.devFail.refund("ip:" + ip)

	conn := &devConn{id: dev.ID, clientID: s.nextCli.Add(1), c: c, cancel: cancel}
	conn.name.Store(dev.Name)
	s.attach(conn)
	defer s.detach(conn)
	// removed between the key check and now (a removal looks for the connection, which was not registered yet)
	if _, still := s.Store.Device(dev.ID); !still {
		_ = c.Close(closeBadAuth, "revoked")
		return
	}
	if n := s.recompose(dev.ID, false); n != nil {
		dev = n
	}
	if err := conn.send(ctx, assignment("ok", dev)); err != nil {
		return
	}

	// 2. keep the line alive; a silent phone is closed
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, pc := context.WithTimeout(ctx, pingTimeout)
				err := c.Ping(pctx)
				pc()
				if err != nil {
					cancel()
					_ = c.CloseNow()
					return
				}
			}
		}
	}()
	go func() { // when the server cancels (revoked, replaced, shutdown) the reader below must stop
		<-ctx.Done()
		_ = c.CloseNow()
	}()

	// 3. states in
	var bk, evk, ak bucket // frames per second, events per second, and drawn areas this phone may send
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var f struct {
			T      string           `json:"t"`
			Cam    json.RawMessage  `json:"cam"`
			Checks []protocol.Check `json:"checks"` // areas
			ID     string           `json:"id"`     // photo
			JPEG   string           `json:"jpeg"`
		}
		if json.Unmarshal(data, &f) != nil {
			_ = c.Close(websocket.StatusUnsupportedData, "bad frame")
			return
		}
		switch f.T {
		case "areas": // zones and lines drawn on the phone: kept, so that rules and reconnects know them
			if !ak.allow(s.now(), 1, 8) {
				continue
			}
			if d, err := s.Store.SetAreas(conn.id, f.Checks); err != nil {
				s.log.Warn("a phone sent areas that cannot be kept", "camera", conn.name.Load(), "err", err)
			} else {
				s.audit.Log("phone:"+d.Name, ip, "device_areas", d.Name)
				s.recompose(conn.id, false)
			}
			continue
		case "photo": // only one that was just asked of this phone is accepted
			if err := s.photos.save(conn.id, f.ID, f.JPEG, s.now()); err != nil {
				s.log.Warn("a photo was not kept", "camera", conn.name.Load(), "err", err)
			}
			continue
		case "state":
		default:
			continue
		}
		if !bk.allow(s.now(), stateRate, stateBurst) {
			continue // too many: the next one carries the same news
		}
		st, ok := forceIdentity(f.Cam, conn.name.Load().(string))
		if !ok {
			continue
		}
		for _, e := range s.Hub.Handle(yproto.Change{ClientID: conn.clientID, State: st}) {
			if e.Type == hub.TypeEvent && !evk.allow(s.now(), eventRate, eventBurst) {
				continue // a phone cannot flood the history, the live feed and the webhooks
			}
			s.Bus.Publish(e)
		}
	}
}

func checksOrEmpty(c []protocol.Check) []protocol.Check {
	if c == nil {
		return []protocol.Check{}
	}
	return c
}

// forceIdentity makes the state say what the server knows: a camera, version 1, with the registered name.
// A phone cannot present itself as another device.
func forceIdentity(cam json.RawMessage, name string) (json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(cam, &m) != nil || m == nil {
		return nil, false
	}
	nb, _ := json.Marshal(name)
	m["role"], m["v"], m["name"] = json.RawMessage(`"camera"`), json.RawMessage(`1`), nb
	b, err := json.Marshal(map[string]any{"cam": m})
	if err != nil {
		return nil, false
	}
	return b, true
}

// attach registers a connection; a second connection of the same phone replaces the first.
func (s *Server) attach(c *devConn) {
	s.devMu.Lock()
	old := s.devs[c.id]
	s.devs[c.id] = c
	s.devMu.Unlock()
	if old != nil {
		go func() {
			_ = old.c.Close(closeReplace, "replaced by a newer connection")
			old.cancel()
		}()
	}
}

// detach removes a connection and tells the hub the phone went away at once.
func (s *Server) detach(c *devConn) {
	s.devMu.Lock()
	cur := s.devs[c.id] == c
	if cur {
		delete(s.devs, c.id)
	}
	s.devMu.Unlock()
	if !cur { // replaced by a newer connection of the same phone: it is still online, say nothing
		s.Hub.Forget(c.clientID)
		return
	}
	for _, e := range s.Hub.Handle(yproto.Change{ClientID: c.clientID, Removed: true}) {
		s.Bus.Publish(e)
	}
}

func (s *Server) addPending(ip string) bool {
	if s.pending.Add(1) > maxPending {
		s.pending.Add(-1)
		return false
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pendingBy[ip] >= maxPendingIP {
		s.pending.Add(-1)
		return false
	}
	s.pendingBy[ip]++
	return true
}

func (s *Server) donePending(ip string) {
	s.pending.Add(-1)
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pendingBy[ip]--; s.pendingBy[ip] <= 0 {
		delete(s.pendingBy, ip)
	}
}

func (s *Server) conn(id string) *devConn {
	s.devMu.Lock()
	defer s.devMu.Unlock()
	return s.devs[id]
}

// kickDevice tells a revoked phone and closes its socket.
func (s *Server) kickDevice(id string) {
	if c := s.conn(id); c != nil {
		go func() {
			_ = c.send(context.Background(), map[string]string{"t": "revoked"})
			_ = c.c.Close(closeBadAuth, "revoked")
			c.cancel()
		}()
	}
}

// renameConnected gives a connected phone its new name without dropping the line, so the camera
// does not look offline for a moment.
func (s *Server) renameConnected(d *store.Device) {
	c := s.conn(d.ID)
	if c == nil {
		return // it is told in the answer to its next hello
	}
	c.name.Store(d.Name)
	s.Hub.Rename(c.clientID, d.Name)
	msg := assignment("assign", d)
	go func() { _ = c.send(context.Background(), msg) }()
}

// closeDevices closes every phone socket (shutdown).
func (s *Server) closeDevices() {
	s.devMu.Lock()
	all := make([]*devConn, 0, len(s.devs))
	for _, c := range s.devs {
		all = append(all, c)
	}
	s.devMu.Unlock()
	for _, c := range all {
		_ = c.c.Close(websocket.StatusGoingAway, "server stopping")
		c.cancel()
	}
}
