# End-to-end harness

One command runs the whole chain for real: the `camhub` binary built from this checkout, the camera
page in headless Chromium, and a fake camera that plays a photo of a person (`fixtures/person.jpg`,
CC0). The page runs its real detection model on that picture; the harness moves the person around and
checks what arrives at the hub. It runs on the build server, never on your Mac.

```bash
./e2e/run.sh                      # camhub from this checkout + the committed page build (../mesh-camera-node/docs)
./e2e/run.sh --build-page         # build the page from ../mesh-camera-node source first (use after page changes)
./e2e/run.sh --page-url https://baditaflorin.github.io/mesh-camera-node/   # check a deployed page
./e2e/run.sh --only password      # one scenario: detection, password or consume
```

About 2 to 3.5 minutes for everything (the first run also pulls the Playwright image). Output is a
PASS/FAIL line per check and exit status 1 if anything failed; `e2e/out/` keeps `report.json`, each
scenario's hub log and event list, and screenshots (git-ignored).

## What it checks

| scenario | checks |
|---|---|
| `detection` | real model on the fake camera: lights on/off with a level, person present/absent with count and confidence, zone present/absent, line crossing in (count 1) then out (count 0), no page errors |
| `password` | a page with the right password joins and its events arrive; the hub accepts only sealed state; `/assign` reaches the page sealed and is applied; wrong-password and no-password pages are rejected, reported once, and never become devices |
| `consume` | `-exec` runs for matching events only, with the device in its environment; `-webhook` posts JSON; `GET /devices`; closing the page gives `device_offline` |

## What it cannot check

A real phone: touch drawing on the preview, screen lock, battery and heat, mobile networks and NAT,
the TURN relay with real credentials (the harness origin is `127.0.0.1`, which the credential service
refuses, so the page uses STUN only), and how auto-exposure behaves with a real lens. Keep a quick manual run on a phone
for those (QUICKSTART tests B and C).

## Notes for changing it

- The fake camera is `fakeCamera()` in `harness.mjs`: a canvas stream. `window.__scene` (`mode`,
  `level`, `x`) is what the test changes. `PERSON_X` says where the person stands in the photo.
- A harness that cannot fail is worthless: after changing a check, break the thing it guards (for
  example move the line out of the person's path) and confirm it goes red, then restore it.
- Findings so far: closing a page takes about 30 s to show as `device_offline` (the awareness
  timeout), because the page does not announce its leaving.
