package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// signalingClient is the y-webrtc signaling protocol: JSON text frames,
// subscribe/unsubscribe/publish/ping, one topic per room.
type signalingClient struct {
	url string

	mu   sync.Mutex // serialises writes and guards ws
	ws   *websocket.Conn
	ctx  context.Context // context of the current connection
	live bool
}

type sigIn struct {
	Type  string          `json:"type"`
	Topic string          `json:"topic"`
	Data  json.RawMessage `json:"data"`
}

func newSignaling(url string) *signalingClient { return &signalingClient{url: url} }

// publish sends data to every subscriber of topic. It fails when not connected.
func (s *signalingClient) publish(topic string, data any) error {
	return s.write(map[string]any{"type": "publish", "topic": topic, "data": data})
}

func (s *signalingClient) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live {
		return errors.New("signaling not connected")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	return s.ws.Write(ctx, websocket.MessageText, b)
}

// run connects, calls onConnect after each (re)connect, passes every frame to onMessage,
// and reconnects with backoff until ctx ends.
func (s *signalingClient) run(ctx context.Context, onConnect func(), onMessage func(sigIn), logf func(string, ...any)) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.session(ctx, onConnect, onMessage)
		if ctx.Err() != nil {
			return
		}
		logf("signaling disconnected: %v (retrying in %s)", err, backoff)
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (s *signalingClient) session(parent context.Context, onConnect func(), onMessage func(sigIn)) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	ws, _, err := websocket.Dial(dctx, s.url, nil)
	dcancel()
	if err != nil {
		return err
	}
	ws.SetReadLimit(1 << 20)
	s.mu.Lock()
	s.ws, s.ctx, s.live = ws, ctx, true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.live = false
		s.mu.Unlock()
		_ = ws.CloseNow()
	}()

	go func() { // keep-alive: y-webrtc servers answer {"type":"ping"} with pong
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := s.write(map[string]string{"type": "ping"}); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	onConnect()
	for {
		// A silent socket for 90 s (servers ping every 30 s) is treated as dead.
		rctx, rcancel := context.WithTimeout(ctx, 90*time.Second)
		typ, data, err := ws.Read(rctx)
		rcancel()
		if err != nil {
			return err
		}
		if typ != websocket.MessageText {
			continue
		}
		var m sigIn
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		onMessage(m)
	}
}
