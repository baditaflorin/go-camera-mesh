// camhub dashboard. No framework and no inline code: everything that comes from the server is put on
// the page with textContent, never as HTML.
//
// The design rules it follows: say first whether anything needs doing; one obvious button per screen;
// plain words; details behind one tap; colour is never the only sign.
"use strict";

const app = document.getElementById("app");
let me = null;
let stream = null;
let timers = [];
let shown = 0; // counts the views drawn: a slow load must not touch a view the person has left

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

// ---- icons ----

const ICONS = {
  ok: "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20Zm-1.2 14.4-4.3-4.3 1.7-1.7 2.6 2.6 5-5 1.7 1.7-6.7 6.7Z",
  bad: "M12 2.5 1 21.5h22L12 2.5Zm-1.2 7h2.4v5.6h-2.4V9.5Zm1.2 9.7a1.5 1.5 0 1 1 0-3 1.5 1.5 0 0 1 0 3Z",
  wait: "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20Zm0 2.4a7.6 7.6 0 1 1 0 15.2 7.6 7.6 0 0 1 0-15.2ZM10.9 7v6l4.6 2.7 1.1-1.9-3.5-2V7h-2.2Z",
  paused: "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20Zm-4 6h2.8v8H8V8Zm5.2 0H16v8h-2.8V8Z",
  camera: "M9 4 7.2 6H4a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-3.2L15 4H9Zm3 5a4 4 0 1 1 0 8 4 4 0 0 1 0-8Z",
  history: "M4 5h16v2.4H4V5Zm0 5.8h16v2.4H4v-2.4Zm0 5.8h10V19H4v-2.4Z",
  alerts: "M12 2a1.6 1.6 0 0 1 1.6 1.6v.7A6.5 6.5 0 0 1 18.5 10.6v4.1l1.9 2.9v1.2H3.6v-1.2l1.9-2.9v-4.1a6.5 6.5 0 0 1 4.900000000000001-6.3v-.7A1.6 1.6 0 0 1 12 2Zm-2.4 18h4.8a2.4 2.4 0 0 1-4.8 0Z",
  settings: "M3 6h9.2a3 3 0 0 1 5.6 0H21v2.2h-3.2a3 3 0 0 1-5.6 0H3V6Zm0 9.8h3.2a3 3 0 0 1 5.6 0H21V18h-9.2a3 3 0 0 1-5.6 0H3v-2.2Z",
  chevron: "m9 5 7 7-7 7-1.7-1.7 5.3-5.3-5.3-5.3L9 5Z",
  plus: "M10.8 4h2.4v6.8H20v2.4h-6.8V20h-2.4v-6.8H4v-2.4h6.8V4Z",
};

function icon(name, cls) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("class", `icon ${cls || ""}`);
  svg.setAttribute("aria-hidden", "true");
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", ICONS[name]);
  path.setAttribute("fill", "currentColor");
  svg.append(path);
  return svg;
}

// ---- server ----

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

const capital = (s) => (s ? s[0].toUpperCase() + s.slice(1) : "");
const clock = (ms) => new Date(ms).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
const when = (iso) => new Date(iso).toLocaleString([], { hour12: false });

function ago(ms) {
  const min = Math.floor((Date.now() - ms) / 60000);
  if (min < 1) return "just now";
  if (min < 60) return `${min} min ago`;
  return Date.now() - ms < 20 * 3600e3 ? `at ${clock(ms)}` : `on ${new Date(ms).toLocaleDateString()}`;
}

function render(...nodes) {
  shown++;
  if (stream) { stream.close(); stream = null; }
  timers.forEach(clearInterval);
  timers = [];
  app.replaceChildren(...nodes);
}

function go(path) {
  if (location.pathname + location.search !== path) history.pushState(null, "", path);
  main();
  window.scrollTo(0, 0);
}

// A link that changes the view without reloading; it still opens in a new tab when asked to.
function link(path, attrs, ...kids) {
  return el("a", { ...attrs, href: path, onclick: (e) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    go(path);
  } }, ...kids);
}

// A button that does one thing, is busy while it does it, and says what went wrong under it.
function action(label, run, attrs, err) {
  return el("button", { type: "button", ...attrs, onclick: async (e) => {
    const b = e.currentTarget;
    b.disabled = true;
    if (err) err.textContent = "";
    try { await run(); } catch (x) { if (err) err.textContent = capital(x.message); else alert(x.message); }
    b.disabled = false;
  } }, label);
}

const errorLine = () => el("p", { class: "err", role: "alert" });

// ---- what a camera says, in plain words ----

const REASONS = {
  "the phone is offline": ["The phone is offline", "Open camhub on that phone. Check it has power and Wi-Fi."],
  "the phone stopped answering": ["The phone stopped answering", "Wake that phone and check its Wi-Fi."],
  "the camera is stopped": ["The camera is stopped", "Tap “Start camera” on that phone."],
  "the camera is starting": ["The camera is starting", "Give it a few seconds."],
  "the phone refused camera access": ["The camera is blocked", "On that phone, allow the camera for this page, then reload it."],
  "no camera was found": ["No camera was found", "Close other camera apps on that phone, then tap “Try again” there."],
};

const paused = (d) => !!d.paused_until && d.paused_until > Date.now();
const lowBattery = (d) => d.battery !== undefined && d.battery <= 20 && d.charging === false;

// kind picks the icon; title says the state; line says what to do or what the camera sees.
function status(d) {
  if (d.watching) {
    if (lowBattery(d)) return { kind: "bad", title: "Watching, but the battery is low", line: `${d.battery}% left. Plug the phone into its charger.` };
    return { kind: "ok", title: "Watching", line: seen(d) };
  }
  const [why, fix] = REASONS[d.reason] || [capital(d.reason), "Reload the page on that phone."];
  if (!d.watched) {
    return { kind: "wait", title: "Not set up yet", line: d.online ? fix : "Open its link on the phone and tap “Start camera”." };
  }
  const since = d.blind_since ? ` since ${clock(d.blind_since)}` : "";
  if (paused(d)) return { kind: "paused", title: `Not watching${since}`, line: `${why}. Alerts are paused until ${clock(d.paused_until)}.` };
  return { kind: "bad", title: `Not watching${since}`, line: `${why}. ${fix}` };
}

function seen(d) {
  const bits = [];
  for (const c of d.checks) {
    const s = d.state && d.state[c.id];
    if (!s) continue;
    const name = (c.params && (c.params.name || c.params.label)) || c.id;
    if (c.type === "person_count" && s.count !== undefined) bits.push(s.count === 0 ? "Nobody there" : s.count === 1 ? "1 person there" : `${s.count} people there`);
    else if (c.type === "person_presence" && s.present !== undefined) bits.push(s.present ? "Someone is there" : "Nobody there");
    else if (c.type === "motion" && s.present !== undefined) bits.push(s.present ? "Something is moving" : "Nothing moving");
    else if (c.type === "zone" && s.present !== undefined) bits.push(s.present ? `Someone in ${name}` : `${capital(name)} is empty`);
    else if (c.type === "lights" && s.on !== undefined) bits.push(s.on ? "Lights on" : "Lights off");
    else if (c.type === "line_crossing" && s.in !== undefined) bits.push(`${s.in} in, ${s.out} out`);
    else if (c.type === "object" && s.present !== undefined) bits.push(s.present ? `Sees a ${name}` : `No ${name}`);
  }
  return bits.join(" · ") || "Looking";
}

function looksFor(c) {
  const name = (c.params && (c.params.name || c.params.label)) || c.id;
  switch (c.type) {
    case "person_presence": return "A person";
    case "person_count": return "How many people";
    case "motion": return "Movement";
    case "lights": return "Lights on or off";
    case "zone": return `An area: ${name}`;
    case "line_crossing": return `A doorway line: ${name}`;
    case "object": return `A ${name}`;
    default: return c.type.replace(/_/g, " ");
  }
}

// What the owner can ask a camera to watch for.
const WATCH = [
  { key: "person", title: "People", checks: { id: "presence", type: "person_presence" } },
  { key: "count", title: "How many people", checks: { id: "count", type: "person_count" } },
  { key: "car", title: "Cars", checks: { id: "car", type: "object", params: { label: "car" } } },
  { key: "dog", title: "Dogs", checks: { id: "dog", type: "object", params: { label: "dog" } } },
  { key: "cat", title: "Cats", checks: { id: "cat", type: "object", params: { label: "cat" } } },
  { key: "bicycle", title: "Bicycles", checks: { id: "bicycle", type: "object", params: { label: "bicycle" } } },
  { key: "bird", title: "Birds", checks: { id: "bird", type: "object", params: { label: "bird" } } },
  { key: "motion", title: "Any movement", checks: { id: "motion", type: "motion" } },
];

const watchKey = (c) => (c.type === "person_presence" ? "person" : c.type === "person_count" ? "count"
  : c.type === "motion" ? "motion" : c.type === "object" ? c.params && c.params.label : "");

// Tick boxes for what to watch. A check made elsewhere (a phone, the API) is kept as it is.
function watching(chosen) {
  const now = chosen.length ? chosen : [WATCH[0].checks];
  const inputs = [];
  const node = el("div", { class: "ticks" }, WATCH.map((w) => {
    const input = el("input", { type: "checkbox", value: w.key, checked: now.some((c) => watchKey(c) === w.key) });
    inputs.push([w, input]);
    return el("label", { class: "choice" }, input, el("strong", {}, w.title));
  }));
  const value = () => inputs.filter(([, i]) => i.checked).map(([w]) => now.find((c) => watchKey(c) === w.key) || w.checks)
    .concat(now.filter((c) => !WATCH.some((w) => w.key === watchKey(c))));
  return { node, value, none: () => !inputs.some(([, i]) => i.checked) };
}

// ---- first screens ----

function form(title, lead, fields, submitLabel, onSubmit) {
  const err = errorLine();
  const inputs = fields.map((f) => el("input", { id: f.id, type: f.type || "text", autocomplete: f.autocomplete, required: true, minlength: f.min, maxlength: f.max, autocapitalize: "off", spellcheck: "false" }));
  const secret = inputs.filter((i) => i.type === "password");
  const show = el("input", { type: "checkbox", onchange: (e) => secret.forEach((i) => { i.type = e.target.checked ? "text" : "password"; }) });
  return el("form", { class: "card welcome", onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    try { await onSubmit(Object.fromEntries(fields.map((x, i) => [x.id, inputs[i].value]))); }
    catch (x) { err.textContent = capital(x.message); }
  } },
    el("h1", {}, title),
    el("p", { class: "muted" }, lead),
    fields.map((x, i) => [el("label", { for: x.id }, x.label), inputs[i], x.hint ? el("p", { class: "hint" }, x.hint) : ""]),
    secret.length ? el("label", { class: "inline" }, show, "Show password") : "",
    err,
    el("button", { class: "primary wide", type: "submit" }, submitLabel));
}

const message = (title, text) => el("div", { class: "card welcome" }, el("h1", {}, title), el("p", {}, text));

function loginScreen() {
  render(form("camhub", "Log in to see your cameras.", [
    { id: "name", label: "Name", autocomplete: "username" },
    { id: "password", label: "Password", type: "password", autocomplete: "current-password" },
  ], "Log in", async (v) => {
    me = await api("POST", "/api/login", { name: v.name.trim(), password: v.password });
    main();
  }));
}

function joinScreen(kind) {
  const token = location.hash.slice(1);
  history.replaceState(null, "", location.pathname); // the token must not stay in the address bar
  const first = kind === "setup";
  if (!token) {
    render(message("camhub", "This link is missing its key. Open the full link again."));
    return;
  }
  render(form(first ? "Set up camhub" : "Join camhub", first ? "You are the owner: you can add cameras and people." : "You were invited to see the cameras.", [
    { id: "name", label: first ? "Your name" : "Choose a name", autocomplete: "username", min: 3, max: 32, hint: "3 characters or more, no spaces." },
    { id: "password", label: "Password", type: "password", autocomplete: "new-password", min: 12, max: 128, hint: "At least 12 characters. A short sentence works well." },
  ], first ? "Create the owner account" : "Create my account", async (v) => {
    me = await api("POST", first ? "/api/setup" : "/api/join", { token, name: v.name.trim(), password: v.password });
    history.replaceState(null, "", "/cameras");
    main();
  }));
}

// ---- notifications on this device ----

const pushSupported = () => "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
const keyBytes = (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
const appleTouch = () => /iPhone|iPad|iPod/.test(navigator.userAgent);
const LATER = "camhub-notify-later";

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

// On the cameras screen it is an offer that can be put off; in Settings it is always there.
function notifyCard(offer) {
  const card = el("div", { class: "card", hidden: true });
  const title = el("h2", {});
  const text = el("p", {});
  const buttons = el("div", { class: "row" });
  const note = el("p", { class: "muted", role: "status" });
  const err = errorLine();
  card.append(title, text, buttons, note, err);
  const button = (label, run, done, cls) => action(label, async () => {
    note.textContent = "";
    await run();
    await draw(true);
    if (done) note.textContent = done;
  }, { class: cls }, err);
  const later = () => el("button", { type: "button", onclick: () => { localStorage.setItem(LATER, "1"); card.hidden = true; } }, "Not now");
  const say = (heading, line, ...actions) => {
    title.textContent = heading;
    text.textContent = line;
    buttons.replaceChildren(...actions);
    buttons.hidden = !actions.length;
    card.hidden = false;
  };
  const name = "Notifications on this device";
  const draw = async (asked) => {
    const quiet = offer && !asked; // an offer is not repeated once it was put off or taken
    if (quiet && localStorage.getItem(LATER)) return;
    if (!pushSupported()) {
      if (appleTouch()) return say(offer ? "Get a message when a camera stops" : name, "On this iPhone or iPad: tap Share, then “Add to Home Screen”. Open camhub from that new icon and turn notifications on.", ...(offer ? [later()] : []));
      if (!offer) say(name, "This browser cannot show notifications.");
      return;
    }
    if (Notification.permission === "denied") {
      if (!offer) say(name, "Notifications are blocked for this site. Allow them in the browser's site settings, then reload.");
      return;
    }
    const sub = Notification.permission === "granted" ? await pushSubscription() : null;
    if (!sub) {
      return offer
        ? say("Get a message when a camera stops", "This device can tell you the moment a camera stops watching, or an alert fires.", button("Turn on notifications", turnOnPush, "", "primary"), later())
        : say(name, "This device is not told when a camera stops watching.", button("Turn on notifications", turnOnPush, "", "primary"));
    }
    await tellServer(sub); // in case the server forgot it
    if (quiet) return;
    say(name, "This device is told when a camera stops watching.",
      button("Send a test", () => api("POST", "/api/push/test", { endpoint: sub.endpoint }), "Test sent. It should appear within a few seconds."),
      button("Turn off", turnOffPush));
  };
  draw().catch((x) => say(name, "", el("p", { class: "err" }, x.message)));
  return card;
}

// ---- frame ----

const TABS = [
  { href: "/cameras", label: "Cameras", icon: "camera", match: /^\/cameras/ },
  { href: "/alerts", label: "Alerts", icon: "alerts", match: /^\/alerts/ },
  { href: "/events", label: "History", icon: "history", match: /^\/events/ },
  { href: "/settings", label: "Settings", icon: "settings", match: /^\/(settings|people|tokens|activity|actions)/ },
];

function tabsBar() {
  return el("nav", { class: "tabs", role: "tablist", "aria-label": "camhub" }, TABS.map((t) =>
    link(t.href, { role: "tab", "aria-selected": String(t.match.test(location.pathname)) }, icon(t.icon), el("span", {}, t.label))));
}

const heading = (title, back) => [
  back ? link(back[0], { class: "back" }, "‹ ", back[1]) : "",
  el("h1", {}, title),
];

function banner(kind, title, line) {
  return el("div", { class: `banner ${kind}` }, icon(kind), el("div", {}, el("strong", {}, title), line ? el("p", {}, line) : ""));
}

// ---- cameras ----

// The first thing on the screen says whether anything needs doing.
function summary(devices) {
  const bad = devices.filter((d) => !d.watching && !paused(d));
  const low = devices.filter((d) => d.watching && lowBattery(d));
  const rest = devices.filter((d) => !d.watching && paused(d));
  if (bad.length) {
    const title = devices.length === 1 ? "The camera is not watching." : `${bad.length} of ${devices.length} cameras ${bad.length === 1 ? "is" : "are"} not watching.`;
    return { kind: bad.some((d) => d.watched) ? "bad" : "wait", title, line: bad.length === 1 ? `Tap ${bad[0].name} to see what to do.` : "Tap one to see what to do." };
  }
  if (low.length) return { kind: "bad", title: low.length === 1 ? `${low[0].name} needs its charger.` : `${low.length} cameras need their chargers.`, line: "They are still watching." };
  if (rest.length) return { kind: "paused", title: rest.length === 1 ? `Alerts are paused for ${rest[0].name}.` : `Alerts are paused for ${rest.length} cameras.`, line: "" };
  return { kind: "ok", title: devices.length === 1 ? "The camera is watching." : `All ${devices.length} cameras are watching.`, line: "Nothing needs you." };
}

const rank = (d) => (d.watching ? (lowBattery(d) ? 1 : 3) : paused(d) ? 2 : 0); // what needs a look comes first

function cameraRow(d) {
  const s = status(d);
  const line = d.watching ? (lowBattery(d) ? `Battery ${d.battery}%: plug it in` : `Watching · ${s.line}`)
    : !d.watched ? "Not set up yet"
    : `Stopped${d.blind_since ? " " + ago(d.blind_since) : ""} · ${paused(d) ? "alerts paused" : (REASONS[d.reason] || [capital(d.reason)])[0]}`;
  return el("li", {}, link(`/cameras/${encodeURIComponent(d.id)}`, { class: "item", "data-camera": d.name },
    icon(s.kind, s.kind), el("span", { class: "grow" }, el("strong", {}, d.name), el("small", {}, line)), icon("chevron", "faint")));
}

// keep calls load on every change, and on a timer for the quiet ones.
function keep(current, load) {
  let t = null;
  const refresh = () => { clearTimeout(t); t = setTimeout(() => { if (current()) load().catch(() => {}); }, 600); };
  stream = new EventSource("/api/stream");
  for (const type of STREAM_TYPES) stream.addEventListener(type, refresh);
  timers.push(setInterval(() => load().catch(() => {}), 10000));
}

const devicesNow = async () => (await api("GET", "/api/devices")).devices;

async function cameras(body, current) {
  const owner = me.role === "owner";
  const state = el("div", { role: "status" });
  const list = el("ul", { class: "group" });
  const offer = el("div", {});
  const mode = el("div", {});
  const add = el("div", {});
  let drawn = null; // redraw only on news, so a row being used does not lose its focus
  const load = async () => {
    const devices = await devicesNow();
    devices.sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
    const sum = devices.length ? summary(devices) : null;
    const rows = devices.map(cameraRow);
    const set = await api("GET", "/api/settings");
    const { rules } = await api("GET", "/api/rules");
    const news = JSON.stringify([sum, rows.map((r) => r.textContent), set.home, rules.some((r) => !r.off)]);
    if (news === drawn) return;
    drawn = news;
    const focused = document.activeElement && document.activeElement.getAttribute("data-camera");
    list.replaceChildren(...rows);
    list.hidden = !rows.length;
    if (focused) for (const a of list.querySelectorAll("[data-camera]")) if (a.getAttribute("data-camera") === focused) a.focus();
    state.replaceChildren(sum ? banner(sum.kind, sum.title, sum.line)
      : el("div", { class: "empty" }, icon("camera", "big"),
        el("h2", {}, "No cameras yet"),
        el("p", {}, owner ? "Turn a spare phone or tablet into a camera. It takes about a minute." : "The owner has not added one yet.")));
    mode.replaceChildren(rules.some((r) => !r.off) ? modeSwitch(set.home, load) : "");
    add.replaceChildren(owner ? link("/cameras/add", { class: `btn wide ${devices.length ? "" : "primary"}` }, icon("plus"), "Add a camera") : "");
    if (devices.length && !offer.firstChild) offer.append(notifyCard(true)); // nothing to be told about before that
  };
  await load();
  if (!current()) return;
  body.append(...heading("Cameras"), state, mode, offer, list, add);
  keep(current, load);
}

// The code to scan, and what is happening on the other phone, live.
function pairing(current, invite, name, again) {
  const png = el("img", { class: "qr", alt: "QR code for the phone link" });
  api("POST", "/api/qr", { text: invite.link }).then((blob) => { png.src = URL.createObjectURL(blob); }).catch(() => {});
  const live = el("div", { role: "status" });
  let said = ""; // only a change is drawn, so a screen reader hears it once
  const say = (kind, title, line) => {
    if (title === said) return;
    said = title;
    live.replaceChildren(banner(kind, title, line));
  };
  say("wait", "Waiting for the phone…", "This screen changes by itself.");
  const copied = el("span", { class: "muted", role: "status" });
  const share = el("div", { class: "row" },
    navigator.share ? action("Send the link", () => navigator.share({ title: `camhub camera: ${name}`, url: invite.link }).catch(() => {}), {}) : "",
    navigator.clipboard ? action("Copy the link", async () => { await navigator.clipboard.writeText(invite.link); copied.textContent = "Copied"; }, {}) : "",
    copied);
  // a camera getting a new phone has watched before: wait until that is forgotten, or the old phone is gone
  let enrolled = !again;
  const look = async () => {
    const d = (await devicesNow()).find((x) => x.name.toLowerCase() === name.toLowerCase());
    if (!d) return;
    if (!enrolled && (!d.watched || !d.online)) enrolled = true;
    if (!enrolled || !d.online) return;
    if (d.watching) {
      say("ok", `${d.name} is watching.`, "You can leave that phone where it is, on its charger.");
      done.hidden = false;
      code.hidden = true;
    } else say("wait", "Phone connected.", "Now tap “Start camera” on it.");
  };
  const timer = setInterval(() => { if (current()) look().catch(() => {}); }, 2000);
  timers.push(timer);
  const done = link("/cameras", { class: "btn primary wide", hidden: true }, "Done");
  const code = el("div", {},
    el("ol", { class: "steps" },
      el("li", {}, "Pick up the phone that will be the camera."),
      el("li", {}, "Open its normal camera app and point it at this code."),
      el("li", {}, "Tap the link that appears, then “Start camera”.")),
    png,
    share,
    el("details", {}, el("summary", {}, "Show the link"), el("div", { class: "link" }, invite.link)),
    el("p", { class: "muted" }, `The code works once, until ${clock(Date.parse(invite.expires))}.`));
  return el("div", { class: "card pairing" }, live, code, done);
}

async function addCamera(body, current) {
  const existing = (await devicesNow()).map((d) => d.name.toLowerCase());
  if (!current()) return;
  const err = errorLine();
  const name = el("input", { id: "pname", maxlength: 32, required: true, placeholder: "kitchen", autocomplete: "off" });
  const places = ["Front door", "Living room", "Kitchen", "Baby room", "Garage"].filter((p) => !existing.includes(p.toLowerCase()));
  const picked = watching([]);
  const step = el("div", {});
  const first = el("form", { class: "card", onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    const wanted = name.value.trim();
    if (existing.includes(wanted.toLowerCase())) { err.textContent = `There is already a camera called ${wanted}. Choose another name.`; return; }
    if (picked.none()) { err.textContent = "Tick at least one thing to look for."; return; }
    try {
      const invite = await api("POST", "/api/device-invites", { name: wanted, checks: picked.value() });
      step.replaceChildren(el("p", { class: "muted" }, "Step 2 of 2"), pairing(current, invite, wanted, false));
      window.scrollTo(0, 0);
    } catch (x) { err.textContent = capital(x.message); }
  } },
    el("label", { for: "pname", class: "big" }, "Where will it be?"),
    el("div", { class: "row chips" }, places.map((p) => el("button", { type: "button", class: "chip", onclick: () => { name.value = p; } }, p))),
    name,
    el("p", { class: "hint" }, "Tap a place, or type your own name."),
    el("p", { class: "big" }, "What should it look for?"),
    picked.node,
    err,
    el("button", { class: "primary wide", type: "submit" }, "Show the code"));
  step.append(el("p", { class: "muted" }, "Step 1 of 2"), first);
  body.append(...heading("Add a camera", ["/cameras", "Cameras"]), step);
}

async function camera(body, current, id) {
  const owner = me.role === "owner";
  let d = (await devicesNow()).find((x) => x.id === id);
  if (!current()) return;
  if (!d) {
    body.append(...heading("Camera", ["/cameras", "Cameras"]), el("p", {}, "This camera is not here any more."));
    return;
  }
  const url = `/api/devices/${encodeURIComponent(id)}`;
  const title = el("h1", {});
  const state = el("div", { role: "status" });
  const facts = el("dl", { class: "group facts" });
  const err = errorLine();
  const pause = el("div", {});
  const past = el("div", {});
  const areas = el("div", {});
  const stricter = el("div", {});
  let drawn = null;
  const draw = () => {
    const s = status(d);
    const rows = [["Looks for", d.checks.map(looksFor).map((t, i) => (i ? t[0].toLowerCase() + t.slice(1) : t)).join(", ") || "Nothing"]];
    if (d.battery !== undefined) rows.push(["Phone battery", `${d.battery}%, ${d.charging ? "charging" : "not charging"}`]);
    if (d.photos) rows.push(["Photos", "One with each alert"]);
    const news = JSON.stringify([d.name, s, rows, paused(d), d.areas, d.strict]);
    if (news === drawn) return;
    drawn = news;
    title.textContent = d.name;
    document.title = `${d.name} · camhub`;
    state.replaceChildren(banner(s.kind, s.title, s.line));
    facts.replaceChildren(...rows.map(([k, v]) => el("div", {}, el("dt", {}, k), el("dd", {}, v))));
    past.replaceChildren(link(`/events?camera=${encodeURIComponent(d.name)}`, { class: "btn wide" }, icon("history"), "See what it saw"));
    areas.replaceChildren(areaCard(d, owner, url, load, err));
    stricter.replaceChildren(owner ? strictCard(d, url, load, err) : "");
    pause.replaceChildren(owner ? action(paused(d) ? "Turn alerts back on" : "Pause alerts for 1 hour", async () => {
      await api("PATCH", url, { pause_minutes: paused(d) ? 0 : 60 });
      await load();
    }, { class: "wide" }, err) : "");
  };
  const load = async () => {
    const found = (await devicesNow()).find((x) => x.id === id);
    if (!found) return;
    d = found;
    draw();
  };
  draw();
  body.append(link("/cameras", { class: "back" }, "‹ ", "Cameras"), title, state, facts, stricter, past, pause, err);
  if (owner) body.append(manage(current, () => d, url, load, areas));
  else body.append(areas);
  keep(current, load);
}

// Everything that changes a camera, behind one line.
function manage(current, device, url, load, areas) {
  const d = device();
  const saved = el("p", { class: "saved", role: "status" });
  const nameErr = errorLine();
  const name = el("input", { id: "rename", maxlength: 32, required: true, value: d.name });
  const rename = el("form", { class: "card", onsubmit: async (e) => {
    e.preventDefault();
    nameErr.textContent = saved.textContent = "";
    try { await api("PATCH", url, { name: name.value.trim() }); await load(); saved.textContent = "Name saved."; }
    catch (x) { nameErr.textContent = capital(x.message); }
  } }, el("label", { for: "rename", class: "big" }, "Name"), name, nameErr, el("button", { type: "submit" }, "Save the name"), saved);

  const picked = watching(d.chosen);
  const checksErr = errorLine();
  const checksSaved = el("p", { class: "saved", role: "status" });
  const what = el("form", { class: "card", onsubmit: async (e) => {
    e.preventDefault();
    checksErr.textContent = checksSaved.textContent = "";
    if (picked.none()) { checksErr.textContent = "Tick at least one."; return; }
    try { await api("PUT", `${url}/checks`, { checks: picked.value() }); await load(); checksSaved.textContent = "Saved. The phone has been told."; }
    catch (x) { checksErr.textContent = capital(x.message); }
  } }, el("p", { class: "big" }, "What should it look for?"),
    el("p", { class: "muted" }, "Your alerts add what they need by themselves."),
    picked.node, checksErr, el("button", { type: "submit" }, "Save this choice"), checksSaved);

  const linkErr = errorLine();
  const again = el("div", { class: "card" }, el("p", { class: "big" }, "Use another phone"),
    el("p", { class: "muted" }, "For a new phone, or one that lost its connection for good. The camera keeps its name and history."));
  again.append(action("Show a new code", async () => {
    const invite = await api("POST", `${url}/link`);
    again.replaceWith(pairing(current, invite, device().name, true));
  }, {}, linkErr), linkErr);

  const removeErr = errorLine();
  const remove = el("div", { class: "card" });
  const ask = () => remove.replaceChildren(el("button", { type: "button", class: "danger wide", onclick: confirmRemove }, "Remove camera"));
  const confirmRemove = () => remove.replaceChildren(
    el("p", { class: "big" }, `Remove ${device().name}?`),
    el("p", {}, "Its phone stops at once. This cannot be undone."),
    el("div", { class: "row" },
      action("Yes, remove it", async () => { await api("DELETE", url); go("/cameras"); }, { class: "danger" }, removeErr),
      el("button", { type: "button", onclick: ask }, "Keep it")),
    removeErr);
  ask();
  return el("details", { class: "more" }, el("summary", {}, "Change this camera"), rename, what, areas, again, remove);
}

// Areas and lines are drawn on the phone, where the picture is. Here they are listed and can be removed.
function areaCard(d, owner, url, load, err) {
  const what = (c) => `${c.type === "zone" ? "Area" : "Line"} “${c.params.name}”, for ${c.params.label && c.params.label !== "person" ? c.params.label + "s" : "people"}`;
  const drawn = d.areas.filter((c) => c.type === "zone" || c.type === "line_crossing");
  return el("div", { class: "card" }, el("p", { class: "big" }, "Only one part of the picture"),
    el("p", { class: "muted" }, "To watch only the driveway, or to know who crossed the gate: on that phone tap “Show picture and setup”."),
    drawn.map((c) => el("div", { class: "line" }, el("span", { class: "grow" }, what(c)),
      owner ? action("Remove", async () => { await api("PUT", `${url}/areas`, { areas: d.areas.filter((a) => a.id !== c.id) }); await load(); }, {}, err) : "")));
}

// Where "that was wrong" made this camera stricter, and the way back.
function strictCard(d, url, load, err) {
  const list = Object.entries(d.strict || {});
  if (!list.length) return "";
  return el("div", { class: "card" }, el("p", { class: "big" }, "Stricter after false alarms"),
    list.map(([thing, n]) => el("div", { class: "line" }, el("span", { class: "grow" }, `${capital(thingName(thing))}: ${n} ${n === 1 ? "step" : "steps"}`),
      action("Back to normal", async () => { await api("POST", `${url}/feedback`, { thing, delta: 0 }); await load(); }, {}, err))));
}

// ---- history ----

const STREAM_TYPES = ["event", "device_online", "device_offline", "device_status", "camera_lost", "camera_back", "battery_low", "alert", "action_failed"];

// What a history entry noticed, in the word a rule uses; "" when "that was wrong" has no meaning for it.
function noticed(e) {
  if (e.type === "alert") return e.detail;
  if (e.type !== "event" || !e.event) return "";
  const { type, state, count } = e.event;
  if (type === "line_crossing") return state === "in" || state === "out" ? `line:${e.label}` : "";
  if (state === "count") return count > 0 ? "person" : "";
  if (state !== "present") return "";
  return { person_presence: "person", motion: "motion", object: e.label, zone: `area:${e.label}` }[type] || "";
}

// A sentence for one thing that happened; "" for connection chatter nobody needs to read.
function sentence(e) {
  if (e.type === "camera_lost") return `Stopped watching: ${e.detail}`;
  if (e.type === "camera_back") return "Watching again";
  if (e.type === "battery_low") return `Battery low: ${e.detail} left`;
  if (e.type === "alert") return `Alert: ${thingName(e.detail, e.label)}`;
  if (e.type === "action_failed") return `“${e.detail}” did not answer`;
  if (e.type !== "event" || !e.event) return "";
  const { type, state, count, ms } = e.event;
  const place = e.label ? ` (${e.label})` : "";
  if (state === "count") return count === 0 ? "Nobody left in view" : count === 1 ? "1 person in view" : `${count} people in view`;
  if (state === "in") return `Someone came in${place}`;
  if (state === "out") return `Someone went out${place}`;
  if (type === "lights") return state === "on" ? "Lights came on" : "Lights went off";
  if (state === "dwell") return `Someone stayed ${Math.round((ms || 0) / 1000)} seconds${place}`;
  const here = state === "present";
  if (type === "motion") return here ? "Movement" : "Movement stopped";
  if (type === "zone") return here ? `Someone entered${place}` : `Area empty again${place}`;
  if (type === "person_presence") return here ? "Someone appeared" : "Nobody there any more";
  if (type === "object") return here ? `Saw a ${e.label || "thing"}` : `No ${e.label || "thing"} any more`;
  return `${type.replace(/_/g, " ")} ${state}${place}`;
}

function dayName(ms) {
  const day = new Date(ms).toDateString();
  if (day === new Date().toDateString()) return "Today";
  if (day === new Date(Date.now() - 864e5).toDateString()) return "Yesterday";
  return new Date(ms).toLocaleDateString([], { weekday: "long", day: "numeric", month: "long" });
}

const PAGE = 20;

// One line of history. The owner can tap a detection to say it was wrong.
function historyRow(e, cameraID) {
  const words = el("span", { class: "grow" }, el("strong", {}, sentence(e)), el("small", {}, e.device));
  const row = [el("time", {}, clock(e.t)), words];
  if (e.photo) {
    const src = `/api/photos/${encodeURIComponent(e.photo)}`;
    const shot = el("a", { href: src, target: "_blank", rel: "noopener", class: "shot" }, el("img", { src, alt: `Photo from ${e.device} at ${clock(e.t)}`, loading: "lazy" }));
    shot.firstChild.addEventListener("error", () => shot.remove()); // kept for a week, or deleted
    row.push(shot);
  }
  const thing = noticed(e);
  if (me.role !== "owner" || !thing || !cameraID) return el("li", { class: e.type === "alert" ? "item alert" : "item" }, row);
  const note = el("p", { class: "muted", role: "status" });
  const err = errorLine();
  const url = `/api/devices/${encodeURIComponent(cameraID)}/feedback`;
  const wrong = el("div", { class: "wrong" });
  const ask = () => wrong.replaceChildren(action("That was wrong", async () => {
    const r = await api("POST", url, { thing, delta: 1 });
    note.textContent = r.level >= r.max ? "Noted. This camera is now as strict as it gets." : "Noted. This camera is now a bit stricter.";
    wrong.replaceChildren(note, action("Undo", async () => { await api("POST", url, { thing, delta: -1 }); ask(); }, {}, err));
  }, {}, err), err);
  ask();
  return el("li", {}, el("details", { open: e.type === "alert" }, el("summary", { class: e.type === "alert" ? "item alert" : "item" }, row), wrong));
}

// Today in one sentence.
async function todayCard() {
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || "";
  const { text, cameras: seen } = await api("GET", `/api/summary?tz=${encodeURIComponent(tz)}`);
  if (!seen.length) return "";
  const per = seen.map((c) => el("li", {}, `${c.name}: ${Object.entries(c.seen).map(([thing, n]) => `${thingName(thing)} ${n}×`).join(", ")}`));
  return el("div", { class: "card today" }, el("p", { class: "big" }, text), el("details", {}, el("summary", {}, "By camera"), el("ul", {}, per)));
}

async function events(body, current) {
  const only = new URLSearchParams(location.search).get("camera") || "";
  const [{ events: past }, devices, today] = await Promise.all([api("GET", "/api/events?limit=500"), devicesNow(), only ? "" : todayCard()]);
  if (!current()) return;
  const ids = new Map(devices.map((d) => [d.name, d.id]));
  const wanted = (e) => sentence(e) && (!only || e.device === only);
  const all = (past || []).filter(wanted).sort((a, b) => b.t - a.t);
  let limit = PAGE;
  const list = el("div", { "aria-live": "polite" });
  const more = el("button", { type: "button", class: "wide", onclick: () => { limit += PAGE; draw(); } }, "Show more");
  const rows = new Map(); // a row is built once, so what was opened or answered stays as it was
  const row = (e) => rows.get(e) || rows.set(e, historyRow(e, ids.get(e.device))).get(e);
  const draw = () => {
    const groups = [];
    let day = "";
    for (const e of all.slice(0, limit)) {
      if (dayName(e.t) !== day) {
        day = dayName(e.t);
        groups.push(el("h2", {}, day), el("ul", { class: "group" }));
      }
      groups[groups.length - 1].append(row(e));
    }
    list.replaceChildren(...(groups.length ? groups : [el("div", { class: "empty" }, icon("history", "big"), el("p", {}, "Nothing has happened yet."))]));
    more.hidden = all.length <= limit;
  };
  draw();
  body.append(...heading("History"), only ? el("p", {}, `Only ${only}. `, link("/events", {}, "Show all cameras")) : "", today, list, more);
  stream = new EventSource("/api/stream");
  for (const type of STREAM_TYPES) {
    stream.addEventListener(type, (m) => {
      try {
        const e = JSON.parse(m.data);
        if (wanted(e)) { all.unshift(e); draw(); }
      } catch { /* skip */ }
    });
  }
}

// ---- settings ----

async function settings(body) {
  const owner = me.role === "owner";
  const row = (path, title, hint) => el("li", {}, link(path, { class: "item" }, el("span", { class: "grow" }, el("strong", {}, title), el("small", {}, hint)), icon("chevron", "faint")));
  body.append(...heading("Settings"), notifyCard(false));
  if (owner) {
    const set = await api("GET", "/api/settings");
    body.append(summaryCard(set), el("ul", { class: "group" },
      row("/actions", "Actions", "Switch on a light, or tell another program"),
      row("/people", "People", "Let someone else see the cameras"),
      row("/tokens", "Other programs", "Keys for home automation"),
      row("/activity", "Activity log", "Who did what, and when")));
    if (set.photos) body.append(photosCard(set.photos));
  }
  body.append(el("div", { class: "card" },
    el("p", {}, `Signed in as ${me.name}${owner ? ", the owner." : ". You can look, not change."}`),
    el("button", { type: "button", class: "wide", onclick: async () => {
      try { await turnOffPush(); } catch { /* the server drops a dead address by itself */ }
      try { await api("POST", "/api/logout"); } catch { /* already gone */ }
      me = null;
      history.replaceState(null, "", "/cameras"); // the next person starts at the cameras
      loginScreen();
    } }, "Log out")));
}

async function people(body) {
  const { users } = await api("GET", "/api/users");
  const out = el("div", {});
  const err = errorLine();
  const role = el("select", { id: "role" }, el("option", { value: "viewer" }, "Can look, cannot change"), el("option", { value: "owner" }, "Can change everything"));
  body.append(...heading("People", ["/settings", "Settings"]),
    el("ul", { class: "group" }, users.map((u) => el("li", { class: "item" },
      el("span", { class: "grow" }, el("strong", {}, u.name), el("small", {}, `${u.role === "owner" ? "Can change everything" : "Can look"}${u.disabled ? " · switched off" : ""}`)),
      u.name === me.name ? el("span", { class: "muted" }, "You") : el("span", { class: "row" },
        action(u.disabled ? "Switch on" : "Switch off", async () => { await api("PATCH", `/api/users/${u.id}`, { disabled: !u.disabled }); main(); }, {}, err),
        action("Delete", async () => { if (!confirm(`Delete ${u.name}?`)) return; await api("DELETE", `/api/users/${u.id}`); main(); }, { class: "danger" }, err))))),
    err,
    el("form", { class: "card", onsubmit: async (e) => {
      e.preventDefault(); err.textContent = ""; out.replaceChildren();
      try {
        const r = await api("POST", "/api/user-invites", { role: role.value });
        out.append(el("p", {}, "Send this link to the person. It works once, until ", when(r.expires), "."), el("div", { class: "link" }, r.link),
          navigator.share ? action("Send the link", () => navigator.share({ title: "camhub", url: r.link }).catch(() => {}), {}) : "");
      } catch (x) { err.textContent = capital(x.message); }
    } }, el("h2", {}, "Invite a person"), el("label", { for: "role" }, "What may they do?"), role,
    el("button", { class: "primary wide", type: "submit" }, "Make an invite link"), out));
}

async function tokens(body) {
  const { tokens: list } = await api("GET", "/api/tokens");
  const out = el("div", {});
  const name = el("input", { id: "tname", maxlength: 40, required: true, placeholder: "home assistant" });
  const err = errorLine();
  body.append(...heading("Other programs", ["/settings", "Settings"]),
    el("p", { class: "muted" }, "A key lets another program read the cameras, never change them. Send it as “Authorization: Bearer …” to /api/devices, /api/events or /api/stream."),
    list.length ? el("ul", { class: "group" }, list.map((t) => el("li", { class: "item" },
      el("span", { class: "grow" }, el("strong", {}, t.name), el("small", {}, "Made ", when(t.created))),
      action("Delete", async () => { if (!confirm(`Delete the key ${t.name}?`)) return; await api("DELETE", `/api/tokens/${t.id}`); main(); }, { class: "danger" }, err)))) : "",
    el("form", { class: "card", onsubmit: async (e) => {
      e.preventDefault(); err.textContent = ""; out.replaceChildren();
      try {
        const r = await api("POST", "/api/tokens", { name: name.value.trim() });
        out.append(el("p", {}, "Copy it now: it is shown only once."), el("div", { class: "link" }, r.token));
      } catch (x) { err.textContent = capital(x.message); }
    } }, el("label", { for: "tname", class: "big" }, "New key for"), name, err, el("button", { class: "primary wide", type: "submit" }, "Make a key"), out));
}

async function activity(body) {
  const { audit: rec } = await api("GET", "/api/audit?limit=200");
  body.append(...heading("Activity log", ["/settings", "Settings"]), el("ul", { class: "group" }, rec.slice().reverse().map((r) =>
    el("li", { class: "item" }, el("span", { class: "grow" },
      el("strong", {}, capital(r.action.replace(/_/g, " ")), r.target ? `: ${r.target}` : ""),
      el("small", {}, when(r.t), " · ", r.actor, " · ", r.addr))))));
}

// ---- main ----

// Every screen has its own address, so it can be bookmarked, reloaded and reached with back and forward.
// The server serves this page at each of these paths (dashViews in static.go).
const VIEWS = [
  { path: "/cameras", title: "Cameras", load: cameras },
  { under: /^\/cameras\/add$/, title: "Add a camera", load: addCamera, owner: true },
  { under: /^\/cameras\/([A-Za-z0-9_-]+)$/, title: "Camera", load: camera },
  { path: "/alerts", title: "Alerts", load: alerts },
  { under: /^\/alerts\/([A-Za-z0-9_-]+)$/, title: "Alert", load: alertForm, owner: true },
  { path: "/events", title: "History", load: events },
  { path: "/actions", title: "Actions", load: actions, owner: true },
  { path: "/settings", title: "Settings", load: settings },
  { path: "/people", title: "People", load: people, owner: true },
  { path: "/tokens", title: "Other programs", load: tokens, owner: true },
  { path: "/activity", title: "Activity log", load: activity, owner: true },
];

async function main() {
  // "/" and views this person may not open show the cameras
  const here = (v) => (v.under ? v.under.test(location.pathname) : v.path === location.pathname);
  let view = VIEWS.find((v) => here(v) && (!v.owner || me.role === "owner"));
  if (!view) {
    history.replaceState(null, "", "/cameras");
    view = VIEWS[0];
  }
  const arg = view.under && location.pathname.match(view.under)[1];
  document.title = `${view.title} · camhub`;
  const body = el("main", {});
  render(body, tabsBar());
  const mine = shown;
  try {
    await view.load(body, () => mine === shown, arg);
  } catch (e) {
    if (mine !== shown) return;
    if (e.status === 401) { me = null; loginScreen(); return; }
    body.replaceChildren(el("p", { class: "err" }, e.message));
  }
}

window.addEventListener("popstate", () => { if (me) main(); });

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
    if (setup) render(message("camhub", "This camhub is not set up yet. Open the setup link printed in the server's log."));
    else loginScreen();
  }
})();
