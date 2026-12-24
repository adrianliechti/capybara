// The page with the console of a guest.
import { api, at, button, error, h, show, unreachable, watch } from "./lib.js";
import { actions, state } from "./guests.js";
import { Terminal } from "./terminal.js";

const wait = (ms) => new Promise((done) => setTimeout(done, ms));

// The guest does not tell the size that it takes the terminal to have, so this
// window remembers what it said last.
const sizes = "size of ";

export function consolePage(main, name) {
  let over = false, guest = null, seen = 0, reading = null;
  const status = h("div", { class: "row" });
  const problem = h("div");
  const terminal = new Terminal("Console of " + name, type);

  // Typing. One request after the other keeps the keys in order.
  let waiting = "", typing = false;
  async function type(text) {
    if (guest?.state !== "running") return;
    waiting += text;
    if (typing) return;
    typing = true;
    try {
      while (waiting && !over) {
        const part = waiting.slice(0, 4096);
        waiting = waiting.slice(part.length);
        await api("POST", at("guests", name, "/console?id=" + guest.id), new TextEncoder().encode(part));
      }
      problem.replaceChildren();
    } catch (e) {
      waiting = "";
      if (!over && e.status !== 404) problem.replaceChildren(error("The machine did not get what you typed. " + e.message));
    }
    typing = false;
  }

  // Reading. Each request waits for output, and the next one says how far
  // this terminal is.
  async function read(id) {
    const stop = reading = new AbortController();
    const url = (from) => at("guests", name, `/console?id=${id}&from=${from}`);
    let next = 0, first = true;
    terminal.reset();
    while (!over && !stop.signal.aborted) {
      if (document.hidden) {
        await wait(300);
        continue;
      }
      try {
        const answer = await api("GET", url(next), null, stop.signal);
        const data = await answer.arrayBuffer();
        // The first answer is what the guest wrote before.
        const before = next;
        next = Number(answer.headers.get("Next"));
        if (next - data.byteLength > before) terminal.skip();
        terminal.replays = first;
        terminal.write(data);
        terminal.replays = first = false;
        if (reading === stop) lost.replaceChildren();
      } catch (e) {
        if (stop.signal.aborted || over) return;
        if (e.status === 401) return;
        if (e.status === 404) break; // it ended
        lost.replaceChildren(error(e.status ? e.message : unreachable));
        await wait(1500);
      }
    }
    if (reading === stop) reading = null;
  }
  const lost = h("div");

  const look = watch(async () => {
    let next;
    try {
      next = (await api("GET", "/v1/guests")).find((g) => g.name === name && !g.service);
    } catch (e) {
      if (!e.status) lost.replaceChildren(error(e.message));
      return;
    }
    if (over) return;
    // A shorter uptime is that of another process.
    const again = next?.state === "running" && (next.id !== guest?.id || next.uptime_s + 1 < seen);
    const ended = guest?.state === "running" && next?.state !== "running" || !guest && next && next.state !== "running";
    guest = next;
    seen = next?.uptime_s || 0;
    if (again) {
      reading?.abort();
      read(next.id);
    } else if (ended) {
      reading?.abort();
      reading = null;
      api("GET", at("guests", name, "/log")).then((r) => r.arrayBuffer()).then((data) => {
        terminal.reset();
        terminal.replays = true;
        terminal.write(data);
        terminal.replays = false;
      }).catch(() => {});
    }
    header();
  }, 2000);

  function header() {
    if (!guest) return show(status, h("p", {}, `There is no guest ${name}.`));
    fit.disabled = guest.state !== "running";
    show(status, state(guest), actions(guest, look.now, true));
    show(note, guest.state === "running" ? "" : h("p", { class: "notice" },
      guest.log ? `${name} does not run. This is the end of its last output.` : `${name} does not run, and there is no output of it.`));
  }
  const note = h("div");

  // The size
  const remembered = (sessionStorage.getItem(sizes + name) || "").split(" ").map(Number);
  const size = h("span", { class: "quiet size" });
  const tell = () => { size.textContent = `${terminal.screen.columns} × ${terminal.screen.rows}`; };
  const fit = button("Fit to window", () => {
    const [columns, rows] = terminal.fill();
    sessionStorage.setItem(sizes + name, `${columns} ${rows}`);
    tell();
    type(`stty cols ${columns} rows ${rows}\r`);
    terminal.focus();
  }, "", { title: "Types a command with the new size. Use it at the prompt of a shell, not in a program" });

  // Keys that a phone does not have, or that belong to the browser.
  const hold = button("Ctrl", () => terminal.hold(!terminal.control), "", { "aria-pressed": "false" });
  terminal.onhold = (on) => hold.setAttribute("aria-pressed", on);
  const key = (label, name, title) => button(label, () => terminal.key(name), "", { "aria-label": title });
  const row = h("div", { class: "keys", role: "group", "aria-label": "Keys" },
    key("Esc", "Escape"), key("Tab", "Tab"), hold, key("^C", "\x03", "Ctrl C"), key("←", "ArrowLeft", "Left"), key("↑", "ArrowUp", "Up"),
    key("↓", "ArrowDown", "Down"), key("→", "ArrowRight", "Right"), ...["/", "-", "|", "~"].map((c) => key(c, c)));
  row.addEventListener("pointerdown", (e) => e.preventDefault()); // the keyboard of a phone stays open
  row.classList.toggle("open", matchMedia("(pointer: coarse)").matches);
  const more = button("Keys", () => {
    row.classList.toggle("open");
    more.setAttribute("aria-expanded", row.classList.contains("open"));
    terminal.scale();
  }, "", { "aria-expanded": String(row.classList.contains("open")), title: "Such as Ctrl and W, which closes the tab of a browser" });

  document.body.classList.add("console");
  main.append(
    h("div", { class: "head" },
      h("div", {}, h("p", { class: "crumb" }, h("a", { href: "#/guests" }, "Guests"), " / ", h("a", { href: "#/guests/" + name }, name)), h("h1", {}, "Console of " + name)),
      status, h("div", { class: "row" }, size, fit, more)),
    lost, problem, note, terminal.node, row);
  const resized = new ResizeObserver(() => terminal.scale());
  resized.observe(terminal.node);
  if (remembered[1]) terminal.resize(...remembered);
  tell();
  terminal.draw();
  terminal.focus();
  return () => {
    over = true;
    look();
    reading?.abort();
    resized.disconnect();
    document.body.classList.remove("console");
  };
}
