# go-camera-mesh

> Part of **camera-mesh**: this repo is the Go hub, [mesh-camera-node](https://github.com/baditaflorin/mesh-camera-node) is the browser page that phones and tablets open. Overview and architecture: [OVERVIEW.md](OVERVIEW.md).

The Go side of the camera mesh. It is a **headless peer** in a `mesh-common` (y-webrtc)
room: camera nodes (phones, tablets, laptops running the `mesh-camera-node` page) join by
link, detect things in the browser, and report edge events. This program mints the join
links and receives the events. No server is in the data path; video never leaves the device.

Wire format: [PROTOCOL.md](PROTOCOL.md).

## Use

```bash
# 1. a new room and a join link + QR for the first device
camhub invite -name kitchen -check person_presence

# 2. join the room as a peer and print events (one JSON object per line)
camhub watch -room <id>

# add another device later: same room, another link
camhub invite -room <id> -name porch -check motion -check object:label=cat
```

A check is `person_presence`, `person_count`, `motion` or `object:label=<COCO label>`, with
optional parameters: `person_presence:minConfidence=0.6,absentAfterMs=8000`. Long links make
dense QR codes: embed few checks in the link and re-point devices later with `/assign`.

`watch` flags: `-prefix` (mesh-common storagePrefix of the node app, default
`mesh-camera-node`), `-signaling` (default the same server mesh-common uses), `-turn`
(credential URL, empty = STUN only), `-turn-origin` (the credential service answers browser origins only, so
`camhub` sends an `Origin` header: by default the origin of `-page`, i.e. the deployed camera page), `-listen host:port` + `-token` for the local API,
`-webhook URL` with `-only person_presence:present` filters. Env: `CAMHUB_*`.

### Output

```json
{"type":"device_online","device":"kitchen","client_id":123,"status":"running","checks":[…],"state":{…}}
{"type":"event","device":"kitchen","client_id":123,"event":{"id":"k3f9-5","check":"c1","type":"person_presence","state":"present","count":1,"conf":0.92}}
{"type":"device_offline","device":"kitchen","client_id":123}
```

Events a device already had in its ring when the hub first saw it are not replayed;
`device_online` carries the current state instead. Every event is delivered once.

### Local API (`-listen`)

| route | |
|-------|-|
| `GET /events?device=&type=` | Server-Sent Events stream |
| `GET /devices` | online devices and their current state |
| `POST /assign` | `{"kitchen":[{"id":"c1","type":"motion"}]}` re-points a device by name |
| `GET /invite?name=&check=…` | join link as JSON; `&qr` (text) or `&qr=png` |

All but `/healthz` need `Authorization: Bearer <token>`; `-token` is required unless
`-listen` is a loopback address. Invite links contain the room id, which is the capability to
join, so keep them as private as the token.

## Build and test

Anyone can run `go vet ./... && go test -race ./...` and `go build ./cmd/camhub`. The maintainer runs heavy Go jobs on a build server instead of a laptop:

```bash
scripts/remote-go.sh vet ./...
scripts/remote-go.sh test -race -count=1 ./...
```

## How it joins

`internal/mesh` implements y-webrtc 10.3 from its source: signaling over WebSocket
(subscribe/publish), announce → the hearer initiates, offer/answer with trickle ICE and the
same glare rule, data channel framing in lib0 (`internal/lib0`), and y-protocols awareness
(`internal/yproto`). It sends an empty sync step 1/2 and ignores document updates, so it
needs no Yjs implementation. Tested Go↔Go in-process and against the real `y-webrtc` library in
a browser.

## Not done yet

- Room password (y-webrtc encrypts signaling with PBKDF2 + AES-GCM when one is set).
- Per-device authentication: today anyone holding the room link can join and report events.
- Rules beyond webhook filters (debounce, schedules, "person in kitchen AND door open").
- `go-common/server` wrapping (health, selftest, metrics) for fleet deployment.
