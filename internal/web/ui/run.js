// The pages that start something new and change what is saved. The kit has what
// they share with app.js.

const choices = [
  ["container", "Container", "an image from a registry"],
  ["compose", "Compose", "several containers from a file"],
  ["vm", "Virtual machine", "Debian, a full system with apt"],
  ["process", "Process", "a Linux program"],
];
const sizes = [64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536]; // MiB
const example = `services:
  web:
    image: nginx:alpine
    ports: ["8080:80"]
`;
const mib = (n) => (n >= 1024 ? `${n / 1024} GiB` : `${n} MiB`);
const list = (text) => text.split(/[\s,]+/).filter(Boolean);
const lines = (text) => text.split("\n").map((l) => l.trim()).filter(Boolean);

export function runPage(kit) {
  const { h, set, call, bytes } = kit;
  const s = { kind: "container", named: false, storage: null, busy: false };
  let n = 0;
  const field = (label, props = {}, tag = "input") => {
    const id = `field${++n}`;
    const input = h(tag, { id, autocomplete: "off", autocapitalize: "off", spellcheck: "false", ...props });
    const text = h("label", { for: id }, label), hint = h("small");
    const node = h("div", { class: "field" }, text, input, hint);
    return { node, input, get value() { return input.value.trim(); }, set value(v) { input.value = v; }, say: (t) => set(hint, t), label: (t) => set(text, t) };
  };
  const slider = (label, max, value, show) => {
    const id = `field${++n}`, now = h("b");
    const input = h("input", { id, type: "range", min: 0, max, step: 1 });
    input.value = value;
    return { node: h("div", { class: "field" }, h("label", { for: id }, label, now), input), get value() { return +input.value; }, draw: () => { set(now, show(+input.value)); input.setAttribute("aria-valuetext", show(+input.value)); } };
  };
  const check = (label, on) => {
    const input = h("input", { type: "checkbox" });
    input.checked = on;
    return { node: h("label", { class: "check" }, input, label), input, get value() { return input.checked && !input.disabled; } };
  };

  const m = kit.live()?.machine || { memory_bytes: 1 << 30, cpus: 1 };
  const fit = sizes.filter((x) => x * 1048576 < m.memory_bytes);
  const image = field("Image", { placeholder: "nginx:alpine" });
  const program = field("Program", {}, "select");
  const file = h("input", { type: "file", hidden: true });
  const upload = h("button", { type: "button", class: "button", onclick: () => file.click() }, "Upload a program");
  const project = field("File", { value: "/shop/compose.yaml" });
  const yaml = field("What it contains", { rows: 16, placeholder: example }, "textarea");
  const name = field("Name", { maxlength: 45 });
  const ports = field("Ports, here:inside", { placeholder: "8080:80" });
  const memory = slider("Memory", fit.length - 1, Math.max(0, fit.indexOf(512)), (i) => mib(fit[i] || 64));
  const cpus = slider("CPUs", Math.min(16, m.cpus) - 1, 0, (i) => `${i + 1} of ${m.cpus}`);
  const volume = field("Volume");
  const folder = field("Folder in the container", { placeholder: "/data" });
  const grow = field("The volume can grow to, in GiB", { type: "number", min: 1, max: 512, value: 32 });
  const env = field("Environment, one NAME=value in a line", { rows: 3 }, "textarea");
  const args = field("Command");
  const auto = check("Start with the machine", true), again = check("Start again after an error", true), once = check("Try it once and save nothing", false);
  const reach = ["Everyone in my network", "Only this machine", "Its own address in my network"].map((text, i) => {
    const input = h("input", { type: "radio", name: "reach" });
    input.checked = i === 0;
    return { input, node: h("label", { class: "check" }, input, text) };
  });
  const kinds = choices.map(([kind, title, does]) => h("button", { type: "button", onclick: () => pick(kind) }, h("b", {}, title), h("span", {}, does)));
  const pair = (...nodes) => h("div", { class: "pair" }, nodes);
  const programs = h("div", { class: "pair end" }, program.node, h("div", {}, upload, file));
  const volumes = h("div", { class: "pair" }, volume.node, folder.node, grow.node);
  const looks = h("fieldset", {}, h("legend", {}, "Who can reach it"), h("div", { class: "checks" }, reach.map((r) => r.node)));
  const starts = h("fieldset", {}, h("legend", {}, "When it starts"), h("div", { class: "checks" }, auto.node, again.node, once.node));
  const strength = pair(memory.node, cpus.node), naming = pair(name.node, ports.node);

  const title = h("h2"), code = h("pre", { class: "words" }), note = h("p");
  const inUse = h("i"), mine = h("i", { class: "mine" }), left = h("span");
  const room = h("div", { class: "room" }, h("div", {}, h("span", {}, "Memory of the machine"), left), h("div", { class: "bar" }, inUse, mine));
  const trouble = h("p", { class: "trouble", role: "alert", hidden: true });
  const go = h("button", { class: "button main go" });
  const form = h("form", { class: "run", novalidate: true, onsubmit: (e) => { e.preventDefault(); start(); }, oninput: () => draw() },
    h("section", {}, h("h1", {}, "Run"), h("div", { class: "kinds", role: "group", "aria-label": "Kind" }, kinds),
      image.node, programs, project.node, yaml.node, naming, strength, volumes, args.node, env.node, looks, starts),
    h("aside", { class: "amber", "aria-label": "Summary" }, title, code, note, room, h("div", { class: "last" }, trouble, go)));
  const node = h("main", { id: "page" }, form);

  const has = (v) => !!s.storage?.disks.some((d) => d.volumes.some((o) => !o.image && o.name === v));
  const named = () => name.value;
  const forwards = () => (reach[2].input.checked ? [] : list(ports.value).map((p) => {
    const [all, protocol] = p.split("/");
    const pair = all.includes(":") ? all : `${all}:${all}`;
    return `${reach[1].input.checked && pair.split(":").length === 2 ? "127.0.0.1:" : ""}${pair}${protocol ? `/${protocol}` : ""}`;
  }));

  /** words are the settings, as the file NAME.vm has them. */
  const words = () => {
    const w = [];
    if (s.kind === "container") w.push(`run=${image.value}`);
    if (s.kind === "vm") w.push("guest=mola");
    if (s.kind === "process") w.push("guest=native", `image=${program.value}`);
    w.push(`memory=${fit[memory.value] || 64}`, `cpus=${cpus.value + 1}`);
    if (reach[2].input.checked) w.push("network=own");
    for (const f of forwards()) w.push(`forward=${f}`);
    if (volume.value) w.push(s.kind === "container" ? `mount=${volume.value}:${folder.value}` : s.kind === "vm" ? `disk=${volume.value}` : `files=${volume.value}`);
    if (s.kind !== "vm") {
      for (const e of lines(env.value)) w.push(`env=${e}`);
      for (const a of args.value.split(/\s+/).filter(Boolean)) w.push(`arg=${a}`);
    }
    if (auto.value) w.push("autostart=on");
    if (again.value) w.push("restart=on");
    return w;
  };

  /** problem is what is missing or cannot work, in the order of the form. */
  const problem = () => {
    if (s.kind === "compose") return project.value ? "" : "Choose where the file is.";
    if (s.kind === "container" && !image.value) return "Which image?";
    if (/\s/.test(image.value)) return "The name of an image has no spaces.";
    if (s.kind === "process" && !program.value) return "Upload a program first. It is a static Linux executable for this machine.";
    if (!named()) return "It needs a name.";
    if (kit.live()?.workloads.some((w) => w.name === named())) return `There already is a workload ${named()}. Choose another name.`;
    for (const f of forwards()) {
      const at = f.split("/")[0].split(":").at(-2), udp = f.endsWith("/udp");
      if (!udp && (at === "22" || at === "8443")) return `Port ${at} belongs to ${at === "22" ? "SSH" : "this console"}. Choose another one.`;
      const other = kit.live()?.workloads.find((w) => w.state === "running" && (w.ports || []).some((p) => String(p.host) === at && (p.protocol === "udp") === udp));
      if (other) return `Port ${at} already leads to ${other.name}. Choose another one.`;
    }
    if (s.kind === "container" && volume.value && !folder.value.startsWith("/")) return "Which folder of the container is to be on the volume?";
    const space = lines(env.value).find((e) => /\s/.test(e));
    if (space) return `Settings cannot have spaces, as in ${space.split("=")[0]}.`;
    return "";
  };

  const draw = () => {
    const kind = s.kind, compose = kind === "compose";
    kinds.forEach((b, i) => b.setAttribute("aria-pressed", String(choices[i][0] === kind)));
    image.node.hidden = kind !== "container";
    programs.hidden = kind !== "process";
    project.node.hidden = yaml.node.hidden = !compose;
    naming.hidden = strength.hidden = volumes.hidden = looks.hidden = starts.hidden = room.hidden = compose;
    folder.node.hidden = once.node.hidden = kind !== "container";
    args.node.hidden = env.node.hidden = compose || kind === "vm";
    args.label(kind === "process" ? "Arguments" : "Command, if not that of the image");
    volume.label(kind === "vm" ? "Volume for the system" : kind === "process" ? "Volume for its files" : "Keep a folder on a volume");
    if (!s.named && kind === "container") name.value = image.value.split("/").at(-1).split(/[:@]/)[0].replace(/[^\w.-]/g, "");
    once.input.disabled = reach[2].input.checked;
    auto.input.disabled = again.input.disabled = kind === "container" && once.value;
    ports.input.disabled = reach[2].input.checked;
    ports.say(reach[2].input.checked ? "With its own address, all its ports are there." : "");
    const fresh = !!volume.value && s.storage && !has(volume.value);
    grow.node.hidden = !fresh;
    volume.say(!volume.value ? (kind === "vm" ? "Without one, changes are gone when it ends." : "") : fresh ? "A new volume. It only takes the space that it needs." : s.storage ? "It is there already." : "");
    memory.draw();
    cpus.draw();

    const bundled = kit.live()?.bundled || [];
    const needs = { container: "timmy", compose: "timmy", vm: "mola" }[kind];
    const missing = needs && kit.live() && !bundled.includes(needs) ? `This version of Capybara came without ${needs === "timmy" ? "Timmy, which runs containers" : "Mola, which runs Debian"}. Install the default image for it.` : "";
    const saves = !(kind === "container" && once.value);
    set(title, compose ? "The same as a command" : saves ? `What it saves as /${named() || "NAME"}.vm` : "It saves nothing");
    set(code, compose ? `timmy compose -f ${project.value} up -d` : words().map((w) => (w.startsWith("env=") ? `${w.split("=").slice(0, 2).join("=")}=\u2026` : w)).join("\n"));
    set(note, compose ? "Ports, volumes and memory come from the file. After a restart of the machine, start it here again."
      : saves ? "You can change the file here, over SFTP or in the shell. It has passwords as plain text." : "It is gone when it ends, and after a restart of the machine.");
    const live = kit.live();
    if (live) {
      const all = live.machine.memory_bytes, used = all - live.machine.memory_free_bytes, more = (fit[memory.value] || 64) * 1048576;
      inUse.style.width = `${(used / all) * 100}%`;
      mine.style.width = `${Math.min(1 - used / all, more / all) * 100}%`;
      set(left, used + more > all ? "not enough is free" : `${bytes(all - used - more)} stays free`);
    }
    const why = missing || problem();
    s.why = why;
    set(go, s.busy ? "Starting\u2026" : compose ? "Start the project" : `Start ${named()}`);
    go.disabled = s.busy || !!missing;
  };
  const complain = (text) => { set(trouble, text); trouble.hidden = !text; };

  const pick = (kind) => {
    s.kind = kind;
    complain("");
    if (kind === "vm") { if (!s.named) name.value = "debian"; if (!volume.value) volume.value = named(); }
    if (kind === "compose") open();
    draw();
  };
  /** open shows the file of a project that is there already. */
  const open = async () => {
    const path = project.value;
    if (yaml.value && !s.loaded) return; // somebody wrote it here
    try {
      const text = await (await call("GET", `text?path=${encodeURIComponent(path)}`)).text();
      if (path !== project.value) return;
      yaml.input.value = text;
      s.loaded = true;
      project.say("The file is there. Your changes replace it.");
    } catch {
      if (s.loaded) yaml.input.value = "";
      s.loaded = false;
      project.say("A new file. Start writes it, with its folder.");
    }
    draw();
  };
  name.input.addEventListener("input", () => { s.named = !!name.input.value; });
  project.input.addEventListener("change", open);

  const load = async () => {
    try { s.storage = await (await call("GET", "storage")).json(); } catch { return; }
    const chosen = program.input.value;
    const images = s.storage.disks.flatMap((d) => d.volumes).filter((v) => v.image);
    program.input.replaceChildren(...images.map((v) => h("option", { value: v.name }, v.name)));
    if (images.some((v) => v.name === chosen)) program.input.value = chosen;
    if (!images.length) program.input.append(h("option", { value: "" }, "none yet"));
    draw();
  };
  file.addEventListener("change", async () => {
    const f = file.files[0];
    if (!f) return;
    const to = f.name.replace(/\.(elf|bin|gz)$/, "").replace(/[^\w.-]/g, "-").slice(0, 32);
    complain("");
    upload.disabled = true;
    try {
      await kit.send("POST", `volume/import?program=1&name=${encodeURIComponent(to)}`, f, (part) => set(upload, `${Math.round(part * 100)}%`));
      await load();
      program.input.value = to;
      if (!s.named) name.value = to;
    } catch (e) { complain(kit.say(e)); }
    file.value = "";
    upload.disabled = false;
    set(upload, "Upload a program");
    draw();
  });

  const start = async () => {
    draw();
    complain(s.why);
    if (s.why || s.busy) return;
    s.busy = true;
    draw();
    try {
      if (s.kind === "compose") {
        await call("POST", "compose", JSON.stringify({ path: project.value, text: yaml.value ? yaml.input.value : "" }));
        location.hash = "#";
        return;
      }
      // Ask again, because somebody else can have made the volume.
      if (volume.value) await load();
      const fresh = volume.value && !has(volume.value) ? [{ name: volume.value, mib: Math.round(+grow.value * 1024) || 0 }] : [];
      await call("POST", "run", JSON.stringify({ name: named(), text: `${words().join("\n")}\n`, volumes: fresh, once: s.kind === "container" && once.value }));
      location.hash = kit.link(named());
    } catch (e) { complain(kit.say(e)); }
    s.busy = false;
    draw();
  };
  node.ready = () => { load(); draw(); image.input.focus(); };
  node.update = draw;
  return node;
}

export function editPage(kit, name) {
  const { h, set, call } = kit;
  const text = h("textarea", { id: "settings", rows: 18, spellcheck: "false", autocomplete: "off", autocapitalize: "off", disabled: true });
  const trouble = h("p", { class: "trouble", role: "alert", hidden: true });
  const complain = (t) => { set(trouble, t); trouble.hidden = !t; };
  const save = h("button", { class: "button main", disabled: true }, "Save"), both = h("button", { type: "button", class: "button", disabled: true }, "Save and restart");
  const store = async (restart) => {
    complain("");
    if (restart && !await kit.ask(`Restart ${name}?`, "It ends at once, like after a loss of power. What it has not written to a disk is lost.", "Save and restart")) return;
    save.disabled = both.disabled = true;
    try {
      await call("PUT", `settings/${encodeURIComponent(name)}`, JSON.stringify({ text: `${text.value.trim()}\n` }));
      if (restart) await call("POST", `workload/${encodeURIComponent(name)}/restart`);
      location.hash = kit.link(name);
    } catch (e) { complain(kit.say(e)); }
    save.disabled = both.disabled = false;
  };
  both.addEventListener("click", () => store(true));
  const words = [["memory=512", "MiB, for Linux"], ["cpus=2", "how many it may use"], ["forward=8080:80", "a port here, and inside"], ["forward=127.0.0.1:8080:80", "only from this machine"],
    ["network=own", "an address of its own"], ["mount=data:/srv", "a volume at a folder"], ["disk=data", "a whole volume"], ["env=NAME=value", "environment, as plain text"], ["arg=word", "one word of the command"],
    ["autostart=on", "with the machine"], ["restart=on", "again after an error"], ["restart=always", "again whenever it ends"]];
  const node = h("main", { id: "page" }, h("form", { class: "run", onsubmit: (e) => { e.preventDefault(); store(false); } },
    h("section", {}, h("h1", {}, name), h("div", { class: "field" }, h("label", { for: "settings" }, `/${name}.vm, one setting in a line`), text), trouble,
      h("div", { class: "actions" }, save, both, h("a", { class: "button", href: kit.link(name) }, "Cancel"))),
    h("aside", { class: "amber", "aria-label": "Help" }, h("h2", {}, "Settings"), h("dl", { class: "help" }, words.flatMap(([k, v]) => [h("dt", {}, k), h("dd", {}, v)])),
      h("p", {}, "Changes count from the next start on. Volumes have to be there already."))));
  node.update = () => { both.hidden = kit.live()?.workloads.find((w) => w.name === name)?.state !== "running"; };
  node.ready = async () => {
    try {
      text.value = (await (await call("GET", `text?path=${encodeURIComponent(`/${name}.vm`)}`)).text()).trim().split(/\s+/).join("\n");
      text.disabled = save.disabled = both.disabled = false;
      text.focus();
    } catch (e) { complain(kit.say(e)); }
  };
  return node;
}
