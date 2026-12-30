// The web console. It asks the machine for its state every second and changes
// what is different in the page.
import { machinePage } from "./machine.js";
import { editPage, runPage } from "./run.js";
import { storagePage } from "./storage.js";
import { Terminal } from "./terminal.js";

const root = document.createElement("div");
root.id = "app";
document.body.append(root);

/** h makes an element. Text from the machine only gets into the page as text. */
function h(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (key.startsWith("on")) node.addEventListener(key.slice(2), value);
    else if (value === true) node.setAttribute(key, "");
    else if (value !== false && value !== undefined) node.setAttribute(key, value);
  }
  node.append(...children.flat().filter((c) => c !== undefined && c !== null && c !== false));
  return node;
}
const set = (node, text) => { if (node.textContent !== text) node.textContent = text; };

// The machine

let session = "";
try { session = sessionStorage.getItem("session") || ""; } catch { /* not kept over a reload */ }
function keep(id) {
  session = id;
  try { if (id) sessionStorage.setItem("session", id); else sessionStorage.removeItem("session"); } catch { /* see above */ }
}

class Refusal extends Error {
  constructor(code, text) { super(text); this.code = code; }
}

async function call(method, path, body, options = {}) {
  const r = await fetch(`/api/${path}`, { method, body, headers: { Authorization: `Session ${session}` }, ...options });
  if (r.ok) return r;
  const text = (await r.text()).trim();
  if (r.status === 401) { keep(""); show(); }
  throw new Refusal(r.status, text);
}

/** send is a call with a file. It says how far it is. */
function send(method, path, file, progress) {
  return new Promise((done, fail) => {
    const r = new XMLHttpRequest();
    r.open(method, `/api/${path}`);
    r.setRequestHeader("Authorization", `Session ${session}`);
    r.upload.onprogress = (e) => { active = true; progress(e.total ? e.loaded / e.total : 0); };
    r.onerror = () => fail(new Error("the connection is lost"));
    r.onload = () => {
      if (r.status === 200) return done();
      if (r.status === 401) { keep(""); show(); }
      fail(new Refusal(r.status, r.responseText.trim()));
    };
    r.send(file);
  });
}
const say = (e) => (e instanceof Refusal ? e.message : "The machine does not answer.");

let live = null; // the last answer
let away = false; // the machine does not answer
const use = new Map(); // name -> {id, cpu, stamp, list}, how busy each workload was
const kept = 120;

/** share is how much of the CPUs that it may use a workload does use. */
const share = (u, w) => Math.min(1, u.now / Math.max(1, w.cpus));

function measure() {
  const names = new Set();
  for (const w of live.workloads) {
    names.add(w.name);
    const u = use.get(w.name) || { list: [], now: 0 };
    use.set(w.name, u);
    if (u.id === w.id && live.stamp_ms > u.stamp) {
      u.now = Math.max(0, w.cpu_ms - u.cpu) / (live.stamp_ms - u.stamp); // CPUs
      u.list.push(share(u, w));
      if (u.list.length > kept) u.list.shift();
    } else if (u.id !== w.id) u.now = 0;
    if (w.state !== "running") u.now = 0;
    Object.assign(u, { id: w.id, cpu: w.cpu_ms, stamp: live.stamp_ms });
  }
  for (const name of use.keys()) if (!names.has(name)) use.delete(name);
}

// Whether somebody did something since the last look. Only that keeps the
// session, and not that the page is open.
let active = false;
for (const kind of ["pointerdown", "keydown", "input", "wheel"]) document.addEventListener(kind, () => { active = true; }, { capture: true, passive: true });

let timer;
async function look() {
  clearTimeout(timer);
  if (!session) return;
  const was = active;
  active = false;
  try {
    const headers = { Authorization: `Session ${session}`, ...(was && { Active: "yes" }) };
    const next = await (await call("GET", "live", undefined, { headers, signal: AbortSignal.timeout(8000) })).json();
    away = false;
    if (!live || next.stamp_ms !== live.stamp_ms) {
      live = next;
      measure();
    }
  } catch (e) {
    if (e instanceof Refusal && e.code === 401) return;
    active ||= was;
    away = true;
  }
  page?.update?.();
  clearTimeout(timer);
  timer = setTimeout(look, document.hidden ? 15000 : 1000);
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) look(); });

async function change(name, action) {
  try {
    await call("POST", `workload/${encodeURIComponent(name)}/${action}`);
    problem("");
  } catch (e) {
    problem(say(e));
  }
  look();
}

// Words

const kinds = { container: "container", compose: "Compose project", vm: "virtual machine", process: "process" };
function what(w) {
  if (w.kind === "compose") return `Compose project, ${w.services?.length || 0} services`;
  return [kinds[w.kind], w.program].filter(Boolean).join(", ");
}
function bytes(n) {
  for (const [unit, size] of [["TB", 1e12], ["GB", 1e9]]) if (n >= size) return `${(n / size).toFixed(n < 100 * size ? 1 : 0)} ${unit}`;
  return `${Math.round(n / 1e6)} MB`;
}
/** size is for files, which can be small. */
const size = (n) => (n < 1000 ? `${n} B` : n < 1e6 ? `${(n / 1e3).toFixed(n < 1e5 ? 1 : 0)} KB` : bytes(n));
function span(s) {
  for (const [unit, size] of [["day", 86400], ["hour", 3600], ["minute", 60]]) {
    const n = Math.floor(s / size);
    if (n >= 1) return `${n} ${unit}${n > 1 ? "s" : ""}`;
  }
  return "less than a minute";
}
const percent = (n) => `${Math.round(n * 100)}%`;
function reach(w) {
  if (w.address) return `${w.address}, own address`;
  return (w.ports || w.settings?.ports || []).map((p) => {
    const end = `${p.host}${p.protocol === "udp" ? "/udp" : ""}`;
    return p.ip === "127.0.0.1" ? `${end}, this machine only` : `:${end}`;
  }).join(", ") || "no ports";
}

// Pictures

/** wave draws use as blocks, like the cells of the display. */
function wave(columns, rows) {
  const node = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  const before = path.cloneNode(); // the time that nobody measured
  before.setAttribute("class", "before");
  node.setAttribute("viewBox", `0 0 ${columns * 8} ${rows * 7}`);
  node.setAttribute("preserveAspectRatio", "none");
  node.setAttribute("class", "wave");
  node.setAttribute("aria-hidden", "true");
  node.append(before, path);
  node.draw = (list) => {
    const last = list.slice(-columns);
    let d = "";
    last.forEach((v, i) => {
      const x = (columns - last.length + i) * 8;
      for (let k = Math.max(1, Math.round(v * rows)); k > 0; k--) d += `M${x} ${(rows - k) * 7}h6v5h-6z`;
    });
    path.setAttribute("d", d);
    before.setAttribute("d", Array.from({ length: columns - last.length }, (_, i) => `M${i * 8} ${(rows - 1) * 7}h6v5h-6z`).join(""));
  };
  return node;
}

let note;
function problem(text) {
  note.replaceChildren(text, h("button", { onclick: () => problem("") }, "Close"));
  note.hidden = !text;
}

/** ask resolves to whether somebody wants it. */
function ask(title, text, action) {
  return new Promise((done) => {
    const box = h("dialog", { "aria-labelledby": "ask" }, h("h2", { id: "ask" }, title), h("p", {}, text),
      h("form", { method: "dialog", class: "actions" }, h("button", { class: "button main", value: "yes" }, action), h("button", { class: "button", value: "" }, "Cancel")));
    box.className = "amber";
    box.addEventListener("close", () => { box.remove(); done(box.returnValue === "yes"); });
    document.body.append(box);
    box.showModal();
  });
}

/** fill asks for some values, and resolves to nothing if somebody cancels. */
function fill(title, text, fields, action) {
  return new Promise((done) => {
    const inputs = fields.map(([name, , props]) => h("input", { name, id: `fill-${name}`, autocomplete: "off", autocapitalize: "off", spellcheck: "false", ...props }));
    const box = h("dialog", { class: "amber", "aria-labelledby": "fill" }, h("h2", { id: "fill" }, title), h("p", {}, text),
      h("form", { method: "dialog" }, fields.map(([name, label], i) => h("div", { class: "field" }, h("label", { for: `fill-${name}` }, label), inputs[i])),
        h("div", { class: "actions" }, h("button", { class: "button main", value: "yes" }, action), h("button", { class: "button", value: "", formnovalidate: true }, "Cancel"))));
    box.addEventListener("close", () => { box.remove(); done(box.returnValue === "yes" ? Object.fromEntries(inputs.map((i) => [i.name, i.value])) : undefined); });
    document.body.append(box);
    box.showModal();
  });
}

function band() {
  const host = h("span", { class: "extra" });
  const node = h("header", { class: "top amber" }, h("a", { href: "#" }, h("b", {}, "Capybara OS")),
    h("nav", { "aria-label": "Main" }, [["#", "Workloads"], ["#/storage", "Storage"], ["#/machine", "Machine"], ["#/shell", "Shell"]].map(([href, text]) => {
      const here = /^#\/(storage|machine|shell)/.test(location.hash) ? href !== "#" && location.hash.startsWith(href) : href === "#";
      return h("a", { href, "aria-current": here ? "page" : undefined }, text);
    })),
    h("div", { class: "end" }, host, h("button", { class: "link", onclick: signOut }, "Sign out")));
  node.update = () => set(host, away ? "The machine does not answer" : live ? `${live.machine.name}  /  ${live.machine.network.address}` : "");
  return node;
}

async function signOut() {
  try { await call("DELETE", "session"); } catch { /* it ends by itself */ }
  keep("");
  show();
}

// Pages. Each returns its element, with update and close if it needs them.

function signIn() {
  const wrong = h("p", { class: "wrong", role: "alert", hidden: true });
  const password = h("input", { id: "password", type: "password", autocomplete: "current-password", required: true });
  const button = h("button", { class: "button main" }, "Sign in");
  const submit = async (e) => {
    e.preventDefault();
    button.disabled = true;
    try {
      const r = await call("POST", "session", JSON.stringify({ password: password.value }));
      keep((await r.json()).session);
      show();
      return;
    } catch (x) {
      set(wrong, x instanceof Refusal ? x.message : "The machine does not answer.");
      wrong.hidden = false;
      password.select();
    }
    button.disabled = false;
  };
  const node = h("main", { id: "page", class: "full-sign" }, h("div", { class: "boot" }, h("b", {}, "Capybara OS")),
    h("form", { class: "sign amber", onsubmit: submit }, h("h1", {}, `root@${location.hostname}`),
      h("label", { for: "password" }, "Password"), h("input", { autocomplete: "username", value: "root", hidden: true, readonly: true }), h("div", { class: "row" }, password, button), wrong,
      h("p", {}, "First visit? Type web on the machine or over SSH, and compare the fingerprint with that of the certificate in your browser.")));
  node.ready = () => password.focus();
  return node;
}

function overview() {
  const heading = h("h1", {}, "");
  const trouble = h("p", { class: "bad" });
  const list = h("div");
  const empty = h("p", { class: "empty", hidden: true }, "Nothing runs yet. Start with a container, a Compose project, a virtual machine or a program.");
  const about = h("div"), address = h("div", { class: "address" });
  const vital = () => {
    const number = h("b"), bar = h("i"), text = h("div");
    const node = h("div", { class: "vital" }, number, h("div", { class: "bar" }, bar), text);
    node.show = (n, part, of) => {
      set(number, n);
      set(text, of);
      bar.style.width = percent(Math.min(1, Math.max(0, part)));
    };
    return node;
  };
  const cpu = vital(), memory = vital(), heat = vital(), disk = vital();
  const line = h("input", { "aria-label": "Command or search", placeholder: "type a command or a name", autocomplete: "off", autocapitalize: "off", spellcheck: "false" });
  const hits = h("div", { class: "hits" });
  const run = (text) => { typed = native(text); location.hash = "#/shell"; };
  const search = () => {
    const q = line.value.trim().toLowerCase();
    const all = [
      ...(live?.workloads || []).map((w) => ["open", w.name, what(w), () => { location.hash = link(w.name); }]),
      ...[["ps", "processes"], ["disk", "drives and mounts"], ["volume", "volumes"], ["net", "network"], ["logs", "system events"], ["update", "versions"], ["help", "all commands"]]
        .map(([cmd, does]) => ["run", native(cmd), does, () => run(cmd)]),
    ];
    const found = all.filter(([, name, does]) => `${name} ${does}`.toLowerCase().includes(q)).slice(q ? 0 : -7, q ? 4 : -3);
    hits.replaceChildren(...found.map(([, name, does, go]) => h("button", { type: "button", class: "link", onclick: go }, h("b", {}, name), does)));
    if (q && !found.length) hits.append(h("span", {}, "Enter runs this in a shell."));
  };
  line.addEventListener("input", search);
  const prompt = h("form", { onsubmit: (e) => {
    e.preventDefault();
    const text = line.value.trim();
    const w = live?.workloads.find((x) => x.name === text);
    if (w) location.hash = link(w.name);
    else run(text);
  } }, h("label", { class: "prompt" }, h("span", {}, "root@capybara:/#"), line), hits);

  const lanes = new Map();
  const lane = (w) => {
    const name = h("b", {}, w.name), kind = h("small"), chart = wave(60, 6), state = h("span", { class: "state" });
    const busy = h("span", { class: "cpu" }), size = h("span", { class: "memory" }), ports = h("span", { class: "reach" });
    const node = h("a", { class: "lane", href: link(w.name) }, h("span", {}, name, kind), h("span", {}, chart, state), busy, size, ports);
    node.show = (v) => {
      const runs = v.state === "running", u = use.get(v.name);
      node.classList.toggle("off", v.state === "off");
      set(kind, what(v));
      chart.toggleAttribute("hidden", !runs);
      if (runs) chart.draw(u.list);
      state.classList.toggle("bad", v.state === "waiting" || !!v.problem);
      set(state, runs ? "" : v.state === "waiting" ? `Starts again in ${v.starts_in_s} s${v.last_end ? `, after ${v.last_end}` : ""}` : v.problem || "off");
      set(busy, runs ? percent(share(u, v)) : "");
      set(size, runs ? bytes(v.memory_bytes) : "");
      set(ports, reach(v));
    };
    return node;
  };

  const node = h("main", { id: "page" }, h("div", { class: "title" }, heading, trouble, h("a", { class: "button main", href: "#/run" }, "Run")), list, empty,
    h("section", { class: "host amber", "aria-label": "Machine" }, h("div", { class: "facts" }, h("div", { class: "where" }, about, address), cpu, memory, heat, disk), prompt));
  node.update = () => {
    if (!live) return;
    const m = live.machine;
    const order = { running: 0, waiting: 1, off: 2 };
    const all = [...live.workloads].sort((a, b) => order[a.state] - order[b.state]);
    const running = all.filter((w) => w.state === "running").length, waiting = all.filter((w) => w.state === "waiting").length;
    set(heading, running ? `${running} running` : "Nothing runs");
    set(trouble, m.guests_held ? "The machine crashed repeatedly, so nothing started by itself" : waiting ? `${waiting} waiting to start again` : "");
    empty.hidden = all.length > 0;
    // Two can have one name for a moment, but only one can be opened by it.
    const rows = [...new Map(all.map((w) => [w.name, w]).reverse()).values()].reverse();
    const wanted = rows.map((w) => {
      if (!lanes.has(w.name)) lanes.set(w.name, lane(w));
      lanes.get(w.name).show(w);
      return lanes.get(w.name);
    });
    for (const [name, x] of lanes) if (!wanted.includes(x)) { x.remove(); lanes.delete(name); }
    wanted.forEach((x, i) => { if (list.children[i] !== x) list.insertBefore(x, list.children[i] || null); });

    set(about, `${m.name}  /  ${m.arch}  /  up ${span(m.uptime_s)}`);
    set(address, m.network.address || "offline");
    const busy = [...use.values()].reduce((sum, u) => sum + u.now, 0);
    cpu.show(percent(busy / m.cpus), busy / m.cpus, `of ${m.cpus} CPUs`);
    const used = m.memory_bytes - m.memory_free_bytes;
    memory.show(bytes(used), used / m.memory_bytes, `of ${bytes(m.memory_bytes)} memory`);
    heat.hidden = !m.health?.measured;
    if (!heat.hidden) heat.show(`${(m.health.milli / 1000).toFixed(1)}\u00b0C`, m.health.milli / 100000, m.health.slow ? "too hot, so it is slower" : m.health.fan?.found ? `fan at ${m.health.fan.percent}%` : "temperature");
    disk.hidden = !live.disk_bytes;
    if (!disk.hidden) disk.show(bytes(live.disk_free_bytes), 1 - live.disk_free_bytes / live.disk_bytes, `free of ${bytes(live.disk_bytes)}`);
    if (!hits.firstChild) search();
  };
  return node;
}

const link = (name) => `#/workload/${encodeURIComponent(name)}`;

/** connect shows a terminal of the machine until its end. */
function connect(label, query, { first = "", fits = false } = {}) {
  const ended = h("div", { class: "ended", hidden: true });
  const stop = new AbortController();
  let id = "", queue = Promise.resolve();
  const send = (text) => {
    if (!id) return;
    queue = queue.then(() => call("POST", `terminal/${id}`, text)).catch(() => {}); // the end shows in the output
  };
  const term = new Terminal(label, send);
  const node = h("div", { class: "work" }, term.node, ended);
  // The shell of the machine follows the window. A workload keeps its size.
  let told = "", later = 0;
  const tell = () => {
    if (!id) return;
    const [columns, rows] = term.fill(), now = `columns=${columns}&rows=${rows}`;
    if (now === told) return;
    told = now;
    const to = id;
    queue = queue.then(() => call("POST", `size/${to}?${now}`)).catch(() => {});
  };
  const size = () => {
    if (!fits) return term.scale();
    clearTimeout(later);
    later = setTimeout(tell, 100);
  };
  const watch = new ResizeObserver(size);
  node.open = async () => {
    const [columns, rows] = fits ? term.fill() : [80, 24];
    watch.observe(term.node);
    let why = "It ended.";
    try {
      const r = await call("GET", `terminal?${new URLSearchParams({ ...query, columns, rows })}`, undefined, { signal: stop.signal });
      id = r.headers.get("Terminal");
      told = `columns=${columns}&rows=${rows}`;
      if (fits) size();
      // The questions in old output are answered already.
      term.replays = query.open === "console";
      setTimeout(() => { term.replays = false; }, 500);
      if (first) send(`${first}\r`);
      const reader = r.body.getReader();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        term.write(value);
      }
    } catch (e) {
      if (stop.signal.aborted) return;
      why = e instanceof Refusal ? e.message : "The connection is lost.";
    }
    id = "";
    if (stop.signal.aborted) return;
    ended.replaceChildren(why, h("button", { class: "button", onclick: () => node.again?.() }, "Open again"));
    ended.hidden = false;
    look();
  };
  node.close = () => { clearTimeout(later); stop.abort(); watch.disconnect(); };
  node.focusTerminal = () => term.focus();
  node.term = term;
  return node;
}

function workload(name) {
  const heading = h("h1", {}, name), state = h("p", { class: "soft" });
  const chart = wave(kept, 12), busy = h("span"), size = h("span"), restarts = h("span");
  const facts = h("dl");
  const power = h("button", { class: "button main" }), restart = h("button", { class: "button" }, "Restart");
  const edit = h("a", { class: "button", href: `#/edit/${encodeURIComponent(name)}` }, "Settings"), remove = h("button", { class: "button" }, "Remove");
  const tabs = h("div", { class: "tabs" }), area = h("div", { class: "work" });
  let tab = "Console", shown = "", view = null, w = null, busyNow = false;

  const act = async (action) => {
    if (action !== "start" && w?.state === "running" && !await ask(`${action === "stop" ? "Stop" : "Restart"} ${name}?`,
      "It ends at once, like after a loss of power. What it has not written to a disk is lost.", action === "stop" ? "Stop it" : "Restart it")) return;
    busyNow = true;
    node.update();
    await change(name, action);
    busyNow = false;
    node.update();
  };
  power.addEventListener("click", () => act(w?.state === "off" ? "start" : "stop"));
  restart.addEventListener("click", () => act("restart"));
  remove.addEventListener("click", async () => {
    const volumes = [w.settings.files, ...w.settings.disks].filter(Boolean);
    if (!await ask(`Remove ${name}?`, `Its settings are gone for good.${volumes.length ? ` Its data stays on ${volumes.join(", ")}.` : ""}`, "Remove it")) return;
    try {
      await call("DELETE", `workload/${encodeURIComponent(name)}`);
      location.hash = "#";
    } catch (e) { problem(say(e)); }
  });

  const open = () => {
    view?.close?.();
    if (w.state === "running") {
      view = connect(`${tab} of ${name}`, { open: tab === "Shell" ? "shell" : "console", name });
      view.again = () => { shown = ""; node.update(); };
      area.replaceChildren(view);
      view.open();
      if (tab === "Shell") view.focusTerminal();
      return;
    }
    // The last output of one that does not run.
    const term = new Terminal(`Output of ${name}`, () => {});
    term.replays = true;
    view = h("div", { class: "work" }, term.node);
    area.replaceChildren(view);
    term.scale();
    if (w.log) call("GET", `log/${encodeURIComponent(name)}`).then((r) => r.text()).then((text) => {
      term.write(new TextEncoder().encode(text.replace(/\r?\n/g, "\r\n")));
    }, () => {});
    else term.write(new TextEncoder().encode("No output yet."));
  };

  const node = h("main", { id: "page" }, h("div", { class: "name" }, h("div", {}, heading, state), h("div", { class: "actions" }, remove, edit, restart, power)),
    h("div", { class: "use" }, chart, h("div", {}, h("span", {}, "CPU, last two minutes"), busy, size, restarts)),
    h("div", { class: "split" }, h("section", { class: "work", "aria-label": "Terminal" }, tabs, area),
      h("aside", { class: "about amber", "aria-label": "Details" }, h("h2", {}, "Details"), facts)));

  let details = "";
  node.update = () => {
    if (!live) return;
    w = live.workloads.find((x) => x.name === name) || null;
    if (!w) {
      set(state, "It is gone. It had no saved settings.");
      power.hidden = restart.hidden = edit.hidden = remove.hidden = true;
      return;
    }
    const runs = w.state === "running", u = use.get(name), saved = !!w.settings || !!w.bundled;
    set(state, `${what(w)}, ${runs ? `up ${span(w.uptime_s)}` : w.state === "waiting" ? `starts again in ${w.starts_in_s} s` : "off"}`);
    power.hidden = !runs && !saved && w.state === "off";
    restart.hidden = !runs || !saved;
    edit.hidden = !w.settings;
    remove.hidden = !w.settings || w.state !== "off";
    power.disabled = restart.disabled = busyNow;
    set(power, w.state === "off" ? "Start" : "Stop");
    chart.draw(u.list);
    set(busy, runs ? `${percent(share(u, w))} of ${w.cpus} CPU${w.cpus > 1 ? "s" : ""}` : "");
    set(size, runs ? `${bytes(w.memory_bytes)} memory` : "");
    set(restarts, `${w.restarts} restart${w.restarts === 1 ? "" : "s"}`);

    const names = runs && w.kind === "container" ? ["Console", "Shell"] : [runs ? "Console" : "Output"];
    if (!names.includes(tab)) tab = names[0];
    if (tabs.dataset.now !== `${names} ${tab}`) {
      tabs.dataset.now = `${names} ${tab}`;
      tabs.replaceChildren(...names.map((n) => h("button", { type: "button", "aria-pressed": String(n === tab), onclick: () => { tab = n; node.update(); } }, n)));
    }
    const now = `${w.state} ${w.id} ${tab}`;
    if (now !== shown) {
      shown = now;
      open();
    }

    const s = w.settings, list = [];
    for (const p of w.ports || s?.ports || []) {
      const from = p.ip === "127.0.0.1" ? "127.0.0.1" : live.machine.network.address;
      list.push([p.service ? `Port of ${p.service}` : "Port", `${from}:${p.host}${p.protocol === "udp" ? "/udp" : ""} to ${p.guest}`]);
      if (p.ip === "127.0.0.1" && p.protocol !== "udp") list.push(["Reach it from your computer with", `ssh -N -L ${p.host}:127.0.0.1:${p.host} root@${live.machine.network.address}`]);
    }
    if (w.address) list.push(["Own address", w.address + (w.address_in_use ? ", but somebody else uses it" : "")]);
    for (const x of w.services || []) list.push([x.name, x.state]);
    if (s?.files) list.push(["Files", s.files]);
    for (const d of s?.disks || []) list.push(["Volume", d]);
    if (s) list.push(["Memory for it", `${s.memory} MiB`], ["Starts with the machine", s.autostart || s.console ? "yes" : "no"],
      ["When it ends", s.restart_always ? "starts again" : s.restart ? "starts again after an error" : "stays off"]);
    else list.push(["Saved", w.bundled ? "came with the machine" : "no, it is gone when it ends"]);
    if (w.last_end) list.push(["Last started again after", w.last_end]);
    if (w.problem) list.push([`Problem in ${name}.vm`, w.problem]);
    const text = JSON.stringify(list);
    if (text !== details) {
      details = text;
      facts.replaceChildren(...list.flatMap(([k, v]) => [h("dt", {}, k), h("dd", {}, v)]));
    }
  };
  node.close = () => view?.close?.();
  return node;
}

// With the host tools the shell is Zsh, where the reports are parts of system.
// Only such a machine has a build in its state.
const reports = /^(disk|volume|net|ssh|web|update|update check|mem|ps|temp|keyboard|wifi|wifi scan|machine|guests|logs)$/;
const native = (text) => live?.build && reports.test(text) ? `system ${text}` : text;

// What somebody typed at the prompt, for the shell to run. It never comes from
// the address, or a link from elsewhere could run commands.
let typed = "";

function machineShell() {
  const first = typed;
  typed = "";
  const view = connect("Shell of the machine", { open: "machine" }, { first, fits: true });
  const node = h("main", { id: "page", class: "full" }, view);
  view.again = () => show();
  node.ready = () => { view.open(); view.focusTerminal(); };
  node.close = view.close;
  return node;
}

// The page is in the address, so that a reload and Back keep the place.

const kit = { span, percent, signOut, leave: () => { keep(""); show(); }, busy: () => [...use.values()].reduce((sum, u) => sum + u.now, 0), h, set, call, send, say, ask, fill, bytes, size, link, problem: (text) => problem(text), live: () => live };

let page = null;
function show() {
  page?.close?.();
  const [, kind, rest = ""] = location.hash.match(/^#\/(\w+)\/?(.*)$/) || [];
  let name = "";
  try { name = decodeURIComponent(rest); } catch { /* it is no name */ }
  note = h("div", { class: "note", role: "alert", hidden: true });
  if (!session) {
    live = null;
    use.clear();
    page = signIn();
    root.replaceChildren(page);
    document.title = "Capybara OS";
  } else {
    const inside = kind === "workload" && name ? workload(name) : kind === "edit" && name ? editPage(kit, name) : kind === "run" ? runPage(kit)
      : kind === "storage" ? storagePage(kit) : kind === "machine" ? machinePage(kit) : kind === "shell" ? machineShell() : overview();
    const top = band();
    page = { update: () => { top.update(); inside.update?.(); }, close: () => inside.close?.(), ready: () => inside.ready?.() };
    root.replaceChildren(top, note, inside);
    document.title = `${name || { shell: "Shell", run: "Run", storage: "Storage", machine: "Machine" }[kind] || "Workloads"} · Capybara OS`;
    page.update();
    look();
  }
  page.ready?.();
}
addEventListener("hashchange", show);
show();
