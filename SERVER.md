# camhub as a web service (`camhub serve`)

One program on your server, at your own domain. It serves the camera page and a dashboard, keeps the
accounts, and talks to the phones over secure WebSockets. No GitHub Pages, no signaling server, no
relay. (The peer-to-peer mesh mode, `camhub up`, stays as it is for local use.)

```bash
camhub serve -domain cams.example.org -data /var/lib/camhub
```

Ports 80 and 443 must reach the machine. The certificate comes from Let's Encrypt by itself.
The first start prints a one-time setup link where you choose the owner password. If an owner loses
the password, restart with `-owner-link` to print a one-time link that adds another owner.

## Scope of Phase 1 (and what is deliberately left out)

In: owner and viewer accounts, password login, one-time invites for people and for phones, per-phone
keys with revocation, live dashboard, event history, read-only API tokens, signed webhooks, audit log,
and alert rules (added in v0.10.0).
Left out on purpose: passkeys and TOTP, email, self-registration, more than two roles, a scripting or
automation engine (rules are one "when, then" line each), a database (one private JSON file is enough for a household), several hubs behind one domain.
`X-Forwarded-For` is believed only in the behind-a-proxy mode below, and only from the proxy addresses you
list; everywhere else the address used for throttling is the connection's own.

## Who can do what

| | owner | viewer | phone | API token |
|---|---|---|---|---|
| see devices, events, live stream | yes | yes | no | yes (read only) |
| change a phone's checks, revoke a phone | yes | no | no | no |
| invite people or phones, manage users and tokens | yes | no | no | no |
| send its own events | no | no | yes (only its own) | no |

People are never self-registered: the owner makes a one-time link.

## Accounts and sessions

- Passwords: at least 12 characters, stored as argon2id (64 MiB, 2 passes). Login answers the same for
  an unknown user and a wrong password and takes the same time. At most two password hashes run at once,
  so a burst of logins cannot use up memory.
- Guessing is throttled: every attempt is counted before the password check (a burst of parallel guesses
  cannot slip through), per client address (5 tries, then waits of 2 s, 4 s, ... up to 15 minutes; a
  successful login gives its try back) and per account (10 tries, waits up to 5 minutes). An IPv6 address
  counts as its /64. Trade-off: someone who keeps guessing a name can keep that account waiting for a few
  minutes; the owner can always get back in with `-owner-link`. Account names are ASCII only and compared
  that way, so look-alike spellings cannot dodge the account limit.
- Session: a random 256-bit value in a cookie (`__Host-camhub` over HTTPS: `Secure`, `HttpOnly`,
  `SameSite=Strict`, `Path=/`). The server keeps only its SHA-256. Idle for 12 h or 7 days old: expired.
  Logging out, disabling a user or deleting a user ends their sessions at once, and a live feed that was
  open for them stops within 15 seconds. A person keeps at most 10 logins (the oldest are dropped).
- Browser requests that change something must carry `X-CamHub: 1` and, when the browser sends an
  `Origin`, it must be this site. (Cookie `SameSite=Strict` is the first wall, this is the second.)
- First run: with no users, the log shows `https://<domain>/setup#<token>` (valid 30 minutes, once).
  New users: the owner creates a link `https://<domain>/join#<token>` (valid 24 hours, once, fixed role).
  Tokens travel in the URL fragment, which is never sent to a server, and are stored hashed.

## Phones (devices)

1. The owner creates a phone invite (a name, optionally checks) and gets a link and QR code:
   `https://<domain>/mesh-camera-node/#enroll=<token>`; one use, 15 minutes.
2. The phone page sends the token to `POST /api/enroll` and receives `{id, secret, name}`. The secret
   is 256 random bits; the server keeps only its SHA-256. The page stores them in its own storage and
   removes the token from the address bar.
3. From then on the page opens `wss://<domain>/ws/device` and authenticates with its first frame.
   The owner can revoke a phone at any time: its socket is closed and its secret stops working.
4. A phone's name is the one the owner gave it; whatever name a phone reports is ignored, so a phone
   cannot pose as another.

### Device WebSocket (JSON text frames, `v` 1)

| direction | frame |
|---|---|
| phone → server, first, within 5 s | `{"t":"hello","v":1,"id":"…","secret":"…"}` |
| server → phone | `{"t":"ok","name":"kitchen","rev":3,"checks":[…],"photos":false}` or the socket closes (code 4401) |
| phone → server | `{"t":"state","cam":{…device state, PROTOCOL.md…}}` (as the page publishes it today) |
| server → phone | `{"t":"assign","rev":4,"checks":[…]}` when the owner changes its checks, with `"name"` when the owner renames it |
| server → phone | `{"t":"act","beep":true,"say":"…","photo":"<id>"}` when an alert rule fires (each part optional) |
| phone → server | `{"t":"photo","id":"<id>","jpeg":"<base64>"}`, only in answer to that `act` |
| phone → server | `{"t":"areas","checks":[zone, line_crossing, lights]}` after drawing on the phone |
| server → phone | `{"t":"revoked"}` then close (4401) |

Close codes: 4401 the key is wrong or revoked (the phone must forget it and not reconnect); 4409 the same
phone connected a second time and this older connection was replaced (do not reconnect; keep the key).

Limits: frames at most 256 KiB; state updates at most 5 per second with a burst of 20, extra ones are
dropped; events at most 10 per second per phone (burst 50); at most 4 sockets per address may wait for
their hello, 64 in all; checks a phone reports are validated like assigned ones (invalid ones are dropped); the server pings every 20 s and closes a silent phone after 45 s; the moment the socket closes
the device is `device_offline` (no 30-second wait). The server runs the same hub logic as `camhub up`
(`internal/hub`): the same events, the same de-duplication by event id.

## HTTP API (same origin; session cookie, or `Authorization: Bearer <token>` for read routes)

| route | who | |
|---|---|---|
| `GET /api/hello` | anyone | `{camhub, version, setup}`; nothing sensitive |
| `POST /api/setup`, `POST /api/join` | token holder | create the owner or an invited user |
| `POST /api/enroll` | token holder | a phone trades its one-time invite for `{id, secret, name}` (403 for a bad, used or expired token, 429 when throttled) |
| `POST /api/login`, `POST /api/logout`, `GET /api/me` | | |
| `GET /api/devices` | any login or token | registered phones with live state |
| `GET /api/events?limit=` | any login or token | recent events, oldest first |
| `GET /api/stream` | any login or token | Server-Sent Events, the live feed (`event:` types as `camhub watch`) |
| `POST /api/device-invites` | owner | `{name, checks[]}` → `{link, expires}` |
| `PUT /api/devices/{id}/checks`, `DELETE /api/devices/{id}` | owner | change checks / revoke |
| `PATCH /api/devices/{id}` | owner | `{name}` renames (a connected phone is told at once and stays connected), or `{pause_minutes}` (0 to 1440) pauses alerts |
| `POST /api/devices/{id}/link` | owner | a new one-time link for this camera; opening it moves the camera to that phone, the old key stops working |
| `GET /api/rules` / `POST`, `PUT`, `DELETE /api/rules/{id}` | any login / owner | alert rules |
| `GET /api/settings`, `PUT /api/mode`, `PUT /api/summary-settings` | any login / owner | Home or Away `{home}`; daily summary `{at, tz}` |
| `GET /api/summary?tz=` | any login or token | what was seen today, per camera |
| `GET/POST/DELETE /api/actions`, `POST /api/actions/{id}/test` | owner | addresses rules call; only the host is ever read back |
| `PUT /api/devices/{id}/areas`, `POST /api/devices/{id}/feedback` | owner | areas and lines; "that was wrong" `{thing, delta}` |
| `GET /api/photos/{id}` / `DELETE /api/photos` | any login / owner | alert photos (never for API tokens) |
| `GET/POST/DELETE /api/users`, `POST /api/user-invites` | owner | |
| `GET/POST/DELETE /api/tokens` | owner | read-only API tokens, shown once, stored hashed |
| `GET /api/audit?limit=` | owner | the activity log |
| `POST /api/qr` | owner | `{text}` → PNG QR code; only links of this site are accepted, and the link travels in the body, never in a URL |

Bodies are JSON, at most 64 KiB. Errors are `{"error": "..."}` without internal detail.

## Transport and headers

- HTTPS only when `-domain` is set (TLS 1.2+, automatic certificates, HTTP on port 80 only redirects and
  answers the certificate challenge). `-listen 127.0.0.1:8080` serves plain HTTP for local testing only.
- Every response: `Strict-Transport-Security`, `Content-Security-Policy` (own origin only; the detection
  model and the wasm are served from the program itself, nothing from a third party), `X-Content-Type-Options`,
  `Referrer-Policy: no-referrer`, `Permissions-Policy: camera=(self)`, `X-Frame-Options: DENY`, no caching
  for `/api`.
- The server never logs tokens, secrets, passwords or URL fragments. (The one-time setup and owner links
  are printed to the console on purpose; they expire and work once. Anyone who can read the service log can
  read them, so keep the log private.)
- At most 2000 open connections; request bodies must arrive within 10 s; a live feed reader that stops
  reading is dropped after 10 s; at most 5 live feeds per login or token.

## Automations

`camhub serve -webhook https://…/hook -only person_presence:present` posts events as today, signed
(secret from `-webhook-secret` or `CAMHUB_WEBHOOK_SECRET`): `X-CamHub-Timestamp` (unix seconds) and
`X-CamHub-Signature: sha256=HMAC-SHA256(secret, timestamp + "." + body)`; reject posts whose timestamp is
more than a few minutes off. `X-CamHub-Delivery` is the same for every retry of one event, so a receiver
can drop duplicates. On a public service (`-domain`) the URL must be HTTPS and a secret is required. Logs
never contain the URL. `-exec` is refused unless `-allow-exec` is given: a web-reachable service running commands
should be a conscious choice. Read-only API tokens let Home Assistant, n8n and scripts pull
`/api/stream` or `/api/events` instead of being pushed to.

## Files in `-data` (mode 0700, files 0600)

`state.json` (users, hashed secrets, devices, invites, tokens, rules, actions; plain JSON, not SQLite), `events.jsonl` (history,
rotated at 20 MB), `stats.json` (counts per hour, 31 days), `photos/` (alert photos),
`audit.log` (logins, enrollments, revocations, changes: time, actor, address, action, target), `autocert/`.

## Unattended cameras

- **The phone comes back by itself.** A camera that was on starts again after a reload or a restart of the browser
  (unless the browser refuses camera access). **Stop camera** on the phone turns that off.
- **A frozen or lost picture** is noticed after 8 s; the phone reopens the camera, waiting longer between tries.
- **Heartbeat.** Every 10 s the phone sends `health: {beat, battery, charging}` (battery where the browser says:
  Chrome on Android, not iPhone).
- **Alerts.** A camera that has watched before and then is offline, stopped, failing or silent for `-alert-after`
  (default 1 minute) raises `camera_lost` with the reason in `detail`; `camera_back` follows when it watches again.
  Both are in the history and the live feed and go to `-webhook` (whatever `-only` says), not to `-exec`, and to
  the devices with notifications on.
- **Low battery.** A phone at 20% or less that is not charging raises `battery_low` (`detail` is the level), once until
  it has charged again. Only phones whose browser reports the battery.
- **Pausing.** While an owner has paused a camera's alerts (`paused_until` in `/api/devices`), neither is raised; a
  camera still not watching when the pause ends raises `camera_lost` then.
- **Install.** The camera page has a web app manifest, so Android can add it to the home screen. An installed app may
  not share the browser's storage (iPhone): it then asks you to paste a phone link.
- Keep the phone on a charger with the page in front: browsers stop the camera in the background.

## Alerts

A rule says: **when** this camera (or any) sees a thing, **then** do this. Things are `person`, `car`, `dog`, `cat`,
`bicycle`, `bird`, `motion`, and the areas and lines drawn on a phone (`area:NAME`, `line:NAME`). The model knows no
"parcel". The camera is told to look for whatever its rules need; nobody has to set that up twice.

- **Then:** tell me (a notification), add a photo, beep on the camera phone, say a sentence on it, call an action.
- **When and how often:** optional hours (in the zone of whoever made the rule, over midnight is fine), at most once
  every N minutes per camera (default 5), and by default only while **Away**. **Home** quiets those rules for all
  cameras; a camera that stops watching is reported either way. Pausing a camera quiets its rules too.
- **Actions** are addresses camhub posts `{type:"alert", camera, thing, text, time}` to (a Home Assistant webhook,
  for one). Because the server does the calling, only `https` to public internet addresses is allowed, checked again
  when connecting, without redirects or a proxy. `-actions-allow-private` (`CAMHUB_ACTIONS_ALLOW_PRIVATE=1`) lifts
  that for a camhub that sits at home next to what it calls. The address is never logged or shown again.
- **Photos** are the one case where a picture leaves a camera phone, and only for rules with **Add a photo**. The
  phone says on screen that it does this and when it just did. One JPEG of at most 640 pixels, accepted only in answer
  to the server's request, kept 7 days (at most 200), visible to logged-in people, deletable in Settings.
- **That was wrong** (in History) raises how sure that camera must be about that thing, up to five steps; the camera's
  screen has **Back to normal**.
- **Daily summary:** one notification at the chosen time with the day's counts. Someone moving in and out of view
  within a minute counts once.

## Notifications

A person turns them on per device: the Cameras screen offers it once, and Settings always has it (**Turn on
notifications**). The device is then told when a camera stops watching, when it watches again, when a camera
phone's battery is running out, when an alert rule says so, and the daily summary. A photo shows in the notification
where the browser supports it (not on iPhone). No account or app besides the browser.

- **Android**, and desktop browsers: tap the button and allow. **iPhone / iPad** (16.4 or later): first add the
  dashboard to the Home Screen (Share, Add to Home Screen), open it from there, log in, then tap the button.
- These are Web Push messages (RFC 8030, 8291, 8292). They pass through the browser maker's push service (Google,
  Apple, Mozilla, Microsoft), encrypted so that only your browser can read them. camhub posts only to those
  services; add another with `-push-host HOST`.
- **Send a test** checks the whole path. **Turn off** and logging out stop them; removing a person does too.
  A subscription the push service reports as gone is forgotten.
- The server's push key is made once and kept in `state.json`; keep that file when moving the server.

API: `GET /api/push` (the key), `POST /api/push/subscribe`, `/unsubscribe`, `/test` (the logged-in person's own).

## Dashboard addresses

Four places: **Cameras**, **Alerts**, **History**, **Settings**. Each screen has its own address, so it can be bookmarked,
shared, reloaded and reached with back and forward: `/cameras`, `/cameras/add`, `/cameras/{id}`, `/events` (History,
`?camera=NAME` for one), `/alerts`, `/alerts/new`, `/alerts/{id}`, `/settings`, `/actions`, `/people`, `/tokens`, `/activity` (`/` is the cameras). Without a login the address is kept
and the view opens after signing in; an owner-only address shows a viewer the cameras.

## Behind your own nginx (or another reverse proxy)

If ports 80 and 443 already belong to a proxy, run camhub on localhost and let the proxy do the HTTPS:

```bash
camhub serve -domain cams.example.org -listen 127.0.0.1:8480 -data /var/lib/camhub
```

`deploy/nginx.conf` is the matching nginx site (WebSocket upgrade, no buffering of the live feed, timeouts longer
than camhub's pings, `X-Forwarded-For $remote_addr`). Everything else is as above: the people still see an https
site, cookies are `__Host-` and `Secure`, links name the https domain, and the Host check, HSTS and CSP apply.
`-trusted-proxy` (default `127.0.0.1,::1`) lists the proxy addresses whose `X-Forwarded-For` is believed; the
nearest entry the proxy did not vouch for is taken as the visitor, so a visitor cannot choose their own address.
`e2e/nginx-check.sh` runs this setup against a real nginx.

## Deploying

Docker (non-root, read-only filesystem): see `deploy/`. systemd: `deploy/camhub.service` (dynamic user,
`ProtectSystem=strict`, only the capability to bind ports 80 and 443). Update: replace the binary,
restart; sessions and devices survive.
