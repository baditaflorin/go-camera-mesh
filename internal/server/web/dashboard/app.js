// camhub dashboard. No framework and no inline code: everything that comes from the server is put on
// the page with textContent, never as HTML.
"use strict";

const app = document.getElementById("app");
let me = null;
let stream = null;
let shown = 0; // counts the views drawn: a slow load must not touch a view the person has left

// Every view has its own address, so it can be bookmarked, shared, reloaded and reached with back and
// forward. The server serves this page at each of these paths (dashViews in static.go).
const VIEWS = [
  { path: "/cameras", label: "Cameras", load: cameras },
  { path: "/events", label: "Events", load: events },
  { path: "/people", label: "People", load: people, owner: true },
  { path: "/tokens", label: "API tokens", load: tokens, owner: true },
  { path: "/activity", label: "Activity log", load: audit, owner: true },
];

function el(tag, attrs, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v == null) continue;
    if (k === "class") n.className = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat(Infinity)) n.append(k instanceof Node ? k : document.createTextNode(String(k)));
  return n;
}

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: { "X-CamHub": "1", ...(body ? { "Content-Type": "application/json" } : {}) },
    body: body ? JSON.stringify(body) : undefined,
    credentials: "same-origin",
  });
  if (res.headers.get("Content-Type") === "image/png") return res.blob();
  let data = {};
  try { data = await res.json(); } catch { /* no body */ }
  if (!res.ok) {
    const e = new Error(data.error || `error ${res.status}`);
    e.status = res.status;
    throw e;
  }
  return data;
}

const clock = (ms) => new Date(ms).toLocaleTimeString([], { hour12: false });
const when = (iso) => new Date(iso).toLocaleString([], { hour12: false });

function render(...nodes) {
  shown++;
  if (stream) { stream.close(); stream = null; }
  app.replaceChildren(...nodes);
}

// ---- first screens ----

function form(title, fields, submitLabel, onSubmit, note) {
  const err = el("p", { class: "err", role: "alert" });
  const inputs = fields.map((f) => el("input", { id: f.id, type: f.type || "text", autocomplete: f.autocomplete, required: true, minlength: f.min, maxlength: f.max }));
  const f = el("form", { class: "card", onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    try { await onSubmit(Object.fromEntries(fields.map((x, i) => [x.id, inputs[i].value]))); }
    catch (x) { err.textContent = x.message; }
  } },
    el("h1", {}, title),
    note ? el("p", { class: "muted" }, note) : "",
    fields.map((x, i) => [el("label", { for: x.id }, x.label), inputs[i]]),
    err,
    el("div", { class: "row" }, el("button", { class: "primary", type: "submit" }, submitLabel)));
  return f;
}

function loginScreen() {
  render(form("camhub", [
    { id: "name", label: "Name", autocomplete: "username" },
    { id: "password", label: "Password", type: "password", autocomplete: "current-password" },
  ], "Log in", async (v) => {
    me = await api("POST", "/api/login", { name: v.name, password: v.password });
    main();
  }));
}

function joinScreen(kind) {
  const token = location.hash.slice(1);
  history.replaceState(null, "", location.pathname); // the token must not stay in the address bar
  const first = kind === "setup";
  if (!token) {
    render(el("div", { class: "card" }, el("h1", {}, "camhub"), el("p", {}, "This link is missing its key. Open the full link again.")));
    return;
  }
  render(form(first ? "Set up camhub" : "Join camhub", [
    { id: "name", label: first ? "Your name" : "Choose a name", autocomplete: "username", min: 3, max: 32 },
    { id: "password", label: "Password (at least 12 characters)", type: "password", autocomplete: "new-password", min: 12, max: 128 },
  ], first ? "Create the owner account" : "Create my account", async (v) => {
    me = await api("POST", first ? "/api/setup" : "/api/join", { token, name: v.name, password: v.password });
    history.replaceState(null, "", "/cameras");
    main();
  }, first ? "You are the owner: you can add phones and people." : "You were invited to look at the cameras."));
}

// ---- notifications on this device ----

const pushSupported = () => "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
const keyBytes = (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

async function pushSubscription() {
  if (!pushSupported()) return null;
  const reg = await navigator.serviceWorker.getRegistration("/");
  return reg ? reg.pushManager.getSubscription() : null;
}

function tellServer(sub) {
  const { endpoint, keys } = sub.toJSON();
  return api("POST", "/api/push/subscribe", { endpoint, keys });
}

async function turnOnPush() {
  // ask first: browsers allow the question only right after a tap
  if ((await Notification.requestPermission()) !== "granted") return;
  await navigator.serviceWorker.register("/sw.js");
  const reg = await navigator.serviceWorker.ready;
  const old = await reg.pushManager.getSubscription();
  if (old) await old.unsubscribe(); // it may belong to a key this server no longer has
  const { key } = await api("GET", "/api/push");
  await tellServer(await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(key) }));
}

async function turnOffPush() {
  const sub = await pushSubscription();
  if (!sub) return;
  await api("POST", "/api/push/unsubscribe", { endpoint: sub.endpoint });
  await sub.unsubscribe();
}

function notifyCard() {
  const text = el("p", {});
  const buttons = el("div", { class: "row" });
  const note = el("p", { class: "muted", role: "status" });
  const err = el("p", { class: "err", role: "alert" });
  const card = el("div", { class: "card" }, el("h2", {}, "Notifications on this device"), text, buttons, note, err);
  const button = (label, action, done) => el("button", { onclick: async (e) => {
    e.target.disabled = true;
    note.textContent = err.textContent = "";
    try {
      await action();
      await draw();
      if (done) note.textContent = done;
    } catch (x) {
      err.textContent = x.message;
    }
    e.target.disabled = false;
  } }, label);
  const say = (line, ...actions) => { text.textContent = line; buttons.replaceChildren(...actions); };
  const draw = async () => {
    if (!pushSupported()) {
      const apple = /iPhone|iPad|iPod/.test(navigator.userAgent);
      return say(apple
        ? "To get notifications on an iPhone or iPad, add this page to the Home Screen (Share, then Add to Home Screen), open it from there and log in."
        : "This browser cannot show notifications.");
    }
    if (Notification.permission === "denied") return say("Notifications are blocked for this site. Allow them in the browser's site settings, then reload.");
    const sub = Notification.permission === "granted" ? await pushSubscription() : null;
    if (!sub) return say("This device is not told when a camera stops watching.", button("Notify this device", turnOnPush));
    await tellServer(sub); // in case the server forgot it
    say("This device is told when a camera stops watching.",
      button("Send a test", () => api("POST", "/api/push/test", { endpoint: sub.endpoint }), "Test sent. It should appear within a few seconds."),
      button("Turn off", turnOffPush));
  };
  draw().catch((x) => { err.textContent = x.message; });
  return card;
}

// ---- main ----

function header() {
  return el("div", { class: "bar" },
    el("h1", {}, "camhub"),
    el("div", { class: "row" }, el("span", { class: "muted" }, `${me.name} · ${me.role}`),
      el("button", { onclick: async () => {
        try { await turnOffPush(); } catch { /* the server drops a dead address by itself */ }
        try { await api("POST", "/api/logout"); } catch { /* already gone */ }
        me = null;
        loginScreen();
      } }, "Log out")));
}

// The view named by the address; "/" and views this person may not open show the cameras.
function currentView() {
  const allowed = (v) => !v.owner || me.role === "owner";
  const v = VIEWS.find((x) => x.path === location.pathname && allowed(x));
  if (v) return v;
  history.replaceState(null, "", VIEWS[0].path);
  return VIEWS[0];
}

function tabsBar(view) {
  return el("nav", { class: "tabs", role: "tablist" }, VIEWS.filter((v) => !v.owner || me.role === "owner").map((v) =>
    el("a", { role: "tab", class: "btn", href: v.path, "aria-selected": String(v === view), onclick: (e) => {
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return; // open in a new tab
      e.preventDefault();
      if (location.pathname !== v.path) history.pushState(null, "", v.path);
      main();
    } }, v.label)));
}

async function main() {
  const view = currentView();
  document.title = `${view.label} · camhub`;
  const body = el("div", {});
  render(el("div", {}, header(), tabsBar(view), body));
  const mine = shown;
  try {
    await view.load(body, () => mine === shown);
  } catch (e) {
    if (mine !== shown) return;
    if (e.status === 401) { me = null; loginScreen(); return; }
    body.replaceChildren(el("p", { class: "err" }, e.message));
  }
}

window.addEventListener("popstate", () => { if (me) main(); });

const STREAM_TYPES = ["event", "device_online", "device_offline", "device_status", "camera_lost", "camera_back"];

const PRESETS = {
  presence: ["Person present or not", [{ id: "presence", type: "person_presence" }]],
  count: ["Count the people", [{ id: "count", type: "person_count" }]],
  motion: ["Motion", [{ id: "motion", type: "motion" }]],
  both: ["Person and motion", [{ id: "presence", type: "person_presence" }, { id: "motion", type: "motion" }]],
};

// The state of one camera in words: colour is never the only sign.
function watchLine(d) {
  if (d.watching) return "Watching";
  if (!d.watched) return `Not watching yet: ${d.reason}`;
  return d.blind_since ? `Not watching since ${clock(d.blind_since)}: ${d.reason}` : `Not watching: ${d.reason}`;
}

function seenLine(d) {
  const bits = [];
  for (const c of d.checks) {
    const s = d.watching && d.state && d.state[c.id];
    if (!s) continue;
    if (s.count !== undefined && c.type === "person_count") bits.push(`${s.count} people`);
    else if (s.present !== undefined) bits.push(`${c.type.replace("_", " ")}: ${s.present ? "yes" : "no"}`);
  }
  return bits.join(" · ");
}

function batteryLine(d) {
  if (d.battery === undefined) return "";
  return `Battery ${d.battery}%, ${d.charging ? "charging" : "not charging"}`;
}

// The first sentence on the page says whether anything needs doing.
function summary(devices) {
  const bad = devices.filter((d) => !d.watching).length;
  if (bad === 0) return devices.length === 1 ? "The camera is watching." : `All ${devices.length} cameras are watching.`;
  if (devices.length === 1) return "The camera is not watching.";
  return `${bad} of ${devices.length} cameras ${bad === 1 ? "is" : "are"} not watching.`;
}

async function cameras(body, current) {
  const owner = me.role === "owner";
  const box = el("div", {});
  const state = el("p", { class: "state", role: "status" });
  const notify = el("div", {});
  let drawn = null; // redraw only on news, so a button being used does not lose its focus
  const load = async () => {
    const { devices } = await api("GET", "/api/devices");
    const news = JSON.stringify(devices.map((d) => ({ ...d, last_seen: 0 })));
    if (news === drawn) return;
    drawn = news;
    devices.sort((a, b) => Number(a.watching) - Number(b.watching)); // what needs a look comes first
    const cards = devices.map((d) => el("div", { class: "card", "data-camera": d.name },
      el("div", { class: "row between" },
        el("div", { class: "row" }, el("span", { class: d.watching ? "dot on" : d.watched ? "dot bad" : "dot", "aria-hidden": "true" }), el("strong", {}, d.name)),
        owner ? el("button", { class: "danger", onclick: async () => {
          if (!confirm(`Remove ${d.name}? It will be disconnected and must be set up again.`)) return;
          await api("DELETE", `/api/devices/${encodeURIComponent(d.id)}`);
          load();
        } }, "Remove") : ""),
      el("p", {}, watchLine(d)),
      seenLine(d) ? el("p", { class: "muted" }, seenLine(d)) : "",
      el("p", { class: "muted" }, ["Watching for: " + (d.checks.map((c) => c.type.replace("_", " ")).join(", ") || "nothing"), batteryLine(d)].filter(Boolean).join(" · "))));
    state.textContent = devices.length ? summary(devices) : owner ? "No phone yet. Add one below." : "No cameras yet.";
    if (devices.length && !notify.firstChild) notify.append(notifyCard()); // nothing to be told about before that
    box.replaceChildren(...cards);
  };
  await load();
  if (!current()) return;
  body.append(el("h2", {}, "Cameras"), state, box, notify);
  if (owner) body.append(addPhone());
  // keep the list current: any event or device change refreshes it, and a timer catches the quiet ones
  stream = new EventSource("/api/stream");
  let t = null;
  const refresh = () => { clearTimeout(t); t = setTimeout(() => { load().catch(() => {}); }, 800); };
  for (const type of STREAM_TYPES) stream.addEventListener(type, refresh);
  const every = setInterval(() => {
    if (!current()) return clearInterval(every);
    load().catch(() => {});
  }, 10000);
}

function addPhone() {
  const out = el("div", {});
  const name = el("input", { id: "pname", maxlength: 32, required: true, placeholder: "kitchen" });
  const preset = el("select", { id: "ppreset" }, Object.entries(PRESETS).map(([k, v]) => el("option", { value: k }, v[0])));
  const err = el("p", { class: "err", role: "alert" });
  return el("form", { class: "card", onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    out.replaceChildren();
    try {
      const r = await api("POST", "/api/device-invites", { name: name.value.trim(), checks: PRESETS[preset.value][1] });
      const png = await api("POST", "/api/qr", { text: r.link });
      out.append(
        el("p", {}, "Open this link on the phone (or scan the code). It works once and expires at ", when(r.expires), "."),
        el("img", { class: "qr", alt: "QR code for the phone link", src: URL.createObjectURL(png) }),
        el("div", { class: "link" }, r.link),
        el("button", { type: "button", onclick: () => navigator.clipboard && navigator.clipboard.writeText(r.link) }, "Copy link"));
    } catch (x) { err.textContent = x.message; }
  } },
    el("h2", {}, "Add a phone"),
    el("label", { for: "pname" }, "Name (letters, digits, space, - and _)"), name,
    el("label", { for: "ppreset" }, "What should it watch for?"), preset,
    err, el("div", { class: "row" }, el("button", { class: "primary", type: "submit" }, "Make a link")), out);
}

async function events(body, current) {
  const { events: past } = await api("GET", "/api/events?limit=100");
  if (!current()) return;
  const list = el("ul", { class: "list", "aria-live": "polite" });
  const none = el("p", { class: "muted" }, "Nothing has happened yet.");
  const add = (e, top) => {
    none.remove();
    let text = e.type.replace("_", " ");
    if (e.type === "event" && e.event) text = `${e.event.type} ${e.event.state}${e.label ? ` (${e.label})` : ""}`;
    else if (e.type === "camera_lost") text = `stopped watching: ${e.detail}`;
    else if (e.type === "camera_back") text = "watching again";
    const li = el("li", {}, el("span", {}, `${clock(e.t)} · ${e.device}`), el("strong", {}, text));
    top ? list.prepend(li) : list.append(li);
  };
  body.append(el("h2", {}, "Events"), el("div", { class: "card" }, none, list));
  (past || []).slice().reverse().forEach((e) => add(e, false));
  stream = new EventSource("/api/stream");
  for (const type of STREAM_TYPES) {
    stream.addEventListener(type, (m) => { try { add(JSON.parse(m.data), true); } catch { /* skip */ } });
  }
}

async function people(body) {
  const { users } = await api("GET", "/api/users");
  const out = el("div", {});
  const role = el("select", { id: "role" }, el("option", { value: "viewer" }, "Viewer: can look, cannot change"), el("option", { value: "owner" }, "Owner: can change everything"));
  const err = el("p", { class: "err", role: "alert" });
  body.append(el("h2", {}, "People"), el("div", { class: "card" }, el("ul", { class: "list" }, users.map((u) => el("li", {},
    el("span", {}, u.name, " ", el("span", { class: "pill" }, u.role), u.disabled ? el("span", { class: "pill" }, "disabled") : ""),
    el("span", { class: "row" },
      el("button", { onclick: async () => { try { await api("PATCH", `/api/users/${u.id}`, { disabled: !u.disabled }); main(); } catch (x) { alert(x.message); } } }, u.disabled ? "Enable" : "Disable"),
      el("button", { class: "danger", onclick: async () => { if (!confirm(`Delete ${u.name}?`)) return; try { await api("DELETE", `/api/users/${u.id}`); main(); } catch (x) { alert(x.message); } } }, "Delete")))))),
  el("form", { class: "card", onsubmit: async (e) => {
    e.preventDefault(); err.textContent = ""; out.replaceChildren();
    try {
      const r = await api("POST", "/api/user-invites", { role: role.value });
      out.append(el("p", {}, "Send this link to the person. It works once and expires at ", when(r.expires), "."), el("div", { class: "link" }, r.link));
    } catch (x) { err.textContent = x.message; }
  } }, el("h2", {}, "Invite a person"), el("label", { for: "role" }, "Role"), role, err,
  el("div", { class: "row" }, el("button", { class: "primary", type: "submit" }, "Make a link")), out));
}

async function tokens(body) {
  const { tokens: list } = await api("GET", "/api/tokens");
  const out = el("div", {});
  const name = el("input", { id: "tname", maxlength: 40, required: true, placeholder: "home assistant" });
  const err = el("p", { class: "err", role: "alert" });
  body.append(el("h2", {}, "API tokens"),
    el("p", { class: "muted" }, "Read-only keys for other programs (Authorization: Bearer …) to read /api/devices, /api/events and /api/stream."),
    el("div", { class: "card" }, el("ul", { class: "list" }, list.length ? list.map((t) => el("li", {},
      el("span", {}, t.name, " ", el("span", { class: "muted" }, "made ", when(t.created))),
      el("button", { class: "danger", onclick: async () => { if (!confirm(`Delete token ${t.name}?`)) return; await api("DELETE", `/api/tokens/${t.id}`); main(); } }, "Delete"))) : [el("li", {}, "None yet")])),
    el("form", { class: "card", onsubmit: async (e) => {
      e.preventDefault(); err.textContent = ""; out.replaceChildren();
      try {
        const r = await api("POST", "/api/tokens", { name: name.value.trim() });
        out.append(el("p", {}, "Copy it now: it is shown only once."), el("div", { class: "link" }, r.token));
      } catch (x) { err.textContent = x.message; }
    } }, el("h2", {}, "New token"), el("label", { for: "tname" }, "Name"), name, err,
    el("div", { class: "row" }, el("button", { class: "primary", type: "submit" }, "Create")), out));
}

async function audit(body) {
  const { audit: rec } = await api("GET", "/api/audit?limit=200");
  body.append(el("h2", {}, "Activity log"), el("div", { class: "card" }, el("ul", { class: "list" }, rec.slice().reverse().map((r) =>
    el("li", {}, el("span", {}, when(r.t), " · ", r.actor), el("span", { class: "muted" }, r.action, r.target ? ` · ${r.target}` : "", ` · ${r.addr}`))))));
}

// ---- start ----

(async function start() {
  const path = location.pathname;
  if (path === "/setup" || path === "/join") return joinScreen(path === "/setup" ? "setup" : "user");
  try {
    me = await api("GET", "/api/me");
    main();
  } catch (e) {
    if (e.status !== 401) { render(el("p", { class: "err" }, e.message)); return; }
    let setup = false;
    try { setup = (await api("GET", "/api/hello")).setup; } catch { /* ignore */ }
    if (setup) render(el("div", { class: "card" }, el("h1", {}, "camhub"), el("p", {}, "This camhub is not set up yet. Open the setup link printed in the server's log.")));
    else loginScreen();
  }
})();
