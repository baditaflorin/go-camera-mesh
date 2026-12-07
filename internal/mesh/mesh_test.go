package mesh

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/baditaflorin/go-camera-mesh/internal/yproto"
)

// broker is a minimal y-webrtc signaling server: subscribe, unsubscribe, publish, ping.
type broker struct {
	mu     sync.Mutex
	topics map[string]map[*websocket.Conn]bool
}

func newBroker(t *testing.T) *httptest.Server {
	b := &broker{topics: map[string]map[*websocket.Conn]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				b.mu.Lock()
				for _, subs := range b.topics {
					delete(subs, c)
				}
				b.mu.Unlock()
				return
			}
			var m struct {
				Type   string          `json:"type"`
				Topics []string        `json:"topics"`
				Topic  string          `json:"topic"`
				Data   json.RawMessage `json:"data"`
			}
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case "subscribe":
				b.mu.Lock()
				for _, tp := range m.Topics {
					if b.topics[tp] == nil {
						b.topics[tp] = map[*websocket.Conn]bool{}
					}
					b.topics[tp][c] = true
				}
				b.mu.Unlock()
			case "publish":
				b.mu.Lock()
				var rcv []*websocket.Conn
				for s := range b.topics[m.Topic] {
					rcv = append(rcv, s)
				}
				b.mu.Unlock()
				for _, s := range rcv { // y-webrtc's server also echoes to the sender
					_ = s.Write(r.Context(), websocket.MessageText, data)
				}
			case "ping":
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"pong"}`))
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wsURL(s *httptest.Server) string { return "ws" + strings.TrimPrefix(s.URL, "http") }

func startPeer(t *testing.T, url, room string) (*Peer, context.CancelFunc) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p, err := New(Config{SignalingURL: url, Room: room, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go p.Run(ctx)
	return p, cancel
}

func waitChange(t *testing.T, p *Peer, what string, ok func(yproto.Change) bool) yproto.Change {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case ch := <-p.Changes():
			if ok(ch) {
				return ch
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestTwoPeersExchangeAwareness(t *testing.T) {
	srv := newBroker(t)
	room := "mesh-camera-node:0123456789abcdef0123456789abcdef"

	hubP, stopHub := startPeer(t, wsURL(srv), room)
	defer stopHub()
	if err := hubP.SetLocalState(map[string]any{"cam": map[string]any{"v": 1, "role": "hub", "rev": 0}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // let the hub announce first so the camera initiates nothing

	cam, stopCam := startPeer(t, wsURL(srv), room)
	if err := cam.SetLocalState(map[string]any{"cam": map[string]any{"v": 1, "role": "camera", "name": "kitchen", "seq": 1}}); err != nil {
		t.Fatal(err)
	}

	// the hub sees the camera appear
	got := waitChange(t, hubP, "camera added", func(c yproto.Change) bool { return c.Added && c.ClientID == cam.ClientID() })
	if !strings.Contains(string(got.State), `"kitchen"`) {
		t.Fatalf("state = %s", got.State)
	}
	// and the camera sees the hub (state published before the connection existed)
	waitChange(t, cam, "hub visible", func(c yproto.Change) bool { return c.ClientID == hubP.ClientID() && c.State != nil })

	// an update flows through
	if err := cam.SetLocalState(map[string]any{"cam": map[string]any{"v": 1, "role": "camera", "name": "kitchen", "seq": 2}}); err != nil {
		t.Fatal(err)
	}
	waitChange(t, hubP, "camera update", func(c yproto.Change) bool {
		return c.ClientID == cam.ClientID() && strings.Contains(string(c.State), `"seq":2`)
	})
	if hubP.Connected() != 1 || cam.Connected() != 1 {
		t.Fatalf("connected: hub %d cam %d", hubP.Connected(), cam.Connected())
	}

	// leaving removes the state
	stopCam()
	waitChange(t, hubP, "camera removed", func(c yproto.Change) bool { return c.ClientID == cam.ClientID() && c.Removed })
	<-cam.Done()
}

func TestHubStartingLaterStillConnects(t *testing.T) {
	// The camera is already in the room; the hub joins afterwards and must become the
	// initiator when it hears the camera's announce... which was sent earlier, so the camera
	// has to be the one to open the connection when the hub announces.
	srv := newBroker(t)
	room := "mesh-camera-node:fedcba9876543210fedcba9876543210"
	cam, stopCam := startPeer(t, wsURL(srv), room)
	defer stopCam()
	_ = cam.SetLocalState(map[string]any{"cam": map[string]any{"v": 1, "role": "camera", "name": "porch"}})
	time.Sleep(300 * time.Millisecond)

	hubP, stopHub := startPeer(t, wsURL(srv), room)
	defer stopHub()
	waitChange(t, hubP, "camera added", func(c yproto.Change) bool { return c.Added && c.ClientID == cam.ClientID() })
}
