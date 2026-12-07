package mesh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"

	"github.com/pion/webrtc/v4"

	"github.com/baditaflorin/go-camera-mesh/internal/yproto"
)

// conn is the WebRTC connection to one remote peer.
type conn struct {
	p         *Peer
	remote    string
	initiator bool
	pc        *webrtc.PeerConnection
	glare     float64 // set once we have sent an offer

	mu           sync.Mutex
	dc           *webrtc.DataChannel
	dcOpen       bool
	sigReady     bool // our offer/answer is out; candidates may follow
	pendingSig   []map[string]any
	remoteSet    bool
	pendingCands []webrtc.ICECandidateInit
	closed       bool
}

func (p *Peer) newConn(ctx context.Context, remote string, initiator bool) (*conn, error) {
	rtcCfg := webrtc.Configuration{ICEServers: p.cfg.ICEServers}
	if p.cfg.RelayOnly {
		rtcCfg.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	pc, err := p.api.NewPeerConnection(rtcCfg)
	if err != nil {
		return nil, err
	}
	c := &conn{p: p, remote: remote, initiator: initiator, pc: pc}
	p.mu.Lock()
	p.conns[remote] = c
	p.mu.Unlock()

	pc.OnICECandidate(func(ic *webrtc.ICECandidate) {
		if ic == nil {
			return
		}
		j := ic.ToJSON()
		cand := map[string]any{"candidate": j.Candidate}
		if j.SDPMid != nil {
			cand["sdpMid"] = *j.SDPMid
		}
		if j.SDPMLineIndex != nil {
			cand["sdpMLineIndex"] = *j.SDPMLineIndex
		}
		c.sendSignal(map[string]any{"candidate": cand}, false)
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateConnected {
			p.logSelectedPair(pc, remote)
		}
		if s == webrtc.PeerConnectionStateFailed || s == webrtc.PeerConnectionStateClosed {
			p.dropConn(c, true)
		}
	})
	pc.OnDataChannel(c.setupDC) // used when the remote is the initiator

	if initiator {
		var nb [20]byte
		_, _ = rand.Read(nb[:])
		dc, err := pc.CreateDataChannel(hex.EncodeToString(nb[:]), nil)
		if err != nil {
			p.dropConn(c, false)
			return nil, err
		}
		c.setupDC(dc)
		offer, err := pc.CreateOffer(nil)
		if err != nil {
			p.dropConn(c, false)
			return nil, err
		}
		c.glare = glareToken()
		if err := pc.SetLocalDescription(offer); err != nil {
			p.dropConn(c, false)
			return nil, err
		}
		c.sendSignal(map[string]any{"type": "offer", "sdp": offer.SDP}, true)
	}
	return c, nil
}

func (c *conn) acceptOffer(sdp string) error {
	if err := c.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		return err
	}
	c.flushCandidates()
	answer, err := c.pc.CreateAnswer(nil)
	if err != nil {
		return err
	}
	if err := c.pc.SetLocalDescription(answer); err != nil {
		return err
	}
	c.sendSignal(map[string]any{"type": "answer", "sdp": answer.SDP}, true)
	return nil
}

func (c *conn) acceptAnswer(sdp string) error {
	if err := c.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}); err != nil {
		return err
	}
	c.flushCandidates()
	return nil
}

// addCandidate queues a remote candidate until the remote description is set.
func (c *conn) addCandidate(ci webrtc.ICECandidateInit) {
	c.mu.Lock()
	if !c.remoteSet {
		if len(c.pendingCands) < 64 {
			c.pendingCands = append(c.pendingCands, ci)
		}
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	if err := c.pc.AddICECandidate(ci); err != nil {
		c.p.log.Debug("add candidate failed", "peer", short(c.remote), "err", err)
	}
}

func (c *conn) flushCandidates() {
	c.mu.Lock()
	c.remoteSet = true
	cands := c.pendingCands
	c.pendingCands = nil
	c.mu.Unlock()
	for _, ci := range cands {
		if err := c.pc.AddICECandidate(ci); err != nil {
			c.p.log.Debug("add candidate failed", "peer", short(c.remote), "err", err)
		}
	}
}

// sendSignal publishes one signaling message to the remote peer. Candidates are
// held back until our offer/answer has gone out, so the remote sees them in order.
func (c *conn) sendSignal(sig map[string]any, isDesc bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if !isDesc && !c.sigReady {
		if len(c.pendingSig) < 64 {
			c.pendingSig = append(c.pendingSig, sig)
		}
		return
	}
	c.publishLocked(sig)
	if isDesc {
		c.sigReady = true
		for _, s := range c.pendingSig {
			c.publishLocked(s)
		}
		c.pendingSig = nil
	}
}

func (c *conn) publishLocked(sig map[string]any) {
	token := c.glare
	if token == 0 { // only an initiator's offer counts for glare; others send a fresh token
		token = glareToken()
	}
	_ = c.p.sig.publish(c.p.cfg.Room, map[string]any{
		"to": c.remote, "from": c.p.id, "type": "signal", "token": token, "signal": sig,
	})
}

func (c *conn) setupDC(dc *webrtc.DataChannel) {
	c.mu.Lock()
	c.dc = dc
	c.mu.Unlock()
	dc.OnOpen(func() {
		c.mu.Lock()
		c.dcOpen = true
		c.mu.Unlock()
		c.p.log.Info("peer connected", "peer", short(c.remote))
		c.send(yproto.SyncStep1Message())
		c.send(yproto.QueryAwarenessMessage())
		if m := c.p.aw.LocalMessage(); m != nil {
			c.send(m)
		}
	})
	dc.OnClose(func() { c.p.dropConn(c, true) })
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if m.IsString {
			return
		}
		c.handle(m.Data)
	})
}

func (c *conn) handle(data []byte) {
	cl, err := yproto.Classify(data)
	if err != nil {
		return
	}
	switch cl.Type {
	case yproto.MsgSync:
		if cl.Sync == yproto.SyncStep1 {
			c.send(yproto.SyncStep2EmptyMessage()) // we hold no document: reply with an empty update
		}
	case yproto.MsgQueryAwareness:
		if m := c.p.aw.LocalMessage(); m != nil {
			c.send(m)
		}
	case yproto.MsgAwareness:
		changes, err := c.p.aw.Apply(cl.Payload)
		if err != nil {
			c.p.log.Debug("bad awareness update", "peer", short(c.remote), "err", err)
		}
		for _, ch := range changes {
			c.p.emit(context.Background(), ch)
		}
	}
}

func (c *conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *conn) open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dcOpen && !c.closed
}

func (c *conn) send(msg []byte) {
	c.mu.Lock()
	dc, ok := c.dc, c.dcOpen && !c.closed
	c.mu.Unlock()
	if ok {
		_ = dc.Send(msg)
	}
}

func (c *conn) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.dcOpen = false
	c.mu.Unlock()
	_ = c.pc.Close()
}

// logSelectedPair says which kind of path ICE settled on (host, srflx or relay), so an
// operator can tell a direct connection from one that goes through TURN.
func (p *Peer) logSelectedPair(pc *webrtc.PeerConnection, remote string) {
	sctp := pc.SCTP()
	if sctp == nil {
		return
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		return
	}
	p.log.Info("ice path selected", "peer", short(remote),
		"local", pair.Local.Typ.String(), "remote", pair.Remote.Typ.String(), "protocol", pair.Local.Protocol.String())
}
