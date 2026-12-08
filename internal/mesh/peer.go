// Package mesh is a headless y-webrtc peer: it joins a mesh-common room through
// the same signaling servers and WebRTC data channels as the browser apps, and
// speaks y-protocols awareness. It carries no Yjs document.
package mesh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	mrand "math/rand/v2"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"

	"github.com/baditaflorin/go-camera-mesh/internal/yproto"
)

// Config describes the room to join.
type Config struct {
	SignalingURL string // ws:// or wss:// y-webrtc signaling server
	Room         string // full y-webrtc room name, "<storagePrefix>:<roomId>"
	ICEServers   []webrtc.ICEServer
	RelayOnly    bool // use only TURN relay candidates (needs a TURN server in ICEServers); for testing the relay path
	MaxConns     int  // default 20 (y-webrtc uses 20-35)
	Log          *slog.Logger
}

// Peer is one participant in a room.
type Peer struct {
	cfg  Config
	id   string // y-webrtc peerId, only used for signaling
	log  *slog.Logger
	aw   *yproto.Awareness
	api  *webrtc.API
	sig  *signalingClient
	out  chan yproto.Change
	done chan struct{}

	mu    sync.Mutex
	conns map[string]*conn
}

// New prepares a peer. Call Run to join.
func New(cfg Config) (*Peer, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.MaxConns <= 0 {
		cfg.MaxConns = 20
	}
	var idb [16]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return nil, err
	}
	var cid [4]byte
	if _, err := rand.Read(cid[:]); err != nil {
		return nil, err
	}
	clientID := uint32(cid[0])<<24 | uint32(cid[1])<<16 | uint32(cid[2])<<8 | uint32(cid[3])
	if clientID == 0 {
		clientID = 1
	}

	se := webrtc.SettingEngine{}
	// Browsers hide their LAN address behind a random <uuid>.local name (mDNS); resolve those.
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeQueryOnly)
	return &Peer{
		cfg:   cfg,
		id:    hex.EncodeToString(idb[:]),
		log:   cfg.Log,
		aw:    yproto.NewAwareness(clientID),
		api:   webrtc.NewAPI(webrtc.WithSettingEngine(se)),
		sig:   newSignaling(cfg.SignalingURL),
		out:   make(chan yproto.Change, 1024),
		done:  make(chan struct{}),
		conns: map[string]*conn{},
	}, nil
}

// PeerID is the y-webrtc peer id (used by mesh-common as the awareness __peerId).
func (p *Peer) PeerID() string { return p.id }

// ClientID is this peer's awareness client id.
func (p *Peer) ClientID() uint32 { return p.aw.ClientID() }

// Changes delivers every awareness state that appeared, changed or went away.
func (p *Peer) Changes() <-chan yproto.Change { return p.out }

// Connected is the number of open data channels.
func (p *Peer) Connected() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.conns {
		if c.open() {
			n++
		}
	}
	return n
}

// SetLocalState publishes this peer's awareness state to every connected peer.
func (p *Peer) SetLocalState(state any) error {
	msg, err := p.aw.SetLocalState(state)
	if err != nil {
		return err
	}
	p.broadcast(msg)
	return nil
}

// Run joins the room and blocks until ctx ends, then leaves it.
func (p *Peer) Run(ctx context.Context) {
	defer close(p.done)
	go p.housekeeping(ctx)
	p.sig.run(ctx, p.announce, p.onSignaling, func(f string, a ...any) { p.log.Warn(fmt.Sprintf(f, a...)) })
	// leave politely: remove our awareness state, close connections
	if msg, err := p.aw.SetLocalState(nil); err == nil {
		p.broadcast(msg)
		time.Sleep(200 * time.Millisecond)
	}
	p.mu.Lock()
	cs := make([]*conn, 0, len(p.conns))
	for _, c := range p.conns {
		cs = append(cs, c)
	}
	p.conns = map[string]*conn{}
	p.mu.Unlock()
	for _, c := range cs {
		c.close()
	}
}

// Done is closed once Run has finished leaving the room.
func (p *Peer) Done() <-chan struct{} { return p.done }

func (p *Peer) housekeeping(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if msg := p.aw.Renew(); msg != nil {
				p.broadcast(msg)
			}
			for _, ch := range p.aw.Expire() {
				p.emit(ctx, ch)
			}
		}
	}
}

func (p *Peer) emit(ctx context.Context, ch yproto.Change) {
	select {
	case p.out <- ch:
	case <-ctx.Done():
	}
}

// announce subscribes to the room and tells everyone we are here; peers that
// hear it open a connection to us (they become the initiator).
func (p *Peer) announce() {
	if err := p.sig.write(map[string]any{"type": "subscribe", "topics": []string{p.cfg.Room}}); err != nil {
		return
	}
	_ = p.sig.publish(p.cfg.Room, map[string]any{"type": "announce", "from": p.id})
}

type sigData struct {
	Type   string          `json:"type"`
	From   string          `json:"from"`
	To     *string         `json:"to"`
	Token  float64         `json:"token"`
	Signal json.RawMessage `json:"signal"`
}

type signal struct {
	Type      string `json:"type"`
	SDP       string `json:"sdp"`
	Candidate *struct {
		Candidate     string  `json:"candidate"`
		SDPMid        *string `json:"sdpMid"`
		SDPMLineIndex *uint16 `json:"sdpMLineIndex"`
		UFrag         *string `json:"usernameFragment"`
	} `json:"candidate"`
}

func (p *Peer) onSignaling(m sigIn) {
	if m.Type != "publish" || m.Topic != p.cfg.Room || len(m.Data) == 0 {
		return
	}
	var d sigData
	if json.Unmarshal(m.Data, &d) != nil || d.From == "" || d.From == p.id || len(d.From) > 128 {
		return
	}
	if d.To != nil && *d.To != p.id {
		return
	}
	ctx := context.Background()
	switch d.Type {
	case "announce":
		p.mu.Lock()
		_, have := p.conns[d.From]
		full := len(p.conns) >= p.cfg.MaxConns
		p.mu.Unlock()
		if !have && !full {
			if _, err := p.newConn(ctx, d.From, true); err != nil {
				p.log.Warn("connect to peer failed", "peer", short(d.From), "err", err)
			}
		}
	case "signal":
		if d.To == nil {
			return
		}
		var s signal
		if json.Unmarshal(d.Signal, &s) != nil {
			return
		}
		p.onRemoteSignal(ctx, d, s)
	}
}

func (p *Peer) onRemoteSignal(ctx context.Context, d sigData, s signal) {
	p.mu.Lock()
	c := p.conns[d.From]
	p.mu.Unlock()
	switch {
	case s.Type == "offer":
		if c != nil {
			// Both sides offered at once (glare). The side with the larger token wins,
			// the same rule y-webrtc applies.
			if c.glare != 0 && c.glare > d.Token {
				return
			}
			p.dropConn(c, false)
		}
		nc, err := p.newConn(ctx, d.From, false)
		if err != nil {
			p.log.Warn("accept offer failed", "peer", short(d.From), "err", err)
			return
		}
		if err := nc.acceptOffer(s.SDP); err != nil {
			p.log.Warn("answer failed", "peer", short(d.From), "err", err)
			p.dropConn(nc, true)
		}
	case s.Type == "answer":
		if c == nil || !c.initiator {
			return
		}
		if err := c.acceptAnswer(s.SDP); err != nil {
			p.log.Warn("bad answer", "peer", short(d.From), "err", err)
			p.dropConn(c, true)
		}
	case s.Candidate != nil && s.Candidate.Candidate != "":
		if c == nil {
			return
		}
		c.addCandidate(webrtc.ICECandidateInit{
			Candidate:        s.Candidate.Candidate,
			SDPMid:           s.Candidate.SDPMid,
			SDPMLineIndex:    s.Candidate.SDPMLineIndex,
			UsernameFragment: s.Candidate.UFrag,
		})
	}
}

// broadcast sends msg on every open data channel.
func (p *Peer) broadcast(msg []byte) {
	p.mu.Lock()
	cs := make([]*conn, 0, len(p.conns))
	for _, c := range p.conns {
		cs = append(cs, c)
	}
	p.mu.Unlock()
	for _, c := range cs {
		c.send(msg)
	}
}

func (p *Peer) dropConn(c *conn, reannounce bool) {
	if c.isClosed() {
		return // pion reports Closed after our own Close(); nothing more to do
	}
	p.mu.Lock()
	if p.conns[c.remote] == c {
		delete(p.conns, c.remote)
	}
	p.mu.Unlock()
	c.close()
	if reannounce {
		p.announce() // y-webrtc does the same so others can retry
	}
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// glareToken mirrors y-webrtc's Date.now()+Math.random().
func glareToken() float64 { return float64(time.Now().UnixMilli()) + mrand.Float64() }
