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

```bash
./camhub up -webhook http://homeassistant.local:8123/api/webhook/<id> -only person_presence:present
```

POSTs a JSON event whenever a person appears. `camhub watch` prints the same events as JSON lines for
scripts, and `-listen 127.0.0.1:8787` serves them at `GET /events` (see the README).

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
  to cut off old links.
- Video never leaves the phone; only small events do, through the shared signaling server
  `wss://turn.0docker.com/ws`.
- The detection model is downloaded from Google's model storage the first time a page needs it.
