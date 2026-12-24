// What all pages share: elements, requests, dialogs and the words for numbers.

// h makes an element. Everything that comes from a guest, a name or an answer
// gets into the page as text, never as HTML, so it cannot bring a script along.
export function h(tag, props, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props || {})) {
    if (key.startsWith("on")) node[key] = value;
    else if (value === true) node.setAttribute(key, "");
    else if (value !== false && value != null) node.setAttribute(key, value);
  }
  node.append(...children.flat(9).filter((c) => c != null && c !== false));
  return node;
}

const handlers = ["onclick", "onsubmit", "onchange", "oninput"];

// show makes the children of a node look like new ones, but keeps those that
// are the same. So a list that is up to date every two seconds loses neither
// the focus nor what somebody has selected.
export function show(node, ...children) {
  const next = children.flat(9).filter((c) => c != null && c !== false);
  const now = [...node.childNodes];
  next.forEach((child, i) => {
    if (typeof child === "string") child = document.createTextNode(child);
    if (!now[i]) node.append(child);
    else if (!same(now[i], child)) now[i].replaceWith(child);
  });
  for (const old of now.slice(next.length)) old.remove();
}

function same(old, next) {
  if (old === next) return true;
  if (old.nodeType !== next.nodeType || old.nodeName !== next.nodeName || old.id !== next.id) return false;
  if (old.nodeType === Node.TEXT_NODE) {
    if (old.data !== next.data) old.data = next.data;
    return true;
  }
  for (const { name } of [...old.attributes]) if (!next.hasAttribute(name) && name !== "open" && name !== "aria-busy") old.removeAttribute(name);
  for (const { name, value } of next.attributes) if (old.getAttribute(name) !== value) old.setAttribute(name, value);
  for (const key of handlers) old[key] = next[key];
  show(old, ...next.childNodes);
  return true;
}

// The session is a number that the service gives for the token. The token
// itself is not kept. Another window of the same browser may ask for the
// session. Both this storage and the channel belong to the address with its
// port, so a guest at another port sees neither.
const windows = new BroadcastChannel("session");
let session = sessionStorage.getItem("session") || "";
let lost = () => {};

windows.onmessage = ({ data }) => {
  if (data === "who" && session) windows.postMessage({ session });
  else if (data === "out") forget("You logged out in another window.");
};

export function whenLost(f) { lost = f; }

function keep(id) {
  session = id;
  sessionStorage.setItem("session", id);
}

function forget(why) {
  if (!session) return;
  session = "";
  sessionStorage.removeItem("session");
  lost(why);
}

// resume says whether there is a session that still works.
export async function resume() {
  if (!session) {
    await new Promise((done) => {
      const other = new BroadcastChannel("session");
      const stop = () => { other.close(); done(); };
      other.onmessage = ({ data }) => { if (data.session) { keep(data.session); stop(); } };
      other.postMessage("who");
      setTimeout(stop, 150);
    });
  }
  if (!session) return false;
  try {
    await api("GET", "/v1/session");
  } catch (e) {
    if (e.status) return false;
  }
  return true;
}

export async function logIn(token) {
  const { session: id } = await request("POST", "/v1/session", null, { Authorization: "Bearer " + token });
  keep(id);
}

export async function logOut() {
  await api("DELETE", "/v1/session").catch(() => {});
  windows.postMessage("out");
  forget("");
}

export const authorization = () => ({ Authorization: "Session " + session });

export const unreachable = "Capybara does not answer. The machine may be off or starting, or this device has another network now.";

async function request(method, path, body, headers, signal) {
  let answer;
  try {
    answer = await fetch(path, { method, headers, body, signal, cache: "no-store", credentials: "omit", redirect: "error" });
  } catch (e) {
    if (signal?.aborted) throw e;
    throw new Error(unreachable);
  }
  if (!answer.ok) {
    const text = (await answer.text()).trim();
    throw Object.assign(new Error(text || "Capybara answered with the error " + answer.status + "."), { status: answer.status });
  }
  if (answer.headers.get("Content-Type") === "application/json") return answer.json();
  return answer;
}

// api sends a request, with JSON unless the body is something else, and
// returns JSON or the whole answer.
export async function api(method, path, body, signal) {
  const headers = authorization();
  if (body && body.constructor === Object) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(body);
  }
  try {
    return await request(method, path, body, headers, signal);
  } catch (e) {
    if (e.status === 401) forget(e.message);
    throw e;
  }
}

export const at = (kind, name, rest = "") => `/v1/${kind}/${encodeURIComponent(name)}${rest}`;

// watch calls f now and again and again, but not while nobody sees the page.
// It returns a function that ends this, with one to look again at once.
export function watch(f, pause) {
  let timer, over = false, busy = false, once = false;
  const look = async () => {
    clearTimeout(timer);
    if (over || document.hidden) return;
    if (busy) { once = true; return; }
    busy = true;
    await f();
    busy = false;
    if (once) { once = false; return look(); }
    if (!over) timer = setTimeout(look, pause);
  };
  document.addEventListener("visibilitychange", look);
  look();
  const stop = () => {
    over = true;
    clearTimeout(timer);
    document.removeEventListener("visibilitychange", look);
  };
  stop.now = look;
  return stop;
}

export function bytes(n) {
  for (const [unit, size] of [["TiB", 2 ** 40], ["GiB", 2 ** 30], ["MiB", 2 ** 20], ["KiB", 2 ** 10]]) {
    if (n >= size) {
      const value = n / size;
      return (value < (size > 2 ** 20 ? 99.95 : 9.95) ? value.toFixed(1).replace(".0", "") : Math.round(value)) + " " + unit;
    }
  }
  return n + " bytes";
}

export function span(seconds) {
  const parts = [["day", 86400], ["h", 3600], ["min", 60], ["s", 1]];
  const i = Math.max(0, parts.findIndex(([, size]) => seconds >= size));
  if (seconds < 1) return "0 s";
  const say = ([unit, size], n) => (n ? `${n} ${unit === "day" && n > 1 ? "days" : unit}` : "");
  const first = Math.floor(seconds / parts[i][1]);
  const rest = parts[i + 1] ? Math.floor((seconds % parts[i][1]) / parts[i + 1][1]) : 0;
  return [say(parts[i], first), i < 2 && first < 10 ? say(parts[i + 1], rest) : ""].filter(Boolean).join(" ");
}

// loss says what goes with a volume. Clones have a part of the data too.
export function loss(v) {
  if (!v.used) return "It is empty.";
  if (!v.shared) return `Its ${bytes(v.used)} of data are lost for good.`;
  if (v.shared >= v.used) return "All of its data is also in other volumes and stays there, so this frees no space.";
  return `${bytes(v.used - v.shared)} of data are only in this volume and lost for good. The other ${bytes(v.shared)} are also in other volumes and stay there.`;
}

// diskTitle has the disk of volumes, which is empty for the main one.
export const diskTitle = (disk) => (disk ? (disk.startsWith("usb") ? "USB" : "SATA") + " disk " + disk : "Main disk");

export const several = (n, one, many = one + "s") => `${n} ${n === 1 ? one : many}`;

export const list = (names) => (names.length < 2 ? names.join("") : names.slice(0, -1).join(", ") + " and " + names.at(-1));

export const error = (text) => h("p", { class: "notice bad", role: "alert" }, text);

export const button = (text, onclick, kind = "", more = {}) => h("button", { type: "button", class: kind, onclick, ...more }, text);

// busy runs what a button starts, and has it say so meanwhile.
export async function busy(node, f) {
  if (node.getAttribute("aria-busy") === "true") return;
  node.setAttribute("aria-busy", "true");
  try {
    return await f();
  } finally {
    node.removeAttribute("aria-busy");
  }
}

let fields = 0;

// field has a label and, if there is one, a hint for an input.
export function field(label, input, hint) {
  input.id ||= "f" + ++fields;
  if (hint) input.setAttribute("aria-describedby", input.id + "-hint");
  return h("div", { class: "field" }, h("label", { for: input.id }, label), input, hint && h("p", { class: "hint", id: input.id + "-hint" }, hint));
}

export function check(label, name, checked, hint) {
  const input = h("input", { type: "checkbox", name, checked });
  return h("label", { class: "check" }, input, h("span", {}, label, hint && h("span", { class: "hint" }, hint)));
}

// open shows another page, and then what there is to say. A new page closes all
// dialogs, so this cannot come before it.
export function open(hash, after) {
  if (after) addEventListener("hashchange", after, { once: true });
  location.hash = hash;
}

// tell says something that needs no answer.
export const tell = (title, ...content) => dialog(title, h("div", { class: "stack" }, content.map((c) => (typeof c === "string" ? h("p", {}, c) : c))), "Close");

// dialog asks something. act does what the button says. If that fails, the
// dialog shows why and stays. Escape and Cancel change nothing.
export function dialog(title, content, action, act, danger = false) {
  const before = document.activeElement;
  const problem = h("div");
  const go = h("button", { type: "submit", class: danger ? "danger" : "primary" }, action);
  const form = h("form", {
    method: "dialog",
    onsubmit: (e) => {
      e.preventDefault();
      busy(go, async () => {
        problem.replaceChildren();
        try {
          await act?.(new FormData(form));
          box.close();
        } catch (e) {
          problem.replaceChildren(error(e.message));
        }
      });
    },
  }, h("h2", { id: "dialog-title" }, title), content, problem,
  h("div", { class: "actions end" }, act && button("Cancel", () => box.close()), go));
  const box = h("dialog", { "aria-labelledby": "dialog-title" }, form);
  box.addEventListener("close", () => {
    box.remove();
    if (before?.isConnected) before.focus();
  });
  document.body.append(box);
  box.showModal();
  // What destroys something is not one Return away.
  (form.querySelector("input:not([type=hidden]), select") || form.querySelector("button")).focus();
  return box;
}

export const facts = (rows) => h("dl", { class: "facts" }, rows.filter(Boolean).map(([name, ...value]) => h("div", {}, h("dt", {}, name), h("dd", {}, value))));
