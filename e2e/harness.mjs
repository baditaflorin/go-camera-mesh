// End-to-end harness. Runs inside the Playwright container (see run.sh): a real `camhub` binary,
// the real camera page in headless Chromium, and a fake camera that plays a photo of a person.
// Prints one PASS/FAIL line per check and exits 1 if any failed. Not a unit test: it takes minutes.
//
// Env: E2E_ROOT (default /w: camhub, page/, fixtures/), PAGE_URL (test a deployed page instead of
// the staged one), E2E_ONLY (comma list of scenario names), E2E_OUT (default /w/out).
import { chromium } from "playwright";
import http from "node:http";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { spawn, spawnSync } from "node:child_process";
import crypto from "node:crypto";

const ROOT = process.env.E2E_ROOT ?? "/w";
const OUT = process.env.E2E_OUT ?? path.join(ROOT, "out");
const HUB_BIN = path.join(ROOT, "camhub");
const PAGE_DIR = path.join(ROOT, "page");
const FX_DIR = path.join(ROOT, "fixtures");
const STATIC_PORT = 4180;
const PAGE_URL = process.env.PAGE_URL || `http://127.0.0.1:${STATIC_PORT}/mesh-camera-node/`;
const ONLY = (process.env.E2E_ONLY ?? "").split(",").filter(Boolean);
const PERSON_X = 0.19; // where the person stands in fixtures/person.jpg, as a fraction of its width
fs.mkdirSync(OUT, { recursive: true });

const results = [];
const t0 = Date.now();
const stamp = () => `${((Date.now() - t0) / 1000).toFixed(1).padStart(6)}s`;
const log = (...a) => console.log(stamp(), ...a);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// A browser step that never returns (a crashed or frozen tab) must fail the run, not hang it.
const STALL_MS = 5 * 60_000;
let lastCheck = Date.now();
setInterval(() => {
  if (Date.now() - lastCheck < STALL_MS) return;
  console.log(`FAIL  nothing finished for ${STALL_MS / 60_000} minutes, after: ${results.at(-1)?.name ?? "the start"}`);
  process.exit(3);
}, 15_000).unref();

function check(scenario, name, ok, detail = "") {
  lastCheck = Date.now();
  results.push({ scenario, name, ok, detail });
  console.log(`${stamp()} ${ok ? "PASS" : "FAIL"}  [${scenario}] ${name}${!ok && detail ? `\n          ${detail}` : ""}`);
  return ok;
}

// ---- static server for the staged page and the fixtures --------------------------------------
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".wasm": "application/wasm", ".json": "application/json", ".jpg": "image/jpeg", ".png": "image/png", ".svg": "image/svg+xml", ".map": "application/json" };
function startStatic() {
  const server = http.createServer((req, res) => {
    const p = decodeURIComponent(new URL(req.url, "http://x").pathname);
    let base, rel;
    if (p.startsWith("/mesh-camera-node/")) [base, rel] = [PAGE_DIR, p.slice("/mesh-camera-node/".length)];
    else if (p.startsWith("/__fx/")) [base, rel] = [FX_DIR, p.slice("/__fx/".length)];
    else return void (res.writeHead(404), res.end("not found"));
    if (rel === "" || rel.endsWith("/")) rel += "index.html";
    const file = path.resolve(base, rel);
    if (!file.startsWith(path.resolve(base) + path.sep) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) return void (res.writeHead(404), res.end("not found"));
    res.writeHead(200, { "content-type": TYPES[path.extname(file)] ?? "application/octet-stream", "cache-control": "no-store" });
    fs.createReadStream(file).pipe(res);
  });
  return new Promise((resolve) => server.listen(STATIC_PORT, "127.0.0.1", () => resolve(server)));
}

// ---- the hub ---------------------------------------------------------------------------------
class Hub {
  constructor(label, { port, args = [], env = {}, state } = {}) {
    this.label = label;
    this.port = port;
    this.args = args;
    this.state = state ?? path.join(fs.mkdtempSync(path.join(os.tmpdir(), "camhub-e2e-")), "state.json");
    this.env = env;
    this.events = [];
    this.logLines = [];
    this.link = null;
  }
  async start() {
    this.proc = spawn(HUB_BIN, ["up", "-qr=false", "-listen", `127.0.0.1:${this.port}`, ...this.args], {
      env: { ...process.env, CAMHUB_STATE: this.state, CAMHUB_PASSWORD: "", ...this.env },
    });
    const onData = (buf) => {
      for (const line of buf.toString().split("\n")) {
        if (!line.trim()) continue;
        this.logLines.push(line);
        const m = line.match(/(https?:\/\/\S+#r=\S+)/);
        if (m && !this.link) this.link = m[1];
      }
    };
    this.proc.stdout.on("data", onData);
    this.proc.stderr.on("data", onData);
    const dead = new Promise((_, rej) => this.proc.on("exit", (c) => rej(new Error(`camhub exited early (${c}): ${this.logLines.slice(-5).join(" | ")}`))));
    await Promise.race([dead, this.until(() => this.link, 10_000, "join link")]);
    this.proc.removeAllListeners("exit");
    this.sse();
    await this.until(() => this.apiUp, 10_000, "hub API");
  }
  async sse() {
    this.apiUp = false;
    for (let i = 0; i < 40 && !this.stopped; i++) {
      try {
        const res = await fetch(`http://127.0.0.1:${this.port}/events`);
        this.apiUp = true;
        let buf = "";
        for await (const chunk of res.body) {
          buf += Buffer.from(chunk).toString();
          let i2;
          while ((i2 = buf.indexOf("\n\n")) >= 0) {
            const block = buf.slice(0, i2);
            buf = buf.slice(i2 + 2);
            const d = block.split("\n").find((l) => l.startsWith("data: "));
            if (d) this.events.push({ ...JSON.parse(d.slice(6)), _at: Date.now() });
          }
        }
      } catch {
        await sleep(200);
      }
    }
  }
  async until(fn, ms, what) {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      const v = fn();
      if (v) return v;
      await sleep(100);
    }
    throw new Error(`timed out after ${ms} ms waiting for ${what}`);
  }
  mark() {
    return this.events.length;
  }
  /** The first event after `from` that satisfies pred, or null after ms. */
  async waitEvent(pred, ms, from = 0) {
    const end = Date.now() + ms;
    let i = from;
    while (Date.now() < end) {
      for (; i < this.events.length; i++) if (pred(this.events[i])) return this.events[i];
      await sleep(100);
    }
    return null;
  }
  async devices() {
    return (await (await fetch(`http://127.0.0.1:${this.port}/devices`)).json()).devices;
  }
  async assign(body) {
    const r = await fetch(`http://127.0.0.1:${this.port}/assign`, { method: "POST", body: JSON.stringify(body) });
    return r.status;
  }
  /** A join link for another device in the same room, made by the binary with its own password. */
  invite(name, password, extra = []) {
    const r = spawnSync(HUB_BIN, ["invite", "-qr=false", "-name", name, "-page", PAGE_URL, ...extra], {
      env: { ...process.env, CAMHUB_STATE: this.state, CAMHUB_PASSWORD: password ?? "" },
      encoding: "utf8",
    });
    const m = r.stdout.match(/(https?:\/\/\S+#r=\S+)/);
    if (!m) throw new Error(`camhub invite failed: ${r.stdout} ${r.stderr}`);
    return m[1];
  }
  stop() {
    this.stopped = true;
    this.proc?.kill("SIGTERM");
  }
  dump() {
    fs.writeFileSync(path.join(OUT, `${this.label}-hub.log`), this.logLines.join("\n"));
    fs.writeFileSync(path.join(OUT, `${this.label}-events.json`), JSON.stringify(this.events, null, 1));
  }
}

const is = (type, state, extra = {}) => (e) =>
  e.type === "event" && e.event.type === type && e.event.state === state && Object.entries(extra).every(([k, v]) => (k === "label" ? e.label === v : e.event[k] === v));

// ---- the fake camera -------------------------------------------------------------------------
// Runs in the page. window.__scene = { mode: "flat"|"person", level, x } is changed by the test.
function fakeCamera({ photoUrl, personX }) {
  const W = 640, H = 480;
  const canvas = document.createElement("canvas");
  canvas.width = W;
  canvas.height = H;
  const ctx = canvas.getContext("2d");
  const img = new Image();
  img.src = photoUrl;
  window.__scene = { mode: "flat", level: 0.55, x: 0.7 };
  const draw = () => {
    const s = window.__scene;
    if (s.mode === "person" && img.complete && img.naturalWidth) {
      ctx.fillStyle = "#777";
      ctx.fillRect(0, 0, W, H);
      const iw = img.naturalWidth * (H / img.naturalHeight);
      ctx.drawImage(img, s.x * W - personX * iw, 0, iw, H);
    } else {
      const v = Math.round(255 * s.level);
      ctx.fillStyle = `rgb(${v},${v},${v})`;
      ctx.fillRect(0, 0, W, H);
    }
  };
  setInterval(draw, 66);
  draw();
  const md = navigator.mediaDevices ?? {};
  md.getUserMedia = async () => canvas.captureStream(15);
  if (!navigator.mediaDevices) Object.defineProperty(navigator, "mediaDevices", { value: md });
}

async function newPage(browser, link, { fake = true, label, routePhoto = false }) {
  const ctx = await browser.newContext({ permissions: ["camera"], viewport: { width: 480, height: 900 } });
  if (fake) await ctx.addInitScript(fakeCamera, { photoUrl: `/__fx/person.jpg`, personX: PERSON_X });
  const page = await ctx.newPage();
  const errors = [];
  const requests = [];
  page.on("request", (r) => requests.push(r.url()));
  page.on("pageerror", (e) => errors.push(`pageerror: ${e.message}`));
  page.on("crash", () => console.log(`      the page crashed: ${label}`));
  // The TURN credential service only answers the deployed origin, so from 127.0.0.1 the browser logs a
  // CORS error and the page falls back to STUN. That is expected here, not a failure.
  const expected = (t) => /turn\.0docker\.com\/credentials|net::ERR_FAILED/.test(t);
  page.on("console", (m) => m.type() === "error" && !expected(m.text()) && errors.push(`console: ${m.text()}`));
  // the fixtures are served by the static server; a deployed page needs the photo from the same origin
  if (process.env.PAGE_URL || routePhoto) await page.route("**/__fx/person.jpg", (r) => r.fulfill({ body: fs.readFileSync(path.join(FX_DIR, "person.jpg")), contentType: "image/jpeg" }));
  await page.goto(link);
  return { ctx, page, errors, requests, label };
}
const scene = (p, s) => p.page.evaluate((s) => Object.assign(window.__scene, s), s);

// ---- scenarios -------------------------------------------------------------------------------
async function detection(browser) {
  const S = "detection";
  const hub = new Hub(S, {
    port: 8801,
    args: ["-name", "cam1", "-page", PAGE_URL, "-check", "person_presence", "-check", "zone:name=right,x=0.5,y=0,w=0.5,h=1", "-check", "line:name=door,x1=0.5,y1=0,x2=0.5,y2=1", "-check", "lights"],
  });
  let p;
  try {
    await hub.start();
    p = await newPage(browser, hub.link, { label: S });
    const online = await hub.waitEvent((e) => e.type === "device_online" && e.device === "cam1", 30_000);
    if (!check(S, "device joins the hub", !!online, "no device_online for cam1")) return;
    await p.page.getByText("Start camera", { exact: false }).first().click({ timeout: 10_000 });
    const running = await hub.waitEvent((e) => (e.type === "device_status" || e.type === "device_online") && e.device === "cam1" && e.status === "running", 90_000);
    if (!check(S, "camera starts and the model loads", !!running, `status never became running; last: ${JSON.stringify(hub.events.filter((e) => e.status).slice(-2))}`)) return;

    // empty bright room, then a person on the right
    await scene(p, { mode: "flat", level: 0.55 });
    check(S, "lights: bright empty room reports ON", !!(await hub.waitEvent(is("lights", "on"), 15_000)));
    let m = hub.mark();
    await scene(p, { mode: "person", x: 0.7 });
    const present = await hub.waitEvent(is("person_presence", "present"), 30_000, m);
    check(S, "person on the right: person_presence PRESENT", !!present, "no present event (model may not see the fixture)");
    check(S, "  ... with a plausible count and confidence", !!present && present.event.count >= 1 && present.event.conf > 0.3, JSON.stringify(present?.event));
    check(S, "person on the right: zone 'right' PRESENT", !!(await hub.waitEvent(is("zone", "present", { label: "right" }), 15_000, m)));

    // walk right to left across the line
    m = hub.mark();
    for (let x = 0.7; x >= 0.3 - 1e-9; x -= 0.05) {
      await scene(p, { x });
      await sleep(450);
    }
    const inEv = await hub.waitEvent(is("line_crossing", "in", { label: "door" }), 10_000, m);
    check(S, "walking right to left: line crossing IN", !!inEv, "no 'in' event");
    check(S, "  ... counts 1 inside", inEv?.event.count === 1, JSON.stringify(inEv?.event));
    check(S, "person gone from the zone: zone ABSENT", !!(await hub.waitEvent(is("zone", "absent", { label: "right" }), 12_000, m)));

    // and back
    m = hub.mark();
    for (let x = 0.3; x <= 0.7 + 1e-9; x += 0.05) {
      await scene(p, { x });
      await sleep(450);
    }
    const outEv = await hub.waitEvent(is("line_crossing", "out", { label: "door" }), 10_000, m);
    check(S, "walking left to right: line crossing OUT", !!outEv, "no 'out' event");
    check(S, "  ... counts 0 inside", outEv?.event.count === 0, JSON.stringify(outEv?.event));

    // empty again
    m = hub.mark();
    await scene(p, { mode: "flat", level: 0.55 });
    check(S, "person leaves: person_presence ABSENT", !!(await hub.waitEvent(is("person_presence", "absent"), 20_000, m)));

    // lights
    m = hub.mark();
    await scene(p, { mode: "flat", level: 0.06 });
    const off = await hub.waitEvent(is("lights", "off"), 20_000, m);
    check(S, "room goes dark: lights OFF", !!off);
    check(S, "  ... reports a low level", off?.event.level < 0.18, JSON.stringify(off?.event));
    m = hub.mark();
    await scene(p, { mode: "flat", level: 0.6 });
    check(S, "room lit again: lights ON", !!(await hub.waitEvent(is("lights", "on"), 20_000, m)));

    await p.page.screenshot({ path: path.join(OUT, `${S}-page.png`) });
    check(S, "no page errors", p.errors.length === 0, p.errors.slice(0, 3).join(" | "));
  } catch (e) {
    check(S, "scenario ran", false, String(e));
  } finally {
    hub.dump();
    if (p) await p.page.screenshot({ path: path.join(OUT, `${S}-final.png`) }).catch(() => {});
    await p?.ctx.close();
    hub.stop();
  }
}

async function password(browser) {
  const S = "password";
  const PW = "e2e test password 1";
  const hub = new Hub(S, { port: 8802, env: { CAMHUB_PASSWORD: PW }, args: ["-sim", "-name", "okpw", "-page", PAGE_URL, "-check", "person_presence"] });
  const ctxs = [];
  try {
    await hub.start();
    const good = await newPage(browser, hub.link, { fake: false, label: "good" });
    ctxs.push(good.ctx);
    const on = await hub.waitEvent((e) => e.type === "device_online" && e.device === "okpw", 30_000);
    check(S, "page with the right password joins", !!on);
    check(S, "  ... and its events arrive (sealed, opened by the hub)", !!(await hub.waitEvent((e) => e.type === "event" && e.device === "okpw", 30_000)));
    check(S, "hub accepts only sealed state (page sent no plaintext)", !hub.logLines.some((l) => /does not match the room password/.test(l)), hub.logLines.filter((l) => /password/.test(l)).join(" | "));

    // hub -> page, sealed
    const st = await hub.assign({ okpw: [{ id: "c1", type: "motion" }] });
    check(S, "assign accepted by the API", st === 200, `status ${st}`);
    const applied = await (async () => {
      const end = Date.now() + 25_000;
      while (Date.now() < end) {
        const d = (await hub.devices()).find((x) => x.name === "okpw");
        if (d?.checks?.some((c) => c.type === "motion")) return true;
        await sleep(500);
      }
      return false;
    })();
    check(S, "sealed assignment reaches the page and is applied", applied);

    // intruders
    const warnsBefore = hub.logLines.filter((l) => /does not match the room password/.test(l)).length;
    const wrong = await newPage(browser, hub.invite("wrongpw", "another password!", ["-sim"]), { fake: false, label: "wrong" });
    ctxs.push(wrong.ctx);
    const plain = await newPage(browser, hub.invite("nopw", "", ["-sim"]), { fake: false, label: "plain" });
    ctxs.push(plain.ctx);
    await hub.until(() => hub.logLines.filter((l) => /does not match the room password/.test(l)).length >= warnsBefore + 2, 40_000, "two rejections").catch(() => {});
    const warns = hub.logLines.filter((l) => /does not match the room password/.test(l)).length - warnsBefore;
    check(S, "wrong-password and no-password pages are rejected and reported", warns >= 2, `${warns} warnings`);
    const names = (await hub.devices()).map((d) => d.name);
    check(S, "  ... and never appear as devices", !names.includes("wrongpw") && !names.includes("nopw"), names.join(","));
    check(S, "legitimate device is unaffected", names.includes("okpw"), names.join(","));
  } catch (e) {
    check(S, "scenario ran", false, String(e));
  } finally {
    hub.dump();
    for (const c of ctxs) await c.close().catch(() => {});
    hub.stop();
  }
}

async function consume(browser) {
  const S = "consume";
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "camhub-e2e-exec-"));
  const execLog = path.join(dir, "exec.log");
  const hooks = [];
  const recv = http.createServer((req, res) => {
    let b = "";
    req.on("data", (c) => (b += c));
    req.on("end", () => {
      hooks.push(b);
      res.writeHead(200).end();
    });
  });
  await new Promise((r) => recv.listen(8899, "127.0.0.1", r));
  const script = path.join(dir, "on-event.sh");
  fs.writeFileSync(script, `#!/bin/sh\necho "$CAMHUB_EVENT device=$CAMHUB_DEVICE" >> ${execLog}\n`, { mode: 0o755 });
  const hub = new Hub(S, {
    port: 8803,
    args: ["-sim", "-name", "phone", "-page", PAGE_URL, "-check", "person_presence", "-exec", script, "-webhook", "http://127.0.0.1:8899/hook", "-only", "person_presence:present"],
  });
  let p;
  try {
    await hub.start();
    p = await newPage(browser, hub.link, { fake: false, label: S });
    check(S, "device joins", !!(await hub.waitEvent((e) => e.type === "device_online" && e.device === "phone", 30_000)));
    const gotExec = await hub.until(() => fs.existsSync(execLog) && fs.readFileSync(execLog, "utf8").includes("person_presence:present"), 40_000, "-exec output").catch(() => false);
    check(S, "-exec runs the command for a matching event", !!gotExec);
    const lines = fs.existsSync(execLog) ? fs.readFileSync(execLog, "utf8").trim().split("\n") : [];
    check(S, "  ... and only for matching events (-only filter)", lines.length > 0 && lines.every((l) => l.startsWith("person_presence:present")), lines.join(" | "));
    check(S, "  ... with the device name in the environment", lines.every((l) => l.endsWith("device=phone")), lines.join(" | "));
    const gotHook = await hub.until(() => hooks.some((b) => b.includes('"state":"present"')), 20_000, "webhook").catch(() => false);
    check(S, "-webhook posts the event as JSON", !!gotHook);
    const api = await fetch(`http://127.0.0.1:8803/devices`);
    check(S, "GET /devices lists the device", api.ok && (await api.json()).devices.some((d) => d.name === "phone"));
    const m = hub.mark();
    await p.ctx.close();
    p = null;
    check(S, "closing the page shows up as device_offline", !!(await hub.waitEvent((e) => e.type === "device_offline" && e.device === "phone", 45_000, m)));
  } catch (e) {
    check(S, "scenario ran", false, String(e));
  } finally {
    hub.dump();
    await p?.ctx.close().catch(() => {});
    hub.stop();
    recv.close();
  }
}


// ---- a stand-in push service and browser subscription --------------------------------------------
// Headless browsers cannot subscribe to a real push service, so this plays both ends outside camhub: it
// receives what camhub posts, checks the signature and decrypts with Node's own crypto (RFC 8291).
const PUSH_PORT = 9910;
const b64u = (b) => Buffer.from(b).toString("base64url");

class FakePushService {
  constructor() {
    this.ua = crypto.createECDH("prime256v1");
    this.ua.generateKeys();
    this.auth = crypto.randomBytes(16);
    this.sub = { endpoint: `http://127.0.0.1:${PUSH_PORT}/push/e2e`, p256dh: b64u(this.ua.getPublicKey()), auth: b64u(this.auth) };
    this.got = [];
    this.server = http.createServer((req, res) => {
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        try {
          this.got.push({ t: Date.now(), headers: req.headers, ...this.open(Buffer.concat(chunks), req.headers.authorization) });
          res.writeHead(201).end();
        } catch (e) {
          this.got.push({ t: Date.now(), headers: req.headers, error: String(e) });
          res.writeHead(400).end();
        }
      });
    });
  }
  listen() {
    return new Promise((r) => this.server.listen(PUSH_PORT, "127.0.0.1", r));
  }
  open(body, authorization) {
    const hkdf = (ikm, salt, info, n) => Buffer.from(crypto.hkdfSync("sha256", ikm, salt, info, n));
    const salt = body.subarray(0, 16);
    const asPub = body.subarray(21, 21 + body[20]);
    const sealed = body.subarray(21 + body[20]);
    const ikm = hkdf(this.ua.computeSecret(asPub), this.auth, Buffer.concat([Buffer.from("WebPush: info\0"), this.ua.getPublicKey(), asPub]), 32);
    const d = crypto.createDecipheriv("aes-128-gcm", hkdf(ikm, salt, "Content-Encoding: aes128gcm\0", 16), hkdf(ikm, salt, "Content-Encoding: nonce\0", 12));
    d.setAuthTag(sealed.subarray(-16));
    const plain = Buffer.concat([d.update(sealed.subarray(0, -16)), d.final()]);
    const [, token, key] = authorization.match(/^vapid t=([^,]+), k=(.+)$/);
    const [h, c, sig] = token.split(".");
    const raw = Buffer.from(key, "base64url");
    const pub = crypto.createPublicKey({ key: { kty: "EC", crv: "P-256", x: b64u(raw.subarray(1, 33)), y: b64u(raw.subarray(33)) }, format: "jwk" });
    const signed = crypto.verify("sha256", Buffer.from(`${h}.${c}`), { key: pub, dsaEncoding: "ieee-p1363" }, Buffer.from(sig, "base64url"));
    return { message: JSON.parse(plain.subarray(0, plain.lastIndexOf(2)).toString()), claims: JSON.parse(Buffer.from(c, "base64url")), key, signed };
  }
  stop() {
    this.server.close();
  }
}

// Runs in the dashboard's browser: the subscription the real push service would have handed out.
function fakeSubscription(sub) {
  if (!("PushManager" in window)) return;
  const make = () => ({ endpoint: sub.endpoint, toJSON: () => ({ endpoint: sub.endpoint, expirationTime: null, keys: { p256dh: sub.p256dh, auth: sub.auth } }), unsubscribe: async () => (localStorage.removeItem("e2e-sub"), true) });
  PushManager.prototype.getSubscription = async () => (localStorage.getItem("e2e-sub") ? make() : null);
  PushManager.prototype.subscribe = async (o) => (localStorage.setItem("e2e-sub", btoa(String.fromCharCode(...o.applicationServerKey))), make());
  Object.defineProperty(Notification, "permission", { get: () => localStorage.getItem("e2e-permission") ?? "default" });
  Notification.requestPermission = async () => (localStorage.setItem("e2e-permission", "granted"), "granted");
}

// Delivers one push message to the real /sw.js and returns the notification it shows. The default headless
// browser cannot show notifications at all, so this starts a full Chromium in its new headless mode.
async function serviceWorkerShows(base, message) {
  const full = await chromium.launch({ channel: "chromium", chromiumSandbox: false, args: ["--disable-dev-shm-usage"] });
  try {
    const ctx = await full.newContext();
    await ctx.grantPermissions(["notifications"], { origin: base });
    const page = await ctx.newPage();
    await page.goto(base);
    const cdp = await ctx.newCDPSession(page);
    let registrationId = null;
    cdp.on("ServiceWorker.workerRegistrationUpdated", (e) => (registrationId = e.registrations.find((r) => !r.isDeleted && r.scopeURL === `${base}/`)?.registrationId ?? registrationId));
    await cdp.send("ServiceWorker.enable");
    await page.evaluate(async () => {
      await navigator.serviceWorker.register("/sw.js");
      await navigator.serviceWorker.ready;
    });
    if (!(await waitFor(() => registrationId !== null, 10_000))) return { problem: "no registration" };
    await cdp.send("ServiceWorker.deliverPushMessage", { origin: base, registrationId, data: JSON.stringify(message) });
    const shown = await waitFor(() => page.evaluate(async () => (await (await navigator.serviceWorker.getRegistration("/")).getNotifications()).map((n) => ({ title: n.title, body: n.body, tag: n.tag }))[0]), 10_000);
    return shown ?? { problem: "nothing shown" };
  } finally {
    await full.close();
  }
}

// camhub serve: real server (plain HTTP on loopback), real dashboard, real page in server mode.
class Serve {
  constructor(port) {
    this.port = port;
    this.base = `http://127.0.0.1:${port}`;
    this.dir = fs.mkdtempSync(path.join(os.tmpdir(), "camhub-serve-"));
    this.logLines = [];
    this.setupLink = null;
  }
  async start() {
    this.proc = spawn(HUB_BIN, ["serve", "-listen", `127.0.0.1:${this.port}`, "-data", this.dir, "-alert-after", "8s", "-push-host", `127.0.0.1:${PUSH_PORT}`, "-actions-allow-private"], { env: { ...process.env } });
    const onData = (buf) => {
      for (const line of buf.toString().split("\n")) {
        if (!line.trim()) continue;
        this.logLines.push(line);
        const m = line.match(/(http:\/\/\S+\/setup#\S+)/);
        if (m && !this.setupLink) this.setupLink = m[1];
      }
    };
    this.proc.stdout.on("data", onData);
    this.proc.stderr.on("data", onData);
    for (let i = 0; i < 100 && !this.setupLink; i++) await sleep(100);
    if (!this.setupLink) throw new Error(`no setup link: ${this.logLines.slice(-5).join(" | ")}`);
  }
  stop() {
    this.proc?.kill("SIGTERM");
  }
}

const apiIn = (page, method, p, body) =>
  page.evaluate(async ([method, p, body]) => {
    const r = await fetch(p, { method, headers: { "X-CamHub": "1", ...(body ? { "Content-Type": "application/json" } : {}) }, body: body ? JSON.stringify(body) : undefined });
    let j = null;
    try { j = await r.json(); } catch {}
    return { status: r.status, json: j };
  }, [method, p, body]);

async function waitFor(fn, ms, what) {
  const end = Date.now() + ms;
  let last;
  while (Date.now() < end) {
    last = await fn();
    if (last) return last;
    await sleep(300);
  }
  return null;
}

// Every dashboard view has its own address. [tab label, path, heading]
const VIEWS = [["History", "/events", "History"], ["Settings", "/people", "People"], ["Settings", "/tokens", "Other programs"], ["Settings", "/activity", "Activity log"], ["Settings", "/settings", "Settings"], ["Cameras", "/cameras", "Cameras"], ["Alerts", "/alerts", "Alerts"], ["Settings", "/actions", "Actions"]];
// how a person gets to each view: a tab, then maybe a row in Settings
async function openView(page, label, p, heading) {
  await page.getByRole("tab", { name: label, exact: true }).click({ timeout: 5_000 });
  if (label === "Settings" && p !== "/settings") await page.locator(`a.item[href="${p}"]`).click({ timeout: 5_000 });
}

// What a view looks like once loaded: its heading, the selected tab, the address, and no error text.
async function viewState(page, label, heading) {
  const ok = await page.getByRole("heading", { name: heading, exact: true }).first().waitFor({ timeout: 8_000 }).then(() => true, () => false);
  const selected = await page.getByRole("tab", { name: label, exact: true }).getAttribute("aria-selected").catch(() => null);
  const errors = (await page.locator("#app .err").allInnerTexts()).map((t) => t.trim()).filter(Boolean);
  return { ok: ok && selected === "true" && errors.length === 0, detail: `heading=${ok} selected=${selected} errors=${errors.join(";")} url=${new URL(page.url()).pathname}` };
}

const ACTION_PORT = 9911;

// The ten alert features, driven the way a person would: the real phone page with a fake camera picture,
// the real dashboard, a real push message and a real call to "another program".
async function alertFlows({ S, srv, owner, phone, pushService, shows, kitchen }) {
  const hook = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (d) => (body += d));
    req.on("end", () => {
      try { hook.push({ path: req.url, ...JSON.parse(body) }); } catch { /* not ours */ }
      res.end();
    });
  });
  await new Promise((r) => server.listen(ACTION_PORT, "127.0.0.1", r));
  const api = (method, p, body) => apiIn(owner, method, p, body);
  const events = async () => (await api("GET", "/api/events?limit=500")).json?.events ?? [];
  const alertsSince = async (t) => (await events()).filter((e) => e.type === "alert" && e.t >= t);
  const personGone = async () => {
    await scene(phone, { mode: "flat", level: 0.55 });
    return waitFor(async () => (await kitchen())?.state?.presence?.present === false, 60_000);
  };
  try {
    await personGone();

    // an action: another program to call
    await owner.getByRole("tab", { name: "Settings" }).click();
    await owner.locator('a.item[href="/actions"]').click();
    await owner.fill("#aname", "porch light");
    await owner.fill("#aurl", `http://127.0.0.1:${ACTION_PORT}/hook/SECRETPART`);
    await owner.getByRole("button", { name: "Add the action" }).click();
    check(S, "an action is added, showing only where it goes", (await shows(owner, "porch light")) && (await owner.getByText("SECRETPART").count()) === 0);
    await owner.getByRole("button", { name: "Test" }).click();
    check(S, "  ... and can be tried", (await shows(owner, "porch light answered.")) && hook.at(-1)?.type === "test");

    // an alert, made on one screen
    await owner.getByRole("tab", { name: "Alerts" }).click();
    check(S, "with no alert the screen offers to add one", await shows(owner, "No alerts yet"));
    await owner.getByRole("link", { name: "Add an alert" }).click();
    await owner.getByRole("checkbox", { name: /Add a photo/ }).check();
    await owner.getByRole("checkbox", { name: /Beep on that camera/ }).check();
    await owner.getByRole("checkbox", { name: /Say something/ }).check();
    await owner.locator("#act").selectOption({ label: "porch light" });
    await owner.screenshot({ path: path.join(OUT, "alert-new.png"), fullPage: true });
    await owner.getByRole("button", { name: "Save the alert" }).click();
    check(S, "the alert is listed in plain words", (await shows(owner, "A person · any camera")) && (await shows(owner, /Tell me, take a photo, beep, speak, porch light/)));
    check(S, "the phone is told that alerts take photos", await shows(phone.page, "When an alert fires, this camera sends one photo to your camhub.", 30_000));

    // home: quiet
    await owner.getByRole("button", { name: "Home", exact: true }).click();
    check(S, "Home says the alerts are quiet", await shows(owner, "Alerts are quiet while you are home."));
    await owner.screenshot({ path: path.join(OUT, "alerts-home.png") });
    let t0 = Date.now();
    let pushed = pushService.got.length;
    await scene(phone, { mode: "person", x: 0.7 });
    const seenAtHome = await waitFor(async () => (await events()).find((e) => e.type === "event" && e.event?.state === "present" && e.event?.type === "person_presence" && e.t >= t0), 60_000);
    await phone.page.waitForTimeout(3000);
    check(S, "at home a person is recorded but nothing fires", !!seenAtHome && (await alertsSince(t0)).length === 0 && pushService.got.length === pushed && hook.length === 1);
    await personGone();

    // away: everything the alert says happens
    await owner.getByRole("button", { name: "Away", exact: true }).click();
    check(S, "Away turns them on", await shows(owner, "Alerts are on."));
    t0 = Date.now();
    pushed = pushService.got.length;
    await scene(phone, { mode: "person", x: 0.7 });
    check(S, "the phone says it took a photo, and reacts", await shows(phone.page, /Took a photo for your alert\./, 60_000));
    await phone.page.screenshot({ path: path.join(OUT, "phone-reacts.png") });
    const alert = await waitFor(async () => (await alertsSince(t0))[0], 30_000);
    check(S, "the alert reaches history with its photo", !!alert?.photo && alert.detail === "person", JSON.stringify(alert));
    const note = await waitFor(() => pushService.got.slice(pushed).find((g) => g.message?.title === "Someone at kitchen"), 20_000);
    check(S, "  ... and is sent as a notification with the picture", !!note && note.message.image === `/api/photos/${alert?.photo}` && note.message.url === "/events", JSON.stringify(note?.message));
    check(S, "  ... and calls the action", !!(await waitFor(() => hook.find((h) => h.type === "alert" && h.camera === "kitchen" && h.path === "/hook/SECRETPART"), 20_000)), JSON.stringify(hook.slice(-1)));
    check(S, "the photo needs a login", (await fetch(`${srv.base}/api/photos/${alert?.photo}`)).status === 401);

    // history: the photo, that was wrong, today's summary
    await owner.getByRole("tab", { name: "History" }).click();
    check(S, "History shows the alert", await shows(owner, "Alert: a person"));
    const loaded = await waitFor(() => owner.evaluate(() => [...document.querySelectorAll(".shot img")].some((i) => i.complete && i.naturalWidth > 0)), 15_000);
    check(S, "  ... with its picture", !!loaded);
    check(S, "History starts with today in one sentence", await shows(owner, /Today: \d+ visits? by (a person|people)\./));
    await owner.screenshot({ path: path.join(OUT, "alert-history.png") });
    await owner.locator("li:has(.shot) button", { hasText: "That was wrong" }).first().click();
    check(S, "that was wrong makes the camera stricter", (await shows(owner, "This camera is now a bit stricter.")) && (await kitchen())?.strict?.person === 1);
    const id = (await kitchen()).id;
    await owner.goto(`${srv.base}/cameras/${id}`);
    await owner.getByRole("button", { name: "Back to normal" }).click();
    check(S, "  ... and it can go back to normal", !!(await waitFor(async () => !(await kitchen())?.strict, 10_000)));

    // more to watch for
    await owner.getByText("Change this camera").click();
    await owner.getByRole("checkbox", { name: "Cars" }).check();
    await owner.getByRole("button", { name: "Save this choice" }).click();
    const told = await waitFor(async () => (await kitchen())?.checks?.some((c) => c.type === "object" && c.params?.label === "car"), 60_000);
    const onPhone = await waitFor(() => phone.page.getByText(/a car/).count(), 90_000);
    check(S, "a camera can watch for cars as well", !!told && !!onPhone, `server ${!!told}, phone ${!!onPhone}: ${JSON.stringify((await kitchen())?.checks?.map((c) => c.id))}`);

    // an area drawn on the phone
    await phone.page.getByRole("button", { name: "Show picture and setup" }).click({ timeout: 60_000, noWaitAfter: true });
    await phone.page.getByRole("button", { name: "Watch one area only" }).click({ timeout: 60_000, noWaitAfter: true });
    await phone.page.getByRole("button", { name: "Door" }).click({ timeout: 60_000, noWaitAfter: true });
    const stage = phone.page.locator(".cam-stage");
    // not scrollIntoViewIfNeeded: it waits for two steady frames, which a busy software-rendered camera rarely gives
    await stage.evaluate((el) => el.scrollIntoView({ block: "center" }), null, { timeout: 60_000 });
    const box = await stage.boundingBox({ timeout: 60_000 });
    await phone.page.mouse.move(box.x + box.width * 0.2, box.y + box.height * 0.2);
    await phone.page.mouse.down();
    await phone.page.mouse.move(box.x + box.width * 0.8, box.y + box.height * 0.8, { steps: 4 });
    await phone.page.mouse.up();
    const area = await waitFor(async () => (await kitchen())?.areas?.find((a) => a.params?.name === "Door"), 30_000);
    check(S, "an area drawn on the phone is kept by the server", !!area, JSON.stringify((await kitchen())?.areas));
    await phone.page.screenshot({ path: path.join(OUT, "phone-area.png"), fullPage: true });
    await owner.goto(`${srv.base}/alerts/new`);
    check(S, "  ... and an alert can be about it", (await owner.locator('#thing option[value="area:Door"]').count()) === 1);
    await owner.goto(`${srv.base}/cameras/${id}`);
    await owner.getByText("Change this camera").click();
    await owner.getByRole("button", { name: "Remove", exact: true }).click();
    check(S, "  ... and removed from here, on the phone too", !!(await waitFor(async () => (await kitchen())?.areas?.length === 0, 15_000)) && !!(await waitFor(async () => (await phone.page.getByText("zone: Door").count()) === 0, 30_000)));

    // the daily summary
    await owner.goto(`${srv.base}/settings`);
    await owner.getByRole("checkbox", { name: /Daily summary/ }).check();
    check(S, "the daily summary can be switched on", await shows(owner, "You get it every day at 21:00."));
    check(S, "  ... and Settings says how many photos are kept", await shows(owner, /alert photos? (is|are) kept here/));
    await owner.screenshot({ path: path.join(OUT, "alert-settings.png"), fullPage: true });
    await owner.getByRole("button", { name: /^Delete (it|them all)$/ }).click();
    check(S, "  ... and deletes them when asked", !!(await waitFor(async () => (await api("GET", "/api/settings")).json?.photos === 0, 10_000)));

    // removing the alert
    await owner.getByRole("tab", { name: "Alerts" }).click();
    await owner.getByRole("link", { name: /A person/ }).click();
    await owner.getByRole("button", { name: "Delete this alert" }).click();
    await owner.getByRole("button", { name: "Yes, delete it" }).click();
    check(S, "an alert can be deleted", (await shows(owner, "No alerts yet")) && !!(await waitFor(async () => !(await kitchen())?.photos, 10_000)));
    await owner.getByRole("tab", { name: "Cameras" }).click();
  } finally {
    await scene(phone, { mode: "flat", level: 0.55 }).catch(() => {});
    server.close();
  }
}

async function serve(browser) {
  const S = "server";
  const srv = new Serve(8810);
  const PW = "correct horse battery staple";
  const open = []; // contexts to close
  const pushService = new FakePushService();
  let owner;
  try {
    await srv.start();
    check(S, "setup link is printed on first start", true);

    // the owner sets up the account in the dashboard
    const octx = await browser.newContext({ viewport: { width: 900, height: 900 } });
    open.push(octx);
    await pushService.listen();
    await octx.grantPermissions(["notifications"], { origin: srv.base });
    await octx.addInitScript(fakeSubscription, pushService.sub);
    owner = await octx.newPage();
    const ownerErrors = [];
    owner.on("console", (m) => m.type() === "error" && ownerErrors.push(m.text()));
    owner.on("pageerror", (e) => ownerErrors.push(String(e)));
    owner.on("response", (r) => r.status() === 429 && console.log(`      throttled: ${new URL(r.url()).pathname}`));
    owner.on("dialog", (d) => d.accept());
    await owner.goto(srv.setupLink);
    check(S, "setup token is removed from the address bar", !owner.url().includes("#"), owner.url());
    await owner.fill("#name", "owner1");
    await owner.fill("#password", PW);
    await owner.getByRole("button", { name: "Create the owner account" }).click();
    check(S, "owner account is created and the dashboard opens", !!(await owner.getByRole("heading", { name: "Cameras", exact: true }).waitFor({ timeout: 10_000 }).then(() => true, () => false)));
    check(S, "the setup link works only once", (await fetch(`${srv.base}/api/setup`, { method: "POST", headers: { "X-CamHub": "1", "Content-Type": "application/json" }, body: JSON.stringify({ token: srv.setupLink.split("#")[1], name: "intruder", password: PW }) })).status === 403);

    // a brand-new server has nothing to list: every view must still open (this is where null lists break pages)
    for (const [label, p, heading] of VIEWS) {
      await openView(owner, label, p, heading);
      const v = await viewState(owner, label, heading);
      check(S, `fresh server: the ${label} view opens from its tab`, v.ok && new URL(owner.url()).pathname === p, v.detail);
    }
    // deep links: each address opens its view directly, survives a reload, and works with back/forward
    for (const [label, p, heading] of VIEWS) {
      await owner.goto(srv.base + p);
      const v = await viewState(owner, label, heading);
      await owner.reload();
      const again = await viewState(owner, label, heading);
      check(S, `deep link ${p} opens ${label}, also after a reload`, v.ok && again.ok && new URL(owner.url()).pathname === p, `${v.detail} | ${again.detail}`);
    }
    await owner.goto(srv.base + "/");
    await openView(owner, "History", "/events", "History");
    await openView(owner, "Settings", "/settings", "Settings");
    await owner.goBack();
    const back = await viewState(owner, "History", "History");
    await owner.goForward();
    const fwd = await viewState(owner, "Settings", "Settings");
    check(S, "the browser's back and forward buttons move between views", back.ok && fwd.ok, `${back.detail} | ${fwd.detail}`);
    const actx = await browser.newContext();
    open.push(actx);
    const anonPage = await actx.newPage();
    await anonPage.goto(srv.base + "/events");
    await anonPage.fill("#name", "owner1");
    await anonPage.fill("#password", PW);
    await anonPage.getByRole("button", { name: "Log in" }).click();
    const after = await viewState(anonPage, "History", "History");
    check(S, "a deep link asks for the login, then opens that view", after.ok && new URL(anonPage.url()).pathname === "/events", after.detail);
    check(S, "an unknown address is a 404", (await fetch(`${srv.base}/nope`)).status === 404);
    await owner.goto(srv.base + "/");

    // without a login nothing is readable, and every response carries the security headers
    const anon = await fetch(`${srv.base}/api/devices`);
    check(S, "no login: the camera list is refused", anon.status === 401);
    const pageRes = await fetch(`${srv.base}/mesh-camera-node/`);
    const csp = pageRes.headers.get("content-security-policy") ?? "";
    check(S, "the page is served with a strict CSP and nosniff", /default-src 'none'/.test(csp) && /wasm-unsafe-eval/.test(csp) && pageRes.headers.get("x-content-type-options") === "nosniff", csp);

    // add a camera from the dashboard, open its link on a "phone" with the fake camera
    const shows = (page, text, ms = 15_000) => page.getByText(text).first().waitFor({ timeout: ms }).then(() => true, () => false);
    const makeCode = async (name) => {
      await owner.goto(srv.base + "/cameras");
      await owner.getByRole("link", { name: "Add a camera" }).click();
      await owner.fill("#pname", name);
      await owner.getByRole("button", { name: "Show the code" }).click();
      await owner.getByText("Show the link").click({ timeout: 10_000 });
      return owner.locator(".link").first().innerText({ timeout: 10_000 });
    };
    await owner.goto(srv.base + "/cameras");
    const empty = (await shows(owner, "No cameras yet", 60_000)) && (await owner.getByRole("link", { name: "Add a camera" }).count()) === 1;
    check(S, "with no camera the first screen says so and offers one thing", empty, empty ? "" : (await owner.locator("#app").innerText()).replace(/\s+/g, " ").slice(0, 300));
    await owner.screenshot({ path: path.join(OUT, "server-empty.png") });
    const link = await makeCode("kitchen");
    check(S, "  ... and waits for the phone", await shows(owner, "Waiting for the phone…"));
    check(S, "the dashboard makes a one-time phone link", /\/mesh-camera-node\/#enroll=/.test(link), link);
    const phone = await newPage(browser, link, { label: S, routePhoto: true });
    open.push(phone.ctx);
    check(S, "enroll token is removed from the phone's address bar", !phone.page.url().includes("enroll="), phone.page.url());
    const online = await waitFor(async () => (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "kitchen" && d.online), 20_000);
    check(S, "the phone enrolls and connects over the WebSocket", !!online);
    check(S, "the dashboard says the phone connected and what to tap", (await shows(owner, "Phone connected.")) && (await shows(owner, /tap “Start camera”/)));
    await owner.screenshot({ path: path.join(OUT, "server-pairing.png") });
    await phone.page.screenshot({ path: path.join(OUT, "phone-start.png") });
    await phone.page.getByText("Start camera", { exact: false }).first().click({ timeout: 10_000 });
    const running = await waitFor(async () => (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "kitchen" && d.status === "running"), 90_000);
    if (!running) {
      // say why: the phone's own words and errors
      await phone.page.screenshot({ path: path.join(OUT, "phone-failure.png"), fullPage: true });
      const text = await phone.page.evaluate(() => `${document.body.innerText} | wanted=${localStorage.getItem("mesh-camera-node:on")}`);
      console.log("phone page:", text.replace(/\s+/g, " ").slice(0, 800), "| errors:", phone.errors.join(" ; ").slice(0, 1500));
    }
    check(S, "camera starts and the model loads (from this server)", !!running, running ? "" : phone.errors.join(" | ").slice(0, 600));
    await scene(phone, { mode: "flat", level: 0.55 });
    await phone.page.waitForTimeout(1500);
    await scene(phone, { mode: "person", x: 0.7 });
    const present = await waitFor(async () => (await apiIn(owner, "GET", "/api/events?limit=200")).json?.events?.find((e) => e.type === "event" && e.event?.type === "person_presence" && e.event?.state === "present" && e.device === "kitchen"), 40_000);
    check(S, "a person in view: person_presence PRESENT reaches the server history", !!present);
    check(S, "  ... and then that it is watching, with a way out", (await shows(owner, "kitchen is watching.")) && (await owner.getByRole("link", { name: "Done" }).isVisible()));
    check(S, "the phone says Watching and what it can see", (await shows(phone.page, /^Watching$/)) && (await shows(phone.page, "I can see someone", 30_000)));
    await phone.page.screenshot({ path: path.join(OUT, "phone-watching.png") });
    const roundTrip = async () => { const t = Date.now(); await phone.page.evaluate(() => 1); return Date.now() - t; };
    const busyBefore = await roundTrip();
    const t1 = Date.now();
    await phone.page.getByRole("button", { name: "Darken the screen" }).click({ noWaitAfter: true, timeout: 90_000 });
    const dark = await shows(phone.page, "Tap to light up the screen", 60_000);
    const darkenTook = Date.now() - t1;
    await phone.page.waitForTimeout(15_000);
    const busyDark = await roundTrip();
    const kit = (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "kitchen");
    const timing = `darkened in ${darkenTook} ms; page answers in ${busyBefore} ms before, ${busyDark} ms dark; last report ${Date.now() - kit?.last_seen} ms ago`;
    check(S, "the screen can be darkened while it goes on watching", dark && kit?.watching === true && Date.now() - kit.last_seen < 20_000, timing);
    console.log(timing);
    await phone.page.getByText("Tap to light up the screen").click({ noWaitAfter: true, timeout: 90_000 });
    check(S, "  ... and a tap brings it back", !!(await waitFor(async () => (await phone.page.getByText("Tap to light up the screen").count()) === 0, 60_000)));
    await owner.getByRole("tab", { name: "History" }).click();
    check(S, "the dashboard lists the event as a sentence", await shows(owner, "Someone appeared", 10_000));
    await owner.screenshot({ path: path.join(OUT, "server-history.png") });
    await owner.getByRole("tab", { name: "Cameras" }).click();

    // ---- unattended: what a phone on a shelf has to survive ----
    const kitchen = async () => (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "kitchen");
    const since = async (t, type) => (await apiIn(owner, "GET", "/api/events?limit=500")).json?.events?.find((e) => e.type === type && e.device === "kitchen" && e.t >= t);
    const isRunning = async (ms) => !!(await waitFor(async () => (await kitchen())?.status === "running", ms));

    await phone.page.reload();
    const resumed = await shows(phone.page, /^Watching$/, 90_000);
    check(S, "after a reload the camera starts again by itself", resumed && (await isRunning(10_000)));

    await phone.page.getByRole("button", { name: "Stop camera" }).click();
    check(S, "Stop camera stops it", !!(await waitFor(async () => (await kitchen())?.status === "idle", 10_000)));
    await phone.page.reload();
    const stays = await phone.page.getByRole("button", { name: "Start camera" }).waitFor({ timeout: 10_000 }).then(() => true, () => false);
    await phone.page.waitForTimeout(3000);
    check(S, "a stopped camera stays stopped after a reload", stays && (await kitchen())?.status === "idle");
    await phone.page.screenshot({ path: path.join(OUT, "phone-stopped.png") });
    await phone.page.getByRole("button", { name: "Start camera" }).click();
    check(S, "Start camera starts it again", await isRunning(60_000));

    // the camera dies under the page (another app takes it, the system revokes it)
    const trackId = () => phone.page.evaluate(() => document.querySelector("video")?.srcObject?.getVideoTracks?.()[0]?.id ?? null);
    await phone.page.waitForTimeout(2000);
    const dead = await trackId();
    let t0 = Date.now();
    await phone.page.evaluate(() => document.querySelector("video").srcObject.getTracks().forEach((t) => t.stop()));
    const fresh = await waitFor(async () => {
      const id = await trackId();
      return id && id !== dead;
    }, 25_000);
    check(S, "a dead camera is reopened without anyone touching the phone", !!fresh && (await isRunning(30_000)));
    check(S, "  ... and the server was told about the missing picture", !!(await since(t0, "device_status")));

    const withBattery = await waitFor(async () => (await kitchen())?.battery !== undefined, 15_000);
    check(S, "the phone reports its battery", !!withBattery, JSON.stringify(await kitchen()));
    check(S, "the dashboard says first that all is well", await shows(owner, "The camera is watching."));
    await owner.getByRole("link", { name: /kitchen/ }).click();
    check(S, "a camera has its own screen, with its battery in words", (await shows(owner, /\d+%, (not )?charging/)) && /\/cameras\/[A-Za-z0-9_-]+$/.test(owner.url()), owner.url());
    await owner.screenshot({ path: path.join(OUT, "server-camera.png") });

    // change what it looks for, then its name, from the dashboard
    await owner.getByText("Change this camera").click();
    await owner.getByRole("checkbox", { name: "Any movement" }).check();
    await owner.getByRole("button", { name: "Save this choice" }).click();
    check(S, "what a camera looks for can be changed from here", (await shows(owner, "Saved. The phone has been told.")) && !!(await waitFor(async () => (await kitchen())?.checks?.some((c) => c.type === "motion"), 15_000)));
    await owner.fill("#rename", "pantry");
    await owner.getByRole("button", { name: "Save the name" }).click();
    const t2 = Date.now();
    const took = (ok) => (ok ? `${Date.now() - t2} ms` : "never");
    const saved = took(await shows(owner, "Name saved.", 60_000));
    const onPhone = took(await shows(phone.page, /^pantry$/, 60_000));
    const renameWatchMs = took(await waitFor(async () => (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "pantry" && d.watching), 60_000));
    const renamed = `saved ${saved}; phone shows it ${onPhone}; watching again ${renameWatchMs}`;
    check(S, "a camera can be renamed, and the phone takes the new name", !renamed.includes("never"), renamed);
    console.log(renamed);
    await owner.fill("#rename", "kitchen");
    await owner.getByRole("button", { name: "Save the name" }).click();
    check(S, "  ... and back again", !!(await waitFor(async () => (await kitchen())?.watching, 30_000)));

    // alerts can be paused while the phone is being moved
    await owner.getByRole("button", { name: "Pause alerts for 1 hour" }).click();
    check(S, "alerts can be paused for an hour", !!(await waitFor(async () => (await kitchen())?.paused_until > Date.now() + 3_500_000, 10_000)));
    await owner.getByRole("button", { name: "Turn alerts back on" }).click();
    check(S, "  ... and turned back on", !!(await waitFor(async () => (await kitchen())?.paused_until === undefined, 10_000)));
    await owner.goto(srv.base + "/cameras");

    // ---- notifications ----
    await owner.reload();
    check(S, "the first screen offers notifications, and can be put off", (await shows(owner, "Get a message when a camera stops")) && (await owner.getByRole("button", { name: "Not now" }).count()) === 1);
    await owner.getByRole("button", { name: "Turn on notifications" }).click();
    check(S, "one tap turns notifications on", await shows(owner, "This device is told when a camera stops watching."));
    const serverKey = (await apiIn(owner, "GET", "/api/push")).json?.key;
    const usedKey = await owner.evaluate(() => localStorage.getItem("e2e-sub"));
    check(S, "  ... subscribing with this server's key", !!serverKey && Buffer.from(usedKey ?? "", "base64").toString("base64url") === serverKey);
    await owner.getByRole("button", { name: "Send a test" }).click();
    const test = await waitFor(() => pushService.got.find((g) => g.message?.title === "Notifications work" || g.error), 10_000);
    check(S, "Send a test arrives, decrypts and is signed by the server", !!test && !test.error && test.signed && test.key === serverKey && test.claims.aud === `http://127.0.0.1:${PUSH_PORT}` && test.headers["content-encoding"] === "aes128gcm", JSON.stringify(test?.error ?? test?.claims));
    check(S, "  ... and the dashboard says it was sent", await shows(owner, /Test sent/));
    await owner.screenshot({ path: path.join(OUT, "server-notify.png") });
    await owner.getByRole("tab", { name: "Settings" }).click();
    await owner.reload();
    check(S, "notifications stay on after a reload", await shows(owner, "This device is told when a camera stops watching."));
    await owner.getByRole("tab", { name: "Cameras" }).click();

    // the camera goes away: after the grace period the server says so; when it returns, it says that too
    t0 = Date.now();
    await phone.page.close();
    const lost = await waitFor(() => since(t0, "camera_lost"), 30_000);
    check(S, "a camera that goes away raises camera_lost after the grace period", !!lost && lost.t - t0 >= 7_000 && lost.detail === "the phone is offline", JSON.stringify(lost));
    check(S, "the dashboard says first that the camera is not watching", (await shows(owner, "The camera is not watching.")) && (await shows(owner, /Stopped .* · The phone is offline/)));
    await owner.screenshot({ path: path.join(OUT, "server-blind.png") });
    await owner.emulateMedia({ colorScheme: "dark" });
    await owner.setViewportSize({ width: 390, height: 844 });
    await owner.screenshot({ path: path.join(OUT, "server-blind-narrow-dark.png") });
    await owner.emulateMedia({ colorScheme: "light" });
    await owner.setViewportSize({ width: 900, height: 900 });
    t0 = Date.now();
    const again = await phone.ctx.newPage();
    again.on("pageerror", (e) => phone.errors.push(`pageerror: ${e.message}`));
    again.on("console", (m) => m.type() === "error" && !/net::ERR_FAILED/.test(m.text()) && phone.errors.push(`console: ${m.text()}`));
    await again.route("**/__fx/person.jpg", (r) => r.fulfill({ body: fs.readFileSync(path.join(FX_DIR, "person.jpg")), contentType: "image/jpeg" }));
    await again.goto(`${srv.base}/mesh-camera-node/`);
    phone.page = again;
    check(S, "reopening the page brings the camera back and raises camera_back", !!(await waitFor(() => since(t0, "camera_back"), 90_000)));
    check(S, "  ... and the dashboard says it is watching again", await shows(owner, "The camera is watching."));
    const lostPush = pushService.got.find((g) => g.t >= lost?.t - 500 && g.message?.title === "kitchen is not watching");
    check(S, "the lost camera is sent as a notification, with why", !!lostPush && lostPush.signed && lostPush.message.body === "The phone is offline." && lostPush.message.alert === true && lostPush.headers.urgency === "high", JSON.stringify(lostPush?.message));
    const backPush = await waitFor(() => pushService.got.find((g) => g.message?.title === "kitchen is watching again"), 10_000);
    check(S, "  ... and its return replaces it", !!backPush && !!lostPush && backPush.message.tag === lostPush.message.tag && backPush.headers.topic === lostPush.headers.topic && !backPush.message.alert, JSON.stringify(backPush?.message));
    check(S, "  ... one of each, not a stream", pushService.got.filter((g) => g.message?.title?.startsWith("kitchen")).length === 2, pushService.got.map((g) => g.message?.title).join(" | "));

    // the real service worker shows what arrives
    const shownNote = await serviceWorkerShows(srv.base, lostPush?.message ?? {});
    check(S, "the service worker shows the notification", shownNote?.title === "kitchen is not watching" && shownNote.body === "The phone is offline.", JSON.stringify(shownNote));
    const dm = await fetch(`${srv.base}/app.webmanifest`);
    check(S, "the dashboard can be installed (manifest, icon, service worker)", dm.headers.get("content-type") === "application/manifest+json" && (await dm.json()).display === "standalone" && (await fetch(`${srv.base}/icon-192.png`)).ok && /javascript/.test((await fetch(`${srv.base}/sw.js`)).headers.get("content-type") ?? ""));

    await alertFlows({ S, srv, owner, phone, pushService, shows, kitchen });

    await owner.getByRole("tab", { name: "History" }).click();
    check(S, "History lists both", (await shows(owner, "Stopped watching: the phone is offline")) && (await shows(owner, "Watching again")));
    await owner.getByRole("tab", { name: "Settings" }).click();
    await owner.getByRole("button", { name: "Turn off" }).click();
    const off = await shows(owner, "This device is not told when a camera stops watching.");
    const gone = await apiIn(owner, "POST", "/api/push/test", { endpoint: pushService.sub.endpoint });
    check(S, "Turn off stops them, here and on the server", off && gone.status === 404, `${gone.status}`);

    // installable, and a link can be pasted where the installed app has its own storage
    const man = await fetch(`${srv.base}/mesh-camera-node/manifest.webmanifest`);
    const manifest = man.ok ? await man.json() : null;
    const icons = await Promise.all((manifest?.icons ?? []).map((i) => fetch(`${srv.base}/mesh-camera-node/${i.src}`)));
    check(S, "the camera page can be installed (manifest and icons)", man.headers.get("content-type") === "application/manifest+json" && manifest?.display === "standalone" && icons.length === 2 && icons.every((r) => r.ok && r.headers.get("content-type") === "image/png"), man.headers.get("content-type"));
    const porch = (await apiIn(owner, "POST", "/api/device-invites", { name: "porch" })).json;
    const installed = await newPage(browser, `${srv.base}/mesh-camera-node/`, { label: S, routePhoto: true });
    open.push(installed.ctx);
    await installed.page.getByLabel("Paste your phone link").fill("not a link");
    await installed.page.getByRole("button", { name: "Connect" }).click();
    check(S, "a wrong link is explained", await shows(installed.page, /That is not a phone link/, 5_000));
    await installed.page.screenshot({ path: path.join(OUT, "phone-paste.png") });
    await installed.page.getByLabel("Paste your phone link").fill(porch.link);
    await installed.page.getByRole("button", { name: "Connect" }).click();
    const porchUp = await waitFor(async () => (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "porch" && d.online), 20_000);
    check(S, "pasting the phone link connects the phone", !!porchUp);
    if (porchUp) await apiIn(owner, "DELETE", `/api/devices/${porchUp.id}`);
    await installed.ctx.close();

    // nothing third-party was contacted by the phone page
    const foreign = phone.requests.filter((u) => !u.startsWith(srv.base) && !u.startsWith("data:") && !u.startsWith("blob:"));
    check(S, "the phone page contacts only this server", foreign.length === 0, foreign.slice(0, 5).join(", "));
    check(S, "the phone page has no console or CSP errors", phone.errors.filter((e) => !/Failed to load resource/.test(e)).length === 0, phone.errors.slice(0, 3).join(" | "));

    // closing the phone shows as offline within seconds, not after the mesh's 30 s timeout
    const closedAt = Date.now();
    await phone.ctx.close();
    const offline = await waitFor(async () => (await apiIn(owner, "GET", "/api/events?limit=200")).json?.events?.find((e) => e.type === "device_offline" && e.device === "kitchen" && e.t >= closedAt - 500), 12_000);
    check(S, "closing the phone reports device_offline within seconds", !!offline && Date.now() - closedAt < 12_000, `${Date.now() - closedAt} ms`);

    // a new code moves a camera to another phone
    const hallLink = await makeCode("hall");
    const phone2 = await newPage(browser, hallLink, { label: S, routePhoto: true });
    open.push(phone2.ctx);
    const hallNow = async () => (await apiIn(owner, "GET", "/api/devices")).json?.devices?.find((d) => d.name === "hall");
    check(S, "a second phone connects", !!(await waitFor(async () => (await hallNow())?.online, 20_000)));
    const hallId = (await hallNow()).id;
    await owner.goto(`${srv.base}/cameras/${hallId}`);
    await owner.getByText("Change this camera").click();
    await owner.getByRole("button", { name: "Show a new code" }).click();
    await owner.getByText("Show the link").click({ timeout: 10_000 });
    const moved = await owner.locator(".link").first().innerText({ timeout: 10_000 });
    const phone3 = await newPage(browser, moved, { label: S, routePhoto: true });
    open.push(phone3.ctx);
    check(S, "a new code moves the camera to another phone", !!(await waitFor(async () => (await hallNow())?.online && (await hallNow())?.id === hallId, 20_000)));
    const told = (page) => page.getByText(/disconnected from camhub/).first().waitFor({ timeout: 12_000 }).then(() => true, () => false);
    check(S, "  ... and the old phone is told and stops", await told(phone2.page));

    // removing asks first, then cuts the phone off
    await owner.goto(`${srv.base}/cameras/${hallId}`);
    await owner.getByText("Change this camera").click();
    await owner.getByRole("button", { name: "Remove camera" }).click();
    const asked = await shows(owner, "This cannot be undone.");
    await owner.getByRole("button", { name: "Yes, remove it" }).click();
    check(S, "the owner removes the camera after being asked", asked && !!(await waitFor(async () => !(await hallNow()), 10_000)));
    check(S, "  ... and its phone is told and stops", await told(phone3.page));

    // a viewer: sees cameras, cannot change anything
    const inv = await apiIn(owner, "POST", "/api/user-invites", { role: "viewer" });
    const vctx = await browser.newContext();
    open.push(vctx);
    const viewer = await vctx.newPage();
    await viewer.goto(inv.json.link);
    await viewer.fill("#name", "viewer1");
    await viewer.fill("#password", PW);
    await viewer.getByRole("button", { name: "Create my account" }).click();
    check(S, "an invited viewer can join and see the cameras", !!(await viewer.getByRole("heading", { name: "Cameras", exact: true }).waitFor({ timeout: 10_000 }).then(() => true, () => false)));
    await viewer.getByRole("tab", { name: "Settings" }).click();
    check(S, "the viewer has no admin rows and cannot add a camera", (await shows(viewer, "Signed in as viewer1.")) && (await viewer.locator('a.item[href="/people"]').count()) === 0 && (await viewer.locator('a[href="/cameras/add"]').count()) === 0);
    await viewer.goto(srv.base + "/events");
    const vev = await viewState(viewer, "History", "History");
    check(S, "the viewer can open the History deep link", vev.ok, vev.detail);
    await viewer.goto(srv.base + "/people");
    const vpp = await viewState(viewer, "Cameras", "Cameras");
    check(S, "an owner-only address shows a viewer the cameras instead", vpp.ok && new URL(viewer.url()).pathname === "/cameras", vpp.detail);
    const vp = await apiIn(viewer, "POST", "/api/device-invites", { name: "sneaky" });
    const vu = await apiIn(viewer, "GET", "/api/users");
    check(S, "the viewer is refused when changing things (403)", vp.status === 403 && vu.status === 403, `${vp.status} ${vu.status}`);
    check(S, "the same invite link cannot be used twice", (await fetch(`${srv.base}/api/join`, { method: "POST", headers: { "X-CamHub": "1", "Content-Type": "application/json" }, body: JSON.stringify({ token: inv.json.link.split("#")[1], name: "viewer2", password: PW }) })).status === 403);

    // a login from another site's form (no X-CamHub header) is refused
    const csrf = await fetch(`${srv.base}/api/login`, { method: "POST", headers: { "Content-Type": "application/json", Origin: "https://evil.example" }, body: JSON.stringify({ name: "owner1", password: PW }) });
    check(S, "a cross-site login attempt is refused", csrf.status === 403);
    const audit = (await apiIn(owner, "GET", "/api/audit?limit=100")).json?.audit?.map((a) => a.action) ?? [];
    check(S, "the activity log recorded setup, enrollment and removal", ["account_created", "device_enrolled", "device_revoked"].every((a) => audit.includes(a)), audit.join(","));
    check(S, "the dashboard had no console errors", ownerErrors.filter((e) => !/status of 4\d\d|Failed to load resource/.test(e)).length === 0, ownerErrors.slice(0, 3).join(" | "));
    await owner.screenshot({ path: path.join(OUT, "server-dashboard.png") });

    // logging out stops this device's notifications
    await owner.goto(srv.base + "/settings");
    await owner.getByRole("button", { name: "Turn on notifications" }).click();
    const on = await shows(owner, "This device is told when a camera stops watching.");
    await owner.getByRole("button", { name: "Log out" }).click();
    await owner.fill("#name", "owner1");
    await owner.fill("#password", PW);
    await owner.getByRole("button", { name: "Log in" }).click();
    await owner.getByRole("heading", { name: "Cameras", exact: true }).waitFor({ timeout: 10_000 });
    const left = await apiIn(owner, "POST", "/api/push/test", { endpoint: pushService.sub.endpoint });
    check(S, "logging out turns this device's notifications off", on && left.status === 404, `${on} ${left.status}`);
  } catch (e) {
    check(S, "scenario ran", false, String(e?.stack ?? e));
    await owner?.screenshot({ path: path.join(OUT, "server-failure.png") }).catch(() => {});
  } finally {
    for (const c of open) await c.close().catch(() => {});
    fs.writeFileSync(path.join(OUT, "serve.log"), srv.logLines.join("\n"));
    srv.stop();
    pushService.stop();
  }
}

// ---- main ------------------------------------------------------------------------------------
const scenarios = { detection, password, consume, serve };
const server = process.env.PAGE_URL ? null : await startStatic();
const browser = await chromium.launch({
  chromiumSandbox: false, // inside a container
  args: ["--disable-dev-shm-usage", "--disable-features=WebRtcHideLocalIpsWithMdns", "--autoplay-policy=no-user-gesture-required", "--use-fake-ui-for-media-stream"],
});
log(`page: ${PAGE_URL}`);
for (const [name, fn] of Object.entries(scenarios)) {
  if (ONLY.length && !ONLY.includes(name)) continue;
  log(`--- ${name}`);
  await fn(browser);
}
await browser.close();
server?.close();
const failed = results.filter((r) => !r.ok);
fs.writeFileSync(path.join(OUT, "report.json"), JSON.stringify({ at: new Date().toISOString(), page: PAGE_URL, results }, null, 1));
console.log(`\n${results.length - failed.length}/${results.length} checks passed${failed.length ? `, ${failed.length} FAILED` : ""}`);
process.exit(failed.length ? 1 : 0);
