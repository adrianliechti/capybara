// The guests: what runs, their settings, and a new one.
import { api, at, busy, button, bytes, check, dialog, diskTitle, error, facts, field, h, head, lead, list, loss, open, several, show, sign, span, tell, tile, watch } from "./lib.js";

export function state(g) {
  const text = { running: "Running", waiting: g.starts_in_s ? `Starts again in ${g.starts_in_s} s` : "Starts again", off: "Off" }[g.state];
  return h("span", { class: "state " + g.state }, text);
}

// actions has the buttons that fit the state.
export function actions(g, look, inConsole = false) {
  const problem = (e) => tell("That did not work", e.message);
  const start = button("Start", (e) => busy(e.currentTarget, () => api("POST", at("guests", g.name, "/start")).catch(problem).then(look)), inConsole ? "primary" : "");
  const stop = button("Stop", () => stopGuest(g, look), "ends", { "aria-label": "Stop " + g.name });
  const link = !inConsole && (g.state === "running" || g.log) && h("a", { class: "button", href: `#/guests/${g.name}/console`, "aria-label": "Console of " + g.name }, g.state === "running" ? "Console" : "Last output");
  start.setAttribute("aria-label", "Start " + g.name);
  return h("div", { class: "actions" }, link, g.state === "off" ? start : stop);
}

function stopGuest(g, look) {
  if (g.state === "waiting") {
    dialog(`Keep ${g.name} off?`, h("p", {}, "It was going to start again by itself."), "Keep it off", async () => {
      await api("POST", at("guests", g.name, "/stop"));
      look();
    });
    return;
  }
  dialog(`Stop ${g.name} now?`, h("div", { class: "stack" },
    h("p", {}, `This is like pulling the plug. ${g.name} loses all changes that are still in memory.`),
    !g.settings?.disks.length && !g.settings?.files && h("p", {}, h("strong", {}, "This guest has no disk, so all its changes are lost.")),
    g.settings?.guest === "native" ? h("p", { class: "quiet" }, "Use Ctrl-C in the console to let the application handle an interrupt.")
      : h("p", { class: "quiet" }, "To shut it down in order, type ", h("code", {}, "poweroff"), " in its console (", h("code", {}, "poweroff -f"), " with BusyBox).")),
  "Stop", async () => {
    await api("POST", at("guests", g.name, "/stop"));
    look();
  }, true);
}

// load measures how much of a CPU each guest takes, from two looks at it.
function load() {
  const before = new Map();
  return (guests) => {
    const now = performance.now();
    const rates = new Map();
    for (const g of guests) {
      if (g.state !== "running") continue;
      const old = before.get(g.id + g.name);
      if (old && g.cpu_ms >= old.cpu && now - old.at > 500) {
        const rate = 100 * (g.cpu_ms - old.cpu) / (now - old.at);
        rates.set(g.id, Math.min(Math.round(rate), 100 * g.cpus) + " %");
      } else if (old) rates.set(g.id, old.rate);
      if (!old || now - old.at > 500) before.set(g.id + g.name, { cpu: g.cpu_ms, at: now, rate: rates.get(g.id) || "" });
    }
    return rates;
  };
}

const ports = (g) => (g.settings?.ports || []).map((p) => `${p.host} → ${p.guest}`).join(", ");

export function address(g) {
  if (g.address_in_use) return "Its address is in use by another device";
  if (g.address) return g.address;
  if (g.state === "running" && g.own_address) return "Waits for an address";
  const own = g.settings?.network === "own";
  if (own) return g.settings.address ? g.settings.address.split("/")[0] : "Its own, from the router";
  return ports(g) ? "Ports " + ports(g) : "";
}

const restarts = (g) => (g.restarts || g.state === "waiting") && g.last_end &&
  (g.state === "waiting" ? "after " + g.last_end : `Started again ${several(g.restarts, "time")}, the last after ${g.last_end}`);

export const waitingRow = () => h("p", { class: "quiet", role: "status" }, "One moment…");

export function guestsPage(main) {
  const top = h("div"), body = h("div", { class: "stack" }, waitingRow());
  const rate = load();
  let turn = 0, disks = [];
  main.append(head(null, "Guests", "Your virtual machines, and what they are using right now.", h("a", { class: "button primary", href: "#/new" }, sign("add"), "New guest")), top, body);
  const look = watch(async () => {
    let guests, machine;
    try {
      // The space on the disks changes slowly.
      [guests, machine, disks] = await Promise.all([api("GET", "/v1/guests"), api("GET", "/v1/machine"), turn++ % 5 ? disks : api("GET", "/v1/volumes").catch(() => disks)]);
    } catch (e) {
      return show(top, error(e.message));
    }
    const rates = rate(guests);
    guests = guests.filter((g) => !g.service && (g.settings || g.state !== "off" || g.bundled));
    show(top, machine.guests_held ? h("p", { class: "notice", role: "status" },
      `Capybara OS crashed ${machine.crash_row} times in a row, so no guest started by itself. You can start them here. They start by themselves again after you reboot the machine. `,
      h("a", { href: "#/machine" }, "Look at the crash log")) : "");
    if (!guests.length) {
      return show(body, h("div", { class: "card empty" }, h("h2", {}, "Nobody here yet"),
        h("p", {}, "Guests are virtual machines with Linux. A new one has a disk of its own and is ready in a few seconds."),
        h("a", { class: "button primary", href: "#/new" }, "Create your first guest")));
    }
    show(body, tiles(guests, machine, disks, rates), h("div", { class: "card table" }, h("table", {},
      h("thead", {}, h("tr", {}, ["Name", "State", "Network"].map((t) => h("th", {}, t)), h("th", { class: "number" }, "CPU"), h("th", { class: "number" }, "Memory"), h("th", {}, h("span", { class: "unseen" }, "Actions")))),
      h("tbody", {}, guests.map((g) => h("tr", {},
        lead("guest", h("a", { class: "name", href: "#/guests/" + g.name }, g.name),
          g.problem ? h("span", { class: "hint" }, "Its settings have a mistake") : !g.settings && g.bundled && g.state === "off" ? h("span", { class: "hint" }, "Came with this machine. It forgets its changes") : null,
          restarts(g) ? h("span", { class: "hint" }, restarts(g)) : null),
        h("td", {}, state(g)),
        address(g) ? h("td", { class: "wide" }, address(g)) : h("td"),
        rates.get(g.id) ? h("td", { class: "number", "data-label": "CPU" }, rates.get(g.id)) : h("td"),
        g.memory_bytes ? h("td", { class: "number", "data-label": "Memory" }, bytes(g.memory_bytes)) : h("td"),
        h("td", { class: "wide" }, actions(g, () => look.now()))))))));
  }, 2000);
  return look;
}

function tiles(guests, machine, disks, rates) {
  const runs = guests.filter((g) => g.state === "running"), waits = guests.filter((g) => g.state === "waiting").length;
  const load = runs.reduce((sum, g) => sum + parseInt(rates.get(g.id) || 0), 0) / machine.cpus;
  const used = machine.memory_bytes - machine.memory_free_bytes, main = disks.find((d) => !d.disk && d.volumes_ready);
  const full = (part, all) => (part > all * 0.9 ? "attention" : "");
  return h("div", { class: "tiles" },
    tile("guests", "Running guests", String(runs.length), guests.length, waits ? `${several(waits, "guest")} will start again` : runs.length === guests.length ? "All of them are up" : "The others are off", { class: waits ? "attention" : "" }),
    tile("machine", "CPU", runs.length && !rates.size ? "…" : Math.round(load) + " %", null, `Used by guests, out of ${several(machine.cpus, "CPU")}`),
    tile("memory", "Memory", bytes(used), bytes(machine.memory_bytes), "Used by Capybara OS and guests", { href: "#/machine", class: full(used, machine.memory_bytes) }),
    main ? tile("volume", "Free space", bytes(main.free), bytes(main.total), "For volumes on the main disk", { href: "#/volumes", class: full(main.total - main.free, main.total) })
      : tile("volume", "Free space", "None", null, "The main disk has no place for volumes", { href: "#/volumes" }));
}

export function guestPage(main, name) {
  const top = h("div"), now = h("div", { class: "row" }), about = h("div", {}, waitingRow()), form = h("div");
  const rate = load();
  let shown = false;
  main.append(head(["Guests", "#/guests"], name, "", now), top, about, form);
  let guest = null;
  const look = watch(async () => {
    let guests;
    try {
      guests = await api("GET", "/v1/guests");
      show(top, "");
    } catch (e) {
      return show(top, error(e.message));
    }
    const rates = rate(guests);
    const g = guest = guests.find((g) => g.name === name && !g.service);
    if (!g) {
      show(now, "");
      form.replaceChildren();
      return show(about, h("div", { class: "card empty" }, h("h2", {}, `There is no guest ${name}`), h("p", {}, "Somebody may have deleted it."), h("a", { class: "button", href: "#/guests" }, "All guests")));
    }
    show(now, state(g), actions(g, () => look.now()));
    show(about, h("div", { class: "card" }, facts([
      g.state === "running" && ["Runs for", span(g.uptime_s)],
      rates.get(g.id) && ["CPU", `${rates.get(g.id)} of ${several(g.cpus, "CPU")}`],
      g.memory_bytes > 0 && ["Memory in use", bytes(g.memory_bytes)],
      ["Network", address(g) || "Shares the address of the machine"],
      ["Started again", restarts(g) || "Never"],
    ])));
    if (!shown) {
      shown = true;
      form.replaceChildren(await settingsCard(name, g, () => guest, look.now));
    }
  }, 2000);
  return look;
}

async function settingsCard(name, g, current, look) {
  if (!g.settings) {
    return h("div", { class: "card" }, h("h2", {}, "Settings"), h("p", {}, `${name} came with the machine and has no settings. What you change in it is lost when it ends.`),
      h("p", {}, "To keep data, make a guest of your own with a disk."), h("div", {}, h("a", { class: "button", href: "#/new" }, "New guest")));
  }
  const problem = h("div", { role: "status" });
  let form;
  try {
    form = await settingsForm(g.settings, name);
  } catch (e) {
    return error(e.message);
  }
  const save = h("button", { type: "submit", class: "primary" }, "Save");
  const node = h("form", {
    class: "card",
    onsubmit: (e) => {
      e.preventDefault();
      busy(save, async () => {
        try {
          await api("PUT", at("guests", name), form.read());
          problem.replaceChildren(h("p", { class: "notice good" }, current()?.state === "running"
            ? `Saved. ${name} runs with the old settings until it stops and starts again.` : `Saved. ${name} has the new settings from its next start on.`));
          look();
        } catch (e) {
          problem.replaceChildren(error(e.message));
        }
      });
    },
  }, h("h2", {}, "Settings"), g.problem && error(`The settings have a mistake: ${g.problem}. Correct and save them.`), form.node, problem, h("div", { class: "actions" }, save));
  return h("div", { class: "stack" }, node, h("div", { class: "card" }, h("h2", {}, "Delete"),
    h("p", {}, "This deletes the settings. You decide what happens to the volumes."), h("div", {}, button("Delete guest", () => deleteGuest(current() || g), "ends"))));
}

async function deleteGuest(g) {
  if (g.state !== "off") {
    return void tell(`${g.name} still runs`, "Stop it first. Then you can delete it.");
  }
  let volumes = [];
  try {
    volumes = (await api("GET", "/v1/volumes")).flatMap((d) => d.volumes).filter((v) => !v.image && (g.settings.files === v.name || g.settings.disks.includes(v.name)));
  } catch { /* the dialog then offers the settings only */ }
  dialog(`Delete the guest ${g.name}?`, h("div", { class: "stack" }, h("p", {}, "Its settings are lost."),
    volumes.map((v) => {
      const others = v.needed_by.filter((n) => n !== g.name);
      return check(`Delete the volume ${v.name} too`, "volume:" + v.name, false,
        loss(v) + (others.length ? ` ${list(others)} ${others.length > 1 ? "need" : "needs"} it too.` : ""));
    })), "Delete", async (data) => {
    await api("DELETE", at("guests", g.name));
    const kept = [];
    for (const v of volumes) if (data.has("volume:" + v.name)) await api("DELETE", at("volumes", v.name)).catch((e) => kept.push(`${v.name}: ${e.message}`));
    open("#/guests", kept.length && (() => tell("The guest is deleted, but not all volumes", ...kept)));
  }, true);
}

// settingsForm has the common keys of NAME.vm. The new guest puts its own
// choice of a disk before the others.
async function settingsForm(s, name, disk) {
  const [disks, machine, guests] = await Promise.all([api("GET", "/v1/volumes"), api("GET", "/v1/machine"), api("GET", "/v1/guests")]);
  const volumes = disks.flatMap((d) => d.volumes);
  const whole = machine.drives.filter((d) => /^(usb|sata)/.test(d.name) && !d.main && !d.own && !d.problem);
  const select = (options, value) => {
    if (value && !options.some(([v]) => v === value)) options.push([value, value + " (does not exist)"]);
    return h("select", {}, options.map(([v, text]) => h("option", { value: v, selected: v === value }, text)));
  };

  // What it runs. Without an image it is the guest that came with the machine.
  const images = volumes.filter((v) => v.image).map((v) => ["image " + v.name, `${v.name}, an uploaded image`]);
  if (machine.bundled_guest) images.unshift(["guest " + machine.bundled_guest, `${machine.bundled_guest}, built in`]);
  const runs = s.image ? "image " + s.image : s.guest ? "guest " + s.guest : images[0]?.[0] || "";
  const image = select(images, runs);
  const program = images.length ? field("Runs", image, "Upload a launcher or a native application under Volumes.")
    : h("p", { class: "notice" }, "This machine has no image that could run. ", h("a", { href: "#/volumes" }, "Upload one under Volumes"), ", such as ", h("code", {}, "debian.elf"), ", which ", h("code", {}, "make guest-debian"), " builds.");

  const native = check("Run as a native application", "native", s.guest === "native", "For a static Linux executable built for this CPU.");
  const files = select([["", "Temporary, cleared on exit"], ...volumes
    .filter((v) => !v.image && !v.name.includes(":") && v.size >= 8 * 2 ** 20 && v.size <= 4 * 2 ** 30)
    .map((v) => [v.name, `${v.name}, ${bytes(v.size)}`])], s.files || "");
  const words = (list) => h("input", { type: "text", value: (list || []).join(" "), autocapitalize: "off", autocomplete: "off", spellcheck: "false" });
  const args = words(s.args), env = words(s.env);
  const app = h("fieldset", { class: "options" }, h("legend", {}, "Application"),
    field("Private files", files, "Use an empty volume or an existing Capybara filesystem on the main disk. Create one under Volumes."),
    field("Arguments", args, "Separate arguments with spaces. Quotes have no special meaning."),
    field("Environment", env, "Separate NAME=value pairs with spaces. Settings are stored in plain text."));
  function application() {
    native.hidden = !image.value.startsWith("image ");
    app.hidden = native.hidden || !native.firstChild.checked;
    if (disk) disk.hidden = disk.disabled = !app.hidden;
  }
  image.onchange = native.firstChild.onchange = application;
  application();

  const memory = h("input", { type: "number", min: 64, max: 65536, step: 1, required: true, value: s.memory, inputmode: "numeric" });
  const cpus = h("input", { type: "number", min: 1, max: 16, step: 1, required: true, value: s.cpus, inputmode: "numeric" });

  // Disks
  const rows = h("div", { class: "options" });
  const choices = [...volumes.filter((v) => !v.image).map((v) => [v.name, `${v.name}, ${bytes(v.size)}`]), ...whole.map((d) => [d.name, `${d.name}, the whole disk${d.model ? " " + d.model.trim() : ""}`])];
  const addDisk = button([sign("add"), "Add a disk"], () => { row(""); rows.lastChild.querySelector("select").focus(); });
  const most = 4 - (disk ? 1 : 0);
  function row(value) {
    const input = select([["", "Choose a volume"], ...choices], value);
    input.setAttribute("aria-label", "Disk");
    input.required = true;
    const node = h("div", { class: "row" }, input, button("Remove", () => { node.remove(); addDisk.hidden = false; addDisk.focus(); }, "", { "aria-label": "Remove this disk from the guest" }));
    rows.append(node);
    addDisk.hidden = rows.childNodes.length >= most;
  }
  s.disks.forEach(row);
  if (!choices.length) addDisk.hidden = true;

  // Network
  const own = h("input", { type: "radio", name: "network", value: "own", checked: s.network === "own" });
  const shared = h("input", { type: "radio", name: "network", value: "shared", checked: s.network !== "own" });
  const fixed = h("input", { type: "text", value: s.address, placeholder: "192.168.1.50/24,192.168.1.1", autocapitalize: "off", spellcheck: "false" });
  const forwards = h("div", { class: "options" });
  const hint = h("p", { class: "hint", role: "status" });
  const addPort = button([sign("add"), "Add a port"], () => { port({ host: "", guest: "" }); forwards.lastChild.querySelector("input").focus(); });
  const number = (value, label) => h("input", { type: "number", min: 1, max: 65535, required: true, value: value || "", inputmode: "numeric", "aria-label": label, oninput: taken });
  function port(p) {
    const node = h("div", { class: "row port" }, number(p.host, "Port of the machine"), h("span", { "aria-hidden": "true" }, "→"), number(p.guest, "Port of the guest"),
      button("Remove", () => { node.remove(); addPort.hidden = false; addPort.focus(); taken(); }, "", { "aria-label": "Remove this port" }));
    forwards.append(node);
    addPort.hidden = forwards.childNodes.length >= 8;
  }
  const allPorts = () => [...forwards.childNodes].map((node) => {
    const [host, guest] = [...node.querySelectorAll("input")].map((i) => Number(i.value));
    return { host, guest };
  });
  function taken() {
    const same = allPorts().flatMap(({ host }) => guests.filter((g) => host && g.name !== name && g.settings?.network !== "own" && own.checked === false && g.settings?.ports.some((p) => p.host === host)).map((g) => `${g.name} also has port ${host}.`));
    hint.textContent = same.length ? same.join(" ") + " Only one of them can run at a time." : "";
  }
  s.ports.forEach(port);
  const inOwn = h("div", { class: "inside" }, field("Fixed address (optional)", fixed, "Address, bits of the network and the router. Without it, the router gives the guest an address."));
  const inShared = h("div", { class: "inside" }, h("p", { class: "hint" }, "Ports of the machine that lead to the guest:"), forwards, hint, h("div", {}, addPort));
  const network = () => { inOwn.hidden = !own.checked; inShared.hidden = own.checked; taken(); };
  own.onchange = shared.onchange = network;
  network();
  taken();

  const autostart = check("Start with the machine", "autostart", s.autostart);
  const restart = check("Start again after an error", "restart", s.restart, "Also if its Linux crashes. Not after a shutdown or Stop.");
  const node = h("div", { class: "stack" },
    program, native, app, disk,
    h("fieldset", { class: "options", hidden: !!disk && !choices.length }, h("legend", {}, disk ? "More disks" : "Disks"), rows, h("div", {}, addDisk)),
    h("div", { class: "pair" }, field("Memory in MiB", memory, `The machine has ${bytes(machine.memory_bytes)}, ${bytes(machine.memory_free_bytes)} are free.`),
      field("CPUs", cpus, `The machine has ${machine.cpus}.`)),
    h("fieldset", { class: "options" }, h("legend", {}, "Network"),
      h("label", { class: "check" }, shared, h("span", {}, "Shares the address of the machine")), inShared,
      h("label", { class: "check" }, own, h("span", {}, "Has its own address", h("span", { class: "hint" }, "Like another computer in your network, with all its ports."))), inOwn),
    h("fieldset", { class: "options" }, h("legend", {}, "Start"), autostart, restart),
    s.other?.length > 0 && h("p", { class: "hint" }, "These settings stay as they are: ", h("code", {}, s.other.join(" "))));
  return {
    node,
    empty: !images.length,
    read() {
      const [kind, value] = [image.value.split(" ")[0], image.value.slice(6)];
      return {
        image: kind === "image" ? value : "", guest: !app.hidden ? "native" : kind === "guest" ? value : "", memory: Number(memory.value), cpus: Number(cpus.value),
        ...(!app.hidden && { files: files.value, args: args.value.split(/\s+/).filter(Boolean), env: env.value.split(/\s+/).filter(Boolean) }),
        disks: [...rows.querySelectorAll("select")].map((i) => i.value), ports: allPorts(), network: own.checked ? "own" : "shared",
        address: own.checked ? fixed.value.trim() : "", autostart: autostart.firstChild.checked, restart: restart.firstChild.checked, other: s.other || [],
      };
    },
  };
}

// The page for a new guest: one form, one request.
export function newGuestPage(main) {
  const body = h("div", {}, waitingRow());
  main.append(head(["Guests", "#/guests"], "New guest", "Ready in a few seconds. You can change all of this later."), body);
  build(body).catch((e) => body.replaceChildren(error(e.message)));
}

async function build(body) {
  const disks = await api("GET", "/v1/volumes");
  const places = disks.filter((d) => d.volumes_ready);
  const volumes = disks.flatMap((d) => d.volumes).filter((v) => !v.image);
  const name = h("input", { type: "text", required: true, maxlength: 45, pattern: "[A-Za-z0-9._\\-]+", autocapitalize: "off", autocomplete: "off", spellcheck: "false", placeholder: "web" });

  // The first disk
  let kind = places.length ? "new" : "none";
  const size = h("input", { type: "number", min: 1, max: 512, step: 1, value: 8, inputmode: "numeric" });
  const place = h("select", {}, places.map((d) => h("option", { value: d.disk && d.disk + ":" }, `${diskTitle(d.disk)}, ${bytes(d.free)} free`)));
  const from = h("select", {}, volumes.map((v) => h("option", { value: v.name }, `${v.name}, ${bytes(v.size)}, ${bytes(v.used)} used`)));
  const old = h("select", {}, volumes.map((v) => h("option", { value: v.name, disabled: !!v.user }, `${v.name}, ${bytes(v.size)}${v.user ? ", in use by " + v.user : ""}`)));
  const parts = {
    new: ["A new, empty volume", h("div", { class: "inside" }, field("Size in GiB", size, "It only takes the space that the guest fills. Debian needs 4 GiB or more."), places.length > 1 && field("On", place))],
    clone: ["A clone of a volume", h("div", { class: "inside" }, field("Clone of", from, "Both have the same contents at first and go their own ways from then on. If a guest uses it now, the clone is like its disk after a loss of power."))],
    old: ["A volume that is there already", h("div", { class: "inside" }, field("Volume", old))],
    none: ["None", h("div", { class: "inside" }, h("p", { class: "hint" }, "The guest forgets everything when it ends."))],
  };
  if (!places.length) delete parts.new;
  if (!volumes.length) delete parts.clone, delete parts.old;
  const choose = () => { for (const key in parts) parts[key][1].hidden = key !== kind; };
  const disk = h("fieldset", { class: "options" }, h("legend", {}, "Disk"), Object.entries(parts).map(([key, [text, inside]]) => [
    h("label", { class: "check" }, h("input", { type: "radio", name: "disk", checked: key === kind, onchange: () => { kind = key; choose(); } }), h("span", {}, text)), inside]));
  choose();

  const form = await settingsForm({ image: "", guest: "", memory: 512, cpus: 1, disks: [], ports: [], network: "shared", address: "", autostart: true, restart: true }, "", disk);
  const start = check("Start it now", "start", true);
  const problem = h("div");
  const create = h("button", { type: "submit", class: "primary", disabled: form.empty }, "Create guest");
  body.replaceChildren(h("form", {
    class: "card",
    onsubmit: (e) => {
      e.preventDefault();
      busy(create, async () => {
        problem.replaceChildren();
        const settings = form.read();
        const request = { name: name.value, settings, start: start.firstChild.checked };
        if (settings.guest !== "native") {
          if (kind === "new") request.new_disk = { name: place.value + name.value, size_mib: size.value * 1024, from: "" };
          if (kind === "clone") request.new_disk = { name: (from.value.includes(":") ? from.value.split(":")[0] + ":" : "") + name.value, size_mib: 0, from: from.value };
          if (kind === "old") settings.disks.unshift(old.value);
        }
        try {
          const { problem: why } = await api("POST", "/v1/guests", request);
          open("#/guests/" + name.value + (request.start && !why ? "/console" : ""), why &&
            (() => tell(`${name.value} did not start`, "The guest is there, but it could not start: " + why, "You can change its settings and try again.")));
        } catch (e) {
          problem.replaceChildren(error(e.message));
        }
      });
    },
  }, field("Name", name, "Letters, digits, dots, dashes and underscores. The disk gets the same name."), form.node, start, problem, h("div", { class: "actions" }, create)));
  name.focus();
}
