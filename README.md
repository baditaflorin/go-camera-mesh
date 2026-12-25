# go-camera-mesh

> Part of **camera-mesh**: this repo is the Go hub, [mesh-camera-node](https://github.com/baditaflorin/mesh-camera-node) is the browser page that phones and tablets open. Overview and architecture: [OVERVIEW.md](OVERVIEW.md).

The Go side of the camera mesh. It is a **headless peer** in a `mesh-common` (y-webrtc)
room: camera nodes (phones, tablets, laptops running the `mesh-camera-node` page) join by
link, detect things in the browser, and report edge events. This program mints the join
links and receives the events. No server is in the data path; video never leaves the device. (The web service, `camhub serve`, can send one still photo with an alert, only when an alert asks for it.)

**First time? Follow [QUICKSTART.md](QUICKSTART.md)**: install, then test with your laptop and phone.

Wire format: [PROTOCOL.md](PROTOCOL.md).

## Install

Download a binary from the [latest release](https://github.com/baditaflorin/go-camera-mesh/releases/latest)
(`camhub-darwin-arm64`, `-darwin-amd64`, `-linux-amd64`, `-linux-arm64`), or
`go install github.com/baditaflorin/go-camera-mesh/cmd/camhub@latest`.

## Use

```bash
camhub up                       # shows a QR code for your phone, then prints what it sees
camhub up -sim                  # same with a simulated camera: no real camera needed
camhub invite -name tablet -check motion   # another device in the same room
camhub watch                    # the same events as JSON lines, for scripts
```

The room is remembered between runs (`up -new` starts a fresh one), so links you already scanned keep working.

A check is `person_presence`, `person_count`, `motion`, `object:label=<COCO label>`, `lights`,
`zone:name=..,x=..,y=..,w=..,h=..` or `line:name=..,x1=..,y1=..,x2=..,y2=..` (counts people in and out; see
QUICKSTART.md, section 5), with
optional parameters: `person_presence:minConfidence=0.6,absentAfterMs=8000`. Long links make
dense QR codes: embed few checks in the link and re-point devices later with `/assign`.

`up`/`watch` flags: `-prefix` (mesh-common storagePrefix of the node app, default
`mesh-camera-node`), `-signaling` (default the same server mesh-common uses), `-turn`
(credential URL, empty = STUN only), `-turn-origin` (the credential service answers browser origins only, so
`camhub` sends an `Origin` header: by default the origin of `-page`, i.e. the deployed camera page), `-relay-only` (use only TURN relay candidates, to test the relay path; fails fast without TURN), `-listen host:port` + `-token` for the local API,
`-password` (or `CAMHUB_PASSWORD`; optional room password, see QUICKSTART.md section 7), `-webhook URL` or `-exec 'COMMAND'` (run per event with `CAMHUB_*` variables and the JSON on stdin; `-exec-timeout`)
with `-only person_presence:present` filters. QUICKSTART.md section 6 lists the variables. Env: `CAMHUB_*`.

### Testing

`./e2e/run.sh` runs the real binary, the real camera page and a fake camera end to end on the build
server (see [e2e/README.md](e2e/README.md)). Unit tests: `scripts/remote-go.sh test -race ./...`.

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

## As a web service (`camhub serve`)

`camhub serve -domain cams.example.org` runs camhub as one internet-facing program: its own HTTPS certificate,
a login (owner and viewers), a dashboard, the camera page, phones over secure WebSockets, signed webhooks and an
activity log. See [SERVER.md](SERVER.md) for the design and security model and [QUICKSTART.md](QUICKSTART.md) section 8 to set it up.
After a new page build run `scripts/sync-page.sh` and commit `internal/server/web/node`.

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

- Per-device authentication: today anyone holding the room link can join and report events.
- Rules beyond `-only` filters (debounce, schedules, "person in kitchen AND door open").
- `go-common/server` wrapping (health, selftest, metrics) for fleet deployment.
