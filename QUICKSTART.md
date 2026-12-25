# Quickstart: test it with a laptop and a phone

You need a laptop (macOS or Linux) and a phone with a browser. Nothing is installed on the phone.
Both need internet access; the same Wi-Fi is the easiest first try.

## 1. Install `camhub` on the laptop

macOS on Apple silicon (M1 to M4):

```bash
curl -L -o camhub https://github.com/baditaflorin/go-camera-mesh/releases/latest/download/camhub-darwin-arm64
chmod +x camhub
./camhub version
```

Other machines: replace `darwin-arm64` with `darwin-amd64` (Intel Mac), `linux-amd64` or `linux-arm64`
(`uname -m` says which: `arm64`/`aarch64` or `x86_64`). With Go installed you can also run
`go install github.com/baditaflorin/go-camera-mesh/cmd/camhub@latest`.

If macOS asks whether `camhub` may accept incoming network connections, click **Allow**; that lets the
phone connect straight to the laptop on the same Wi-Fi.

## 2. Test A: no camera needed (30 seconds)

```bash
./camhub up -sim
```

It prints a QR code and a link (make the terminal window tall enough to show the whole QR code, or just use the link). On the phone, open the camera app, point it at the QR code and tap the
banner (or type the link into the browser). The page says **"Camera node (simulated)"**. In the laptop
terminal you should see lines appear within a few seconds:

```
15:04:05  phone: connected, camera running (watching for person presence)
15:04:09  phone: PERSON seen (1 person, 90%)
15:04:21  phone: person gone
```

That proves the whole chain: phone page, mesh, laptop. Stop with `Ctrl-C`.

## 3. Test B: the laptop's own webcam

```bash
./camhub up -name laptop
```

Ignore the QR code. Copy the link printed under it into a browser tab **on the same laptop**
(Chrome, Safari or Firefox). Tap **Start camera** and allow the camera. The first start downloads a small
detection model (about 7 MB), so give it a few seconds. Then sit in front of the camera and walk away:

```
15:09:12  laptop: PERSON seen (1 person, 88%)
15:09:30  laptop: person gone
```

A person must stay in view for a moment before it counts, and be gone for about 5 seconds before "person
gone"; this avoids flicker.

## 4. Test C: your phone as the camera

```bash
./camhub up -name phone
```

1. Scan the QR code with the phone's camera app and open the link (Safari on iPhone, Chrome on Android).
2. Tap **Start camera** and allow the camera. Prop the phone up facing where people walk.
3. Walk in front of it and out again. The laptop prints `PERSON seen` / `person gone`.

Keep the page open in the foreground with the screen on. Browsers stop the camera when a page is hidden or
the phone locks. The page asks the phone to keep the screen awake while the camera runs; if your browser
doesn't allow that (older iOS), turn off auto-lock for the test.

Add more things to look for, or more devices, any time:

```bash
./camhub invite -name tablet -check motion          # another device, same room
./camhub up -check person_presence -check object:label=cat
```

Checks: `person_presence`, `person_count`, `motion`, `object:label=<name>` (any of 80 everyday objects such as
`cat`, `dog`, `cup`, `laptop`, `bicycle`).

## 5. Zones, entries and lights (needs camhub v0.2.0 or newer)

Check with `./camhub version`; to update, run the download command from step 1 again.

Beyond "is someone there", a phone can tell you **where**, **who came in or out**, and **whether the lights are on**.
Easiest is to draw them on the phone itself. When the camera runs, tap **Show preview** (it stays on the phone, the
video is never sent anywhere), then:

- **Add zone**: drag a rectangle on the picture, for example around a doorway or the sofa.
  The terminal then says `zone "door" occupied (1)` and `zone "door" empty`.
- **Add line**: drag a line across a doorway. People crossing it are counted: `IN through line "door" (2 inside)`
  and `OUT through ...`. An arrow shows which direction counts as IN; flip it if it is backwards.
- **Add lights check**: reports `lights ON (brightness 55%)` / `lights OFF (...)`. The preview shows the live
  brightness; phone cameras adjust exposure by themselves, so check it in your room and, if needed, set the
  thresholds with `./camhub invite -name phone -check lights:onAbove=0.4,offBelow=0.2`.

You can also set them from the laptop (positions are fractions of the picture, 0 to 1 from the top left):

```bash
./camhub up -check 'zone:name=door,x=0.6,y=0.2,w=0.3,h=0.7' -check 'line:name=door,x1=0.5,y1=0,x2=0.5,y2=1' -check lights
```

Good to know:
- The point that counts is where a person *stands* (the bottom middle of their box), so put zones at floor level.
- The in/out number counts crossings, so it can drift (someone turning back on the line, two people close together,
  or fast movers who are missed). Treat it as a hint, not a head count.
- Drawing with a finger is built but so far tested with a mouse only; tell me if the touch handling misbehaves.

## 6. Use the events

`camhub` is the part that receives what the phones see, so it has to be running (on a laptop, or on
something always on such as a spare computer or Raspberry Pi). It can hand events on in four ways. All of
them take `-only TYPE[:STATE]` (repeatable) to pick which events, for example `-only person_presence:present`,
`-only zone:present`, `-only line_crossing:in`, `-only lights:off`.

**Run a command** (needs v0.3.0 or newer): the simplest way to make something happen.

```bash
./camhub up -exec './on-event.sh' -only person_presence:present
```

The command (run with `sh -c`) is started once per matching event, one at a time and in order, and gets the
details as environment variables and as the JSON event on standard input:

| variable | example | |
|---|---|---|
| `CAMHUB_DEVICE` | `phone` | the device name |
| `CAMHUB_EVENT` | `person_presence:present` | check type and new state |
| `CAMHUB_TYPE`, `CAMHUB_STATE` | `zone`, `dwell` | the two halves of the above |
| `CAMHUB_LABEL` | `door` | name of the zone or line, or the object label |
| `CAMHUB_COUNT` | `1` | people counted, or the running count inside for a line |
| `CAMHUB_CONF` | `0.90` | confidence, 0 to 1 |
| `CAMHUB_LEVEL`, `CAMHUB_MS` | `0.55`, `4003` | lights brightness; how long someone stayed in a zone |
| `CAMHUB_TIME`, `CAMHUB_ID`, `CAMHUB_CHECK` | | when the hub got it (ms), event id, check id |

A small example, `on-event.sh`:

```bash
#!/bin/sh
case "$CAMHUB_EVENT" in
  person_presence:present) curl -s -X POST http://homeassistant.local:8123/api/webhook/<id> ;;
  lights:off)              echo "lights went off in $CAMHUB_DEVICE" ;;
esac
```

Rules: always put the variables in double quotes; a command that takes longer than 30 seconds is stopped
(`-exec-timeout 1m` changes that); its output appears in the terminal. Event data is only ever passed in
variables and on stdin, never pasted into the command, and the text in the variables is cut down to letters,
digits and `space _ - . :`. Remember that anyone who has the room link can make events happen, so a script
that unlocks a door is a bad idea (see "Things to know").

**Send to a URL (webhook)**: for Home Assistant, n8n, Node-RED and similar.

```bash
./camhub up -webhook http://homeassistant.local:8123/api/webhook/<id> -only person_presence:present
```

POSTs one JSON event per matching event (device online/offline notices are always sent too, so ignore
anything whose `type` is not `event`).

**JSON lines for your own script**:

```bash
./camhub watch 2>/dev/null | jq -r 'select(.type=="event" and .event.state=="present") | .device + " saw something"'
```

**Local HTTP API**: `./camhub up -listen 127.0.0.1:8787`, then `curl -N localhost:8787/events` is a live
stream (add `?device=phone&type=zone` to filter) and `curl localhost:8787/devices` shows who is online and
their current state (see the README).

## 7. Optional room password (needs camhub v0.4.0 or newer)

By default anyone who has your link can join. A password adds a second lock: everything the devices and
`camhub` send (names, events, assignments) is encrypted with it, and anything that doesn't carry it is ignored.

```bash
export CAMHUB_PASSWORD='something of 8 to 64 characters'
./camhub up
```

`camhub up` and `camhub invite` put the password into the links and QR codes they make, so the phone needs
nothing extra: open the link once and the phone remembers it. A phone that opens a link without the password
(or with a wrong one) is ignored, and the terminal says `ignoring a peer whose data does not match the room password`.
Without `CAMHUB_PASSWORD` nothing changes. (`-password` works too, but then the password shows in the process list.)

Know the limits: the link now contains the password, so treat links like passwords still; the signaling server
still sees that a room exists and who connects, just not what they say; there are no per-device keys and no
rotation (to cut someone off, use `./camhub up -new` and a new password); and a short password can be guessed
offline by someone who recorded the traffic, so use a long one. Older `camhub` versions and old pages can't
join a room that has a password. Details: PROTOCOL.md, "Room password".

## 8. Run it as a web service at your own domain (needs camhub v0.5.0 or newer)

Everything above runs on your own computer. To have it always on, at an address like
`https://cams.example.org`, run one program on a server. Several people can log in (the owner changes
things, viewers only look), and phones connect from anywhere. No GitHub Pages and no relay servers are involved.

You need: a server with a public address, and a domain name (an `A` record) pointing at it. Ports 80 and 443 must be free.

```bash
# on the server (Linux, amd64 shown; use camhub-linux-arm64 on ARM)
curl -L -o camhub https://github.com/baditaflorin/go-camera-mesh/releases/latest/download/camhub-linux-amd64
chmod +x camhub
./camhub serve -domain cams.example.org -data ./camhub-data
```

The first start prints a one-time link, `https://cams.example.org/setup#...`. Open it, choose your name and a
password (12 characters or more): you are the owner. Then:

1. **Cameras**, **Add a camera**: say where it will be and what it should look for, press *Show the code*, point the phone's camera at it and tap *Start camera* on the phone. The screen shows when it is connected and watching. The code works once and expires after 15 minutes.
2. **Settings**, **People**: *Make an invite link* gives a one-time link for a viewer (or another owner).
3. **Settings**, **Other programs**: *Make a key* gives a read-only key for Home Assistant, n8n or scripts (`/api/stream`, `/api/events`, `/api/devices`).

Then make it useful (needs camhub v0.10.0 or newer):

- **Alerts**, **Add an alert**: *when* a camera *sees* a person, car, dog, cat, bicycle or bird, *then* notify you, add a
  photo, beep, say something, or call a web address (**Settings**, **Actions**). The **Home / Away** switch quiets them.
- Only the driveway, or who crossed the gate: on that phone tap **Show picture and setup**, then **Watch one area only**
  or **Notice who crosses a line**.
- A false alarm: tap **That was wrong** in **History**. A daily summary: **Settings**.
- Video never leaves the phone. A still photo does, only if you tick **Add a photo** on an alert.

To keep it running: `deploy/camhub.service` (systemd) or the `Dockerfile` in this repository. Details, the security
model and every route are in [SERVER.md](SERVER.md). Lost your password? Restart with `-owner-link` and open the link it prints.

Already have nginx on ports 80/443? Run `camhub serve -domain cams.example.org -listen 127.0.0.1:8480` and add `deploy/nginx.conf` (see SERVER.md, "Behind your own nginx").

Try it on your own machine first, without a domain: `./camhub serve -listen 127.0.0.1:8080 -data ./camhub-data`, then open the setup link.

## If something doesn't work

| what you see | what to do |
|---|---|
| Nothing appears after opening the link | Run `./camhub up -v` and watch for warnings. Both devices need internet; some VPNs and corporate Wi-Fi block WebRTC, try a phone hotspot. |
| `camera was denied` | Allow the camera in the browser's site settings (on iPhone: the `aA` menu in Safari, Website Settings) and tap **Try again**. |
| `camera unavailable` | The page needs `https`. Use the link `camhub` printed, not a hand-typed address. |
| Stuck on "starting" | The model is still downloading (about 7 MB), or the phone is slow; wait 20 seconds. |
| `connected` but no `PERSON seen` | Make sure the camera shows a whole person in decent light; the phone must be upright and still. |
| Phone goes `disconnected` after a while | The screen locked or the tab went to the background. Keep it in front. |
| Want a clean start | `./camhub up -new` creates a new room (old links stop working). |

When reporting a problem, include the `./camhub up -v` output and what the phone page shows (its status line).

## Things to know

- Anyone who has the link can join your room and report events, so treat links like passwords. Use `-new`
  to cut off old links, or add a room password (section 7).
- Video never leaves the phone; only small events do, through the shared signaling server
  `wss://turn.0docker.com/ws`.
- The detection model is downloaded from Google's model storage the first time a page needs it.
