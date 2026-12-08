# camera-mesh

Point a phone or tablet at something, add a check for it, and get events you can automate on
("person seen in the kitchen" → do X). Pure mesh: no server in the data path, video never leaves
the device, only small edge events do.

```
 phone / tablet / laptop                      Mac, Pi, server
 ┌──────────────────────────┐   WebRTC mesh   ┌──────────────────────────┐
 │ mesh-camera-node (page)  │◄───────────────►│ camhub (Go peer)         │
 │ camera → detectors in    │  y-webrtc room  │ mints join links + QR,   │
 │ the browser → events     │  awareness JSON │ prints/streams events,   │
 └──────────────────────────┘                 │ webhooks, /assign checks │
        opened from a link                    └──────────────────────────┘
```

| repo | what |
|------|------|
| [go-camera-mesh](https://github.com/baditaflorin/go-camera-mesh) (this one) | `camhub`: invite links, join the room, events, local API, webhooks, run-a-command; the wire format in [PROTOCOL.md](PROTOCOL.md) |
| [mesh-camera-node](https://github.com/baditaflorin/mesh-camera-node) | the browser page, live at https://baditaflorin.github.io/mesh-camera-node/ |
| [mesh-common](https://github.com/baditaflorin/mesh-common) | the shared mesh primitives both build on (WebRTC over Yjs) |

[PROTOCOL.md](PROTOCOL.md) here is the canonical copy; mesh-camera-node carries a copy for
reference, so change the spec here first.

## Try it locally (no camera needed)

```bash
# a y-webrtc signaling server (npm i y-webrtc, then:)
PORT=4444 node node_modules/y-webrtc/bin/server.js

# clone the three repos side by side, then in go-camera-mesh/ (build camhub with `go build ./cmd/camhub`):
ROOM=$(camhub invite -name x -qr=false | awk '/^room:/{print $2}')
camhub watch -room $ROOM -signaling ws://localhost:4444 -turn "" -listen 127.0.0.1:8787 &

# in mesh-camera-node/ (see its CAMERA-NODE.md for setup):
VITE_SIGNALING_URL=ws://localhost:4444 VITE_TURN_TOKEN_URL= npx vite --host 127.0.0.1 &
camhub invite -room $ROOM -name kitchen -check person_presence \
  -page 'http://localhost:5173/mesh-camera-node/?sim=1'      # open the printed link
```

`?sim=1` runs a simulated detector. Events appear on `camhub`'s stdout and at `GET /events`.
`curl -XPOST localhost:8787/assign -d '{"kitchen":[{"id":"c1","type":"motion"}]}'` re-points the device live.
Against the deployed page, drop the local flags: `camhub watch -room <id>` uses the default signaling
server and TURN credentials.

## Status (2026-12-07)

Verified: Go unit and race tests (build server); the Go peer against the real `y-webrtc` library in a
browser; the real node page in simulated mode against the Go hub, both directions (events up,
`/assign` down); the page **deployed** on GitHub Pages talking to `camhub` through the default
`wss://turn.0docker.com/ws`; TURN credentials loading from the credential service.

Not verified: real detection on camera frames (the MediaPipe model and wasm have not run in a
browser), phones and tablets, and a connection that actually has to relay through TURN.

## Before real use

- Anyone holding a join link can join the room and report events: add a room password and
  per-device authentication (see README, "Not done yet").
- The camera needs `https://` or `localhost`; the deployed page covers this. An HTTPS page cannot call a
  plain-HTTP LAN address, which is why the hub is a mesh peer rather than an HTTP server.
