# camera-mesh peer protocol (v1)

Pure mesh: no server in the data path. Camera nodes (phones, tablets, laptops) are
`mesh-common` browser pages. The Go program is one more **peer** in the same
y-webrtc room. Everything rides on **Yjs awareness** (JSON, ephemeral), field `cam`.
The Go peer never decodes the Yjs document, so it needs no Yjs implementation.

## Room

- y-webrtc room name: `<storagePrefix>:<roomId>` (what `mesh-common`'s `createRoomSync` builds).
- `roomId` is a random 128-bit value (the capability: whoever has the link can join).
- Signaling: y-webrtc JSON over WebSocket (`subscribe` / `publish` on topic = room name).
  Default `wss://turn.0docker.com/ws`; override for local tests (`ws://localhost:4444`).
- Join link (made by Go, scanned as QR or opened by hand):
  `https://<pages-host>/<app>/#r=<roomId>&x=<url-encoded JSON>` (`useMeshLink` wire format).
  `x` = `{"v":1,"name":"kitchen","checks":[<check>...]}` (plus `"pw"` when the room has a password,
  see "Room password"), so a device knows its name and
  what to look for the moment it opens. No hub round trip needed.

## Check (what a device is asked to look for)

```json
{ "id": "c1", "type": "person_presence",
  "params": { "minConfidence": 0.5, "presentAfterMs": 600, "absentAfterMs": 5000 } }
```

| type              | meaning                                   | params (defaults)                                             |
|-------------------|-------------------------------------------|----------------------------------------------------------------|
| `person_presence` | a person is / is not in view              | `minConfidence` 0.5, `presentAfterMs` 600, `absentAfterMs` 5000 |
| `person_count`    | number of people changed                  | `minConfidence` 0.5, `stableMs` 1000                            |
| `motion`          | movement / stillness                      | `threshold` 0.02, `presentAfterMs` 300, `absentAfterMs` 5000    |
| `object`          | a COCO label is / is not in view          | `label` (required), `minConfidence` 0.5, hold times as presence |
| `zone`            | something is / is not inside a named area | `name`, `x`,`y`,`w`,`h` (required), `label` `person`, `minConfidence` 0.5, `presentAfterMs` 600, `absentAfterMs` 5000, `dwellMs` (optional) |
| `line_crossing`   | people crossing a line; running count inside | `name`, `x1`,`y1`,`x2`,`y2` (required), `label` `person`, `minConfidence` 0.5, `invert` false |
| `lights`          | the room is lit / dark                    | `onAbove` 0.30, `offBelow` 0.18, `stableMs` 3000                |

### Spatial and light checks (additive)

All coordinates are **fractions of the camera frame**, 0 to 1, origin at the top left, y down,
measured on the frame the camera sees (not the mirrored preview). A detection's reference point
is the **bottom centre of its box** (where the thing stands).

- **`zone`**: a rectangle `x,y,w,h` (all in 0..1, `w` and `h` above 0, `x+w` and `y+h` at most 1)
  with a `name` (`[A-Za-z0-9 _-]{1,32}`). `present` once a matching detection's reference point has
  been inside for `presentAfterMs`, `absent` once none has for `absentAfterMs`. `count` is how many
  are inside. If `dwellMs` is set, one `dwell` event fires when something has stayed inside
  continuously that long (`ms` carries the elapsed time); it fires again only after the zone has
  been empty and re-entered.
- **`line_crossing`**: a directed line from `(x1,y1)` to `(x2,y2)` with a `name`. Each tracked
  detection that crosses it produces one event: `in` when its reference point goes from the
  negative to the positive side of `side(p) = (x2-x1)*(py-y1) - (y2-y1)*(px-x1)`, `out` for the
  reverse (`invert: true` swaps them). `count` is the running number inside: +1 for each `in`, -1
  for each `out`, never below 0 (an `out` while it is 0 leaves it at 0), counted since the device
  started. It is a count of crossings, not ground truth, so it can drift.
  Crossings need a detection rate of a few frames per second; a person who moves across faster
  than that is missed.
- **`lights`**: the mean brightness of the frame, 0 (black) to 1 (white). `on` once it has been
  at or above `onAbove` for `stableMs`, `off` once it has been at or below `offBelow` for
  `stableMs` (the gap between the two is hysteresis). The event's `level` is the brightness.
  Cameras adjust exposure automatically, so thresholds need tuning per camera and room; a device
  shows the live level to help.

Event fields added for these: `level` (0..1, `lights`), `ms` (duration, `dwell`). Event `state`
values: `zone`: `present` | `absent` | `dwell`; `line_crossing`: `in` | `out`; `lights`: `on` | `off`.
Device `state[<checkId>]` for these: `zone` as presence (`present`, `count`, `since`);
`line_crossing` `{ "in": n, "out": n, "inside": n }`; `lights` `{ "on": bool, "level": n, "since": ms }`.

Unknown types must be ignored by a device and reported in `unsupported`: the offending
types (e.g. `["thermal"]`), or the literal `"invalid"` for a malformed entry (bad id, duplicate
id, `object` without a label). Names are `[A-Za-z0-9_\- .]{1,32}`, check ids `[A-Za-z0-9_-]{1,32}`.

## Device state (awareness field `cam`, set by every camera node)

```json
{ "v": 1, "role": "camera", "name": "kitchen",
  "status": "running",
  "caps": ["person_presence", "person_count", "motion", "object"],
  "checks": [ <check>... ],
  "unsupported": [],
  "state": { "c1": { "present": true, "count": 1, "conf": 0.92, "since": 1733600000000 } },
  "seq": 7,
  "events": [ { "id": "k3f9-5", "t": 1733600001234, "check": "c1",
                "type": "person_presence", "state": "present", "count": 1, "conf": 0.92 } ] }
```

- `status`: `idle` (page open, camera not yet allowed) | `loading` | `running` | `no_camera` |
  `denied` | `error`. Only simulation reports `running` without a camera (the page says so).
- `detail` (optional string): why the status is `denied`, `no_camera` or `error`.
- `events`: the **last 16** events, oldest first. Edge-triggered only (state changes after
  hold times), never per frame. `id` is `<instance>-<n>`, unique per page load, `n` rising,
  so a consumer de-duplicates by `id` and loses nothing between awareness updates.
- `event.type` equals the check type. `state` is `present`/`absent` for presence, motion and
  object checks; for `person_count` it is `count` and `count` carries the number.
- A `present` event's `count` is the number of detections at that moment; `absent` carries
  `count: 0` and a `conf` of 0 or none (consumers ignore it). `motion` events carry no `count`; their `conf` is the fraction of
  changed pixels. The first stable answer of each check is emitted too, as a baseline.
- `t` is device wall-clock ms. A consumer should also stamp its own receive time.
- Awareness is renewed by y-protocols every 15 s; a peer silent for 30 s is dropped. The Go
  peer reports that as `device_offline` (and the first sighting as `device_online`).

## Hub state (awareness field `cam`, set by the Go peer)

```json
{ "v": 1, "role": "hub", "name": "hub", "rev": 3,
  "assign": { "kitchen": [ <check>... ], "porch": [ <check>... ] } }
```

A device whose `name` is a key of `assign` replaces its checks with that list whenever
`rev` changes. This is how you re-point a device later without a new link. Once seen, an
assignment wins over the checks in the link; an empty list is valid (the device runs nothing).

## Go peer wire details (y-webrtc 10.3, verified against its source)

- Signaling: `{"type":"subscribe","topics":[room]}`; announce =
  `{"type":"publish","topic":room,"data":{"type":"announce","from":<peerId>}}`.
  A peer that receives `announce` becomes the **initiator** and sends the offer.
  Signal = `{"type":"signal","to","from","token","signal":{type:"offer"|"answer",sdp} | {candidate:{...}}}`.
- Data channel messages are binary, lib0-framed: `varUint(type)`; 0 sync
  (`varUint(0|1|2)` + `varUint8Array`), 1 awareness (`varUint8Array`), 3 query awareness.
  The Go peer sends sync step 1 with an empty state vector and answers a step 1 with an
  empty step 2 (`00 00`); incoming doc updates are ignored.
- Awareness update: `varUint(n)`, then per client `varUint(clientID) varUint(clock) varString(json)`;
  json `null` means removed. Local state must be re-sent every 15 s with `clock+1`.
- Signaling is plain: y-webrtc's own room password is not used (the `mesh-common` room helper cannot
  pass one). This protocol has its own optional password, below.

## Room password (optional)

Without a password nothing in this section applies, and links and messages are exactly as above.

- **Password**: 8 to 64 characters, no control characters. It travels in the join link's `x` payload as
  `pw` (inside the `#` fragment, which no server sees). A device keeps it in its own storage; a hub-made
  link (`x` with `v: 1`) that has no `pw` clears it.
- **Key**: AES-256-GCM key = PBKDF2-HMAC-SHA256(password as UTF-8, salt = UTF-8 `camera-mesh/v1/<roomId>`,
  100000 iterations, 32 bytes).
- **Sealed `cam`**: the awareness field `cam` is `{"v":1,"e":"<sealed>"}`. `<sealed>` is base64url without
  padding of `iv || ciphertext || tag`: a fresh random 12-byte IV, the AES-GCM output, its 16-byte tag.
  The plaintext is the usual `cam` JSON (device or hub state, above); the associated data is the UTF-8
  `roomId`. Other awareness fields (`__peerId`) stay plain.
- **Rules**: with a password a peer publishes only sealed `cam` and ignores every `cam` that is plain or
  does not open; a refused state is dropped whole, so it cannot change anything. Without a password a
  sealed `cam` is ignored (it cannot be read). A device publishes nothing until its key is ready.
- **What it gives**: someone who only knows the room id (or sees the signaling traffic) cannot read
  events, device names or assignments, and cannot make a device appear, report an event or re-point a
  device. Both ends reject anything that does not carry the password.
- **What it does not**: the signaling server still sees the room name and who connects; there are no
  per-device keys and no rotation (use a new room and a new password to cut someone off); a peer that
  recorded sealed states can replay them; and a short password can be guessed offline from a recorded
  state, because PBKDF2 only slows that down.

## Server mode: heartbeat

On `camhub serve` the camera state also carries `health: {beat, battery?, charging?}`; `beat` changes every 10 s. It is ignored in the mesh.
