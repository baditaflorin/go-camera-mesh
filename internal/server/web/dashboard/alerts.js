// Alerts: "when this camera sees that, do this", Home and Away, the actions they can switch on, and the
// daily summary. Uses the helpers in app.js.
"use strict";

const THINGS = { person: "a person", car: "a car", dog: "a dog", cat: "a cat", bicycle: "a bicycle", bird: "a bird", motion: "movement" };
const SAY = "Hello, you are on camera";

// The word a rule uses, in words. label is what a drawn area watches for, when it is not people.
function thingName(thing, label) {
  const [kind, name] = String(thing).split(/:(.*)/s);
  const who = label && label !== "person" ? `a ${label}` : "someone";
  if (name !== undefined) return kind === "line" ? `${who} crossing ${name}` : `${who} in ${name}`;
  return THINGS[thing] || thing;
}

const myZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone || "";

// One switch for all detection alerts. A camera that stops is told either way.
function modeSwitch(home, done) {
  const owner = me.role === "owner";
  const err = errorLine();
  const option = (value, label) => el("button", { type: "button", "aria-pressed": String(home === value), disabled: !owner, onclick: async () => {
    if (home === value) return;
    try { await api("PUT", "/api/mode", { home: value }); await done(); }
    catch (x) { err.textContent = capital(x.message); }
  } }, label);
  return el("div", { class: "card mode" },
    el("div", { class: "segmented", role: "group", "aria-label": "Home or away" }, option(true, "Home"), option(false, "Away")),
    el("p", { class: "muted" }, home ? "Alerts are quiet while you are home." : "Alerts are on."), err);
}

// ---- the list ----

function ruleWords(r, cameras, actionNames) {
  const camera = r.camera_id ? (cameras.find((c) => c.id === r.camera_id) || {}).name || "a camera" : "any camera";
  const does = [];
  if (r.notify) does.push("tell me");
  if (r.photo) does.push("take a photo");
  if (r.beep) does.push("beep");
  if (r.say) does.push("speak");
  if (r.action_id) does.push(actionNames.get(r.action_id) || "call an action");
  const bits = [capital(does.join(", "))];
  if (r.from) bits.push(`${r.from}–${r.to}`);
  if (!r.only_away) bits.push("also at home");
  if (r.off) bits.unshift("Off");
  return { title: `${capital(thingName(r.thing))} · ${camera}`, line: bits.join(" · ") };
}

async function alerts(body, current) {
  const owner = me.role === "owner";
  const area = el("div", {});
  const load = async () => {
    const [{ rules }, devices, set, list] = await Promise.all([
      api("GET", "/api/rules"), devicesNow(), api("GET", "/api/settings"), owner ? api("GET", "/api/actions") : { actions: [] },
    ]);
    const names = new Map(list.actions.map((a) => [a.id, a.name]));
    const rows = rules.map((r) => {
      const w = ruleWords(r, devices, names);
      const inside = el("span", { class: "grow" }, el("strong", {}, w.title), el("small", {}, w.line));
      return el("li", {}, owner ? link(`/alerts/${encodeURIComponent(r.id)}`, { class: "item" }, inside, icon("chevron", "faint")) : el("div", { class: "item" }, inside));
    });
    const add = owner && devices.length ? link("/alerts/new", { class: `btn wide ${rules.length ? "" : "primary"}` }, icon("plus"), "Add an alert") : "";
    const nodes = rules.length
      ? [modeSwitch(set.home, load), rules.some((r) => r.notify && !r.off) ? notifyCard(true) : "", el("ul", { class: "group" }, rows), add]
      : [el("div", { class: "empty" }, icon("alerts", "big"), el("h2", {}, "No alerts yet"),
        el("p", {}, devices.length ? "You are told when a camera stops. Add an alert to hear about people, cars or pets too." : "Add a camera first.")), add];
    if (current()) area.replaceChildren(...nodes);
  };
  await load();
  if (current()) body.append(...heading("Alerts"), area);
}

// ---- one alert ----

async function alertForm(body, current, id) {
  const fresh = id === "new";
  const [{ rules }, devices, { actions: list }] = await Promise.all([api("GET", "/api/rules"), devicesNow(), api("GET", "/api/actions")]);
  if (!current()) return;
  const rule = fresh ? { thing: "person", notify: true, only_away: true, every_min: 5 } : rules.find((r) => r.id === id);
  if (!rule) {
    body.append(...heading("Alert", ["/alerts", "Alerts"]), el("p", {}, "This alert is not here any more."));
    return;
  }

  const select = (name, options, value) => el("select", { id: name }, options.map(([v, label]) => el("option", { value: v, selected: v === value }, label)));
  const tick = (name, label, hint, checked) => {
    const input = el("input", { type: "checkbox", id: name, checked: !!checked });
    return [input, el("label", { class: "choice" }, input, el("span", {}, el("strong", {}, label), hint ? el("small", {}, hint) : ""))];
  };

  const camera = select("camera", [["", "Any camera"], ...devices.map((d) => [d.id, d.name])], rule.camera_id || "");
  const thing = el("select", { id: "thing" });
  // areas and lines exist only on the cameras they were drawn on
  const things = () => {
    const chosen = thing.value || rule.thing;
    const spots = devices.filter((d) => !camera.value || d.id === camera.value).flatMap((d) => d.areas)
      .filter((c) => c.type === "zone" || c.type === "line_crossing")
      .map((c) => `${c.type === "zone" ? "area" : "line"}:${c.params.name}`);
    const all = [...new Set([...Object.keys(THINGS), ...spots, rule.thing])];
    thing.replaceChildren(...all.map((t) => el("option", { value: t }, capital(thingName(t)))));
    thing.value = all.includes(chosen) ? chosen : "person";
  };
  camera.addEventListener("change", things);
  things();

  const [notify, notifyRow] = tick("notify", "Tell me", "A notification on your phone or computer.", rule.notify);
  const [photo, photoRow] = tick("photo", "Add a photo", "One small picture leaves the camera phone and is kept on your camhub for 7 days.", rule.photo);
  const [beep, beepRow] = tick("beep", "Beep on that camera", "", rule.beep);
  const [speak, speakRow] = tick("speak", "Say something on that camera", "", !!rule.say);
  const say = el("input", { id: "say", maxlength: 80, value: rule.say || SAY, "aria-label": "What it says", hidden: !rule.say });
  speak.addEventListener("change", () => { say.hidden = !speak.checked; });
  const act = list.length ? select("act", [["", "Do not call anything"], ...list.map((a) => [a.id, a.name])], rule.action_id || "") : null;

  const from = el("input", { id: "from", type: "time", value: rule.from || "" });
  const to = el("input", { id: "to", type: "time", value: rule.to || "" });
  const [alsoHome, homeRow] = tick("home", "Also when we are home", "", !rule.only_away);
  const every = select("every", [[1, "1 minute"], [5, "5 minutes"], [15, "15 minutes"], [60, "1 hour"]]
    .concat([1, 5, 15, 60].includes(rule.every_min) ? [] : [[rule.every_min, `${rule.every_min} minutes`]]).map(([v, l]) => [String(v), l]), String(rule.every_min));
  const [on, onRow] = tick("on", "Switched on", "", !rule.off);

  const err = errorLine();
  const form = el("form", { onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    const send = {
      camera_id: camera.value, thing: thing.value, from: from.value, to: to.value, tz: from.value ? myZone() : "",
      only_away: !alsoHome.checked, notify: notify.checked, photo: photo.checked, beep: beep.checked,
      say: speak.checked ? say.value.trim() : "", action_id: act ? act.value : "", every_min: Number(every.value), off: !on.checked,
    };
    try {
      await (fresh ? api("POST", "/api/rules", send) : api("PUT", `/api/rules/${encodeURIComponent(id)}`, send));
      go("/alerts");
    } catch (x) { err.textContent = capital(x.message); }
  } },
    el("div", { class: "card" },
      el("label", { for: "camera", class: "big" }, "When"), camera,
      el("label", { for: "thing", class: "big" }, "sees"), thing,
      el("p", { class: "hint" }, "For only the driveway or a gate, draw it on that phone first: it then appears here.")),
    el("div", { class: "card" }, el("p", { class: "big" }, "Then"), notifyRow, photoRow, beepRow, speakRow, say,
      act ? [el("label", { for: "act" }, "Call"), act] : el("p", { class: "hint" }, link("/actions", {}, "Add an action"), " to switch on a light or tell another program.")),
    el("details", { class: "card", open: !!rule.from || !rule.only_away || rule.off }, el("summary", {}, "When and how often"),
      el("div", { class: "times" }, el("label", {}, "Only from", from), el("label", {}, "until", to)),
      el("p", { class: "hint" }, "Leave both empty for any time."),
      homeRow,
      el("label", { for: "every" }, "At most once every"), every,
      fresh ? "" : onRow),
    err,
    el("button", { class: "primary wide", type: "submit" }, "Save the alert"));

  const remove = el("div", {});
  const ask = () => remove.replaceChildren(el("button", { type: "button", class: "danger wide", onclick: () => remove.replaceChildren(
    el("p", { class: "big" }, "Delete this alert?"),
    el("div", { class: "row" },
      action("Yes, delete it", async () => { await api("DELETE", `/api/rules/${encodeURIComponent(id)}`); go("/alerts"); }, { class: "danger" }, err),
      el("button", { type: "button", onclick: ask }, "Keep it"))) }, "Delete this alert"));
  if (!fresh) ask();

  body.append(...heading(fresh ? "New alert" : "Change alert", ["/alerts", "Alerts"]), form, remove);
}

// ---- actions ----

async function actions(body) {
  const { actions: list } = await api("GET", "/api/actions");
  const err = errorLine();
  const note = el("p", { class: "saved", role: "status" });
  const name = el("input", { id: "aname", maxlength: 40, required: true, placeholder: "porch light", autocomplete: "off" });
  const address = el("input", { id: "aurl", type: "url", maxlength: 1024, required: true, placeholder: "https://…", autocomplete: "off", spellcheck: "false" });
  body.append(...heading("Actions", ["/settings", "Settings"]),
    el("p", { class: "muted" }, "A web address camhub calls when an alert fires. In Home Assistant: make an automation that starts from a webhook, and paste its address here."),
    list.length ? el("ul", { class: "group" }, list.map((a) => el("li", { class: "item" },
      el("span", { class: "grow" }, el("strong", {}, a.name), el("small", {}, a.host)),
      action("Test", async () => { note.textContent = ""; await api("POST", `/api/actions/${encodeURIComponent(a.id)}/test`); note.textContent = `${a.name} answered.`; }, {}, err),
      action("Delete", async () => { if (!confirm(`Delete ${a.name}? Alerts that call it stop doing so.`)) return; await api("DELETE", `/api/actions/${encodeURIComponent(a.id)}`); main(); }, { class: "danger" }, err)))) : "",
    note, err,
    el("form", { class: "card", onsubmit: async (e) => {
      e.preventDefault();
      err.textContent = note.textContent = "";
      try { await api("POST", "/api/actions", { name: name.value.trim(), url: address.value.trim() }); main(); }
      catch (x) { err.textContent = capital(x.message); }
    } }, el("label", { for: "aname", class: "big" }, "Name"), name, el("label", { for: "aurl", class: "big" }, "Address"), address,
    el("p", { class: "hint" }, "It must start with https:// and be reachable from the internet."),
    el("button", { class: "primary wide", type: "submit" }, "Add the action")));
}

// ---- in Settings ----

function summaryCard(set) {
  const err = errorLine();
  const saved = el("p", { class: "saved", role: "status" });
  const on = el("input", { type: "checkbox", id: "summary", checked: !!set.summary_at });
  const at = el("input", { type: "time", id: "summary-at", value: set.summary_at || "21:00", "aria-label": "Time of the daily summary", hidden: !set.summary_at });
  const save = async () => {
    err.textContent = saved.textContent = "";
    at.hidden = !on.checked;
    try {
      await api("PUT", "/api/summary-settings", { at: on.checked ? at.value || "21:00" : "", tz: myZone() });
      saved.textContent = on.checked ? `You get it every day at ${at.value || "21:00"}.` : "No daily summary.";
    } catch (x) { err.textContent = capital(x.message); }
  };
  on.addEventListener("change", save);
  at.addEventListener("change", save);
  return el("div", { class: "card" },
    el("label", { class: "choice plain" }, on, el("span", {}, el("strong", {}, "Daily summary"), el("small", {}, "One notification a day: what the cameras saw."))),
    at, saved, err);
}

function photosCard(n) {
  const err = errorLine();
  return el("div", { class: "card" }, el("p", {}, `${n} alert ${n === 1 ? "photo is" : "photos are"} kept here, for up to 7 days.`),
    action(n === 1 ? "Delete it" : "Delete them all", async () => {
      if (!confirm("Delete the alert photos? This cannot be undone.")) return;
      await api("DELETE", "/api/photos");
      main();
    }, { class: "danger wide" }, err), err);
}
