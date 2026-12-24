// The machine itself.
import { api, button, bytes, dialog, error, facts, h, list, several, show, span, tell, watch } from "./lib.js";
import { waitingRow } from "./guests.js";

const time = (seconds) => new Date(seconds * 1000).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

export function machinePage(main, _, leave) {
  const top = h("div"), body = h("div", { class: "stack" }, waitingRow()), log = h("div");
  main.append(h("div", { class: "head" }, h("h1", {}, "Machine"), h("div", { class: "actions" },
    button("Reboot", () => power("reboot", leave)), button("Power off", () => power("poweroff", leave), "ends"))), top, body, log);
  let logged = -1;
  const look = watch(async () => {
    let m;
    try {
      m = await api("GET", "/v1/machine");
      show(top, "");
    } catch (e) {
      return show(top, error(e.message));
    }
    show(body, sections.map((section) => section(m)));
    if (m.crash_log_bytes !== logged) {
      logged = m.crash_log_bytes;
      crashLog(log, m, () => look.now());
    }
  }, 3000);
  return look;
}

const card = (title, ...content) => h("section", { class: "card" }, h("h2", {}, title), content);

// Each part of the page gets the answer of GET /v1/machine. What updates need
// belongs to the version.
const sections = [overview, version, disks, network];

function overview(m) {
  const used = m.memory_bytes - m.memory_free_bytes;
  const source = {
    server: `from ${m.clock.server || "a time server"}, ${span(m.clock.synced_s)} ago`,
    machine: "from the clock of the machine",
    build: "wrong: the machine has no clock, and no time server has answered yet",
  }[m.clock.source];
  return card(m.name, m.health?.warnings.map(warning), facts([
    ["Runs for", span(m.uptime_s)],
    ["CPUs", `${m.cpus}, ${{ arm64: "ARM, 64 bits", amd64: "x86, 64 bits" }[m.arch] || m.arch}`],
    ["Memory", `${bytes(used)} of ${bytes(m.memory_bytes)} in use`, h("meter", { min: 0, max: m.memory_bytes, value: used, high: m.memory_bytes * 0.9, optimum: 0, "aria-label": "Memory in use" })],
    m.health && ["Temperature", ...temperature(m.health)],
    ["Time", time(m.clock.time), h("span", { class: "hint" }, source, m.clock.problem && ". The last answer: " + m.clock.problem)],
    ["After a crash", m.stays_after_crash ? "Stays off, because of the file crash.stop" : "Starts again by itself", h("span", { class: "hint" }, m.watchdog ? "A watchdog also ends a hang" : "No watchdog, so it cannot end a hang")],
  ]));
}

function warning(w) {
  const problem = w.problem[0].toUpperCase() + w.problem.slice(1);
  return h("p", { class: w.now ? "notice bad" : "notice" }, h("strong", {}, `${problem}, ${w.now ? "now" : span(w.ago_s) + " ago"}. `), `Please ${w.advice}.`);
}

function temperature({ measured, milli, slow, watched, fan }) {
  const words = [];
  if (fan?.found) words.push(!fan.percent ? "The fan is off" : fan.rpm ? `The fan turns at ${fan.percent} %, ${fan.rpm} rpm` : "The fan should turn, but does not");
  else if (fan) words.push("No fan found");
  if (slow) words.push("The firmware slows the CPU down");
  if (!watched) words.push("The firmware does not say whether the voltage is right");
  return [measured ? `${(milli / 1000).toFixed(1)} °C` : "Unknown, the sensor does not answer", words.length > 0 && h("span", { class: "hint" }, words.join(". "))];
}

function version(m) {
  return card("Version", facts([["Kernel built", time(m.built)]]));
}

function disks(m) {
  return h("section", { class: "card table" }, h("div", { class: "head" }, h("h2", {}, "Disks"), h("a", { href: "#/volumes" }, "Volumes and free space")),
    !m.drives.length ? h("div", { class: "empty" }, h("p", {}, "The machine has no disk."))
      : h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, "Name"), h("th", {}, "Use"), h("th", { class: "number" }, "Size"))), h("tbody", {}, m.drives.map((d) => h("tr", {},
        h("td", {}, h("span", { class: "name" }, d.name), d.model?.trim() ? h("span", { class: "hint" }, d.model.trim()) : null),
        h("td", { class: "wide" }, d.problem ? "Not usable: " + d.problem
          : d.main ? "The disk of Capybara" : d.next ? "The disk of Capybara from the next start on" : d.own ? "Has files and volumes of Capybara" : "Not used by Capybara", d.user && `, in use by ${d.user}`),
        d.bytes ? h("td", { class: "number" }, bytes(d.bytes)) : h("td"))))));
}

function network(m) {
  const n = m.network;
  return card("Network", !n.name ? h("p", {}, "The machine has no network controller that Capybara knows.") : facts([
    ["Address", n.address ? `${n.address}/${n.bits}` : "None yet"],
    ["Router", n.gateway || "None"],
    ["Name server", n.dns || "None"],
    ["Controller", n.name, h("span", { class: "hint" }, n.mac)],
    ["Packets", `${n.received} received, ${n.sent} sent, ${n.dropped} lost`],
  ]));
}

async function crashLog(node, m, look) {
  if (!m.crash_log_bytes) return node.replaceChildren(card("Crash log", h("p", { class: "quiet" }, "Capybara has not crashed, or somebody deleted the log.")));
  let text;
  try {
    text = (await (await api("GET", "/v1/machine/crash-log")).text()).trim();
  } catch (e) {
    return node.replaceChildren(card("Crash log", error(e.message)));
  }
  const count = text.match(/^=== /gm)?.length || 1;
  node.replaceChildren(card("Crash log",
    h("p", {}, `${several(count, "crash", "crashes")}, the newest first. `, h("strong", {}, "Read it before you pass it on."), " It has the last lines of the console."),
    h("pre", { class: "log", tabindex: "0" }, text),
    h("div", {}, button("Delete the log", () => dialog("Delete the crash log?", h("p", {}, `The report of ${several(count, "crash", "crashes")} is lost.`), "Delete", async () => {
      await api("DELETE", "/v1/machine/crash-log");
      look();
    }, true), "ends"))));
}

async function power(what, leave) {
  let guests = [];
  try {
    guests = (await api("GET", "/v1/guests")).filter((g) => !g.service && g.state === "running");
  } catch (e) {
    return tell("That did not work", e.message);
  }
  const again = guests.filter((g) => g.settings?.autostart).map((g) => g.name);
  const reboot = what === "reboot";
  dialog(reboot ? "Reboot the machine?" : "Power off the machine?", h("div", { class: "stack" },
    guests.length ? h("p", {}, h("strong", {}, `${list(guests.map((g) => g.name))} ${guests.length > 1 ? "end" : "ends"} at once, like after a loss of power.`), " What their Linux has not written to a disk is lost.") : h("p", {}, "No guest runs."),
    reboot ? guests.length > 0 && h("p", {}, again.length ? `${list(again)} ${again.length > 1 ? "start" : "starts"} again with the machine.` : "None of them starts again by itself.")
      : h("p", {}, "This page cannot switch the machine on again. Somebody has to do that at the machine."),
    reboot && h("p", { class: "quiet" }, "You have to log in again afterwards.")), reboot ? "Reboot" : "Power off", async () => {
    await api("POST", "/v1/machine/" + what);
    leave(reboot);
  }, true);
}
