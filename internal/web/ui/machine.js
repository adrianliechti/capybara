// The page with versions, health, network, events and access.

export function machinePage(kit) {
  const { h, set, call, bytes, percent } = kit;
  let v = null, seen = "", at = 0, busy = "";
  const heading = h("h1", {}, "Machine"), about = h("p", { class: "soft" });
  const restart = h("button", { type: "button", class: "button", onclick: () => power("restart") }, "Restart"), off = h("button", { type: "button", class: "button", onclick: () => power("off") }, "Power off");
  const slots = h("div", { class: "slots" }), vitals = h("div", { class: "vitals" }), warnings = h("div");
  const network = h("p", { class: "soft" }), ports = h("tbody"), events = h("ol"), access = h("section", { class: "amber access", "aria-label": "Access" });
  const button = (text, onclick, main) => h("button", { type: "button", class: `button${main ? " main" : ""}`, onclick }, text);

  /** act does something, shows why it did not work, and looks again. */
  const act = async (what, now = "") => {
    busy = now;
    draw();
    try { await what(); kit.problem(""); } catch (e) { kit.problem(kit.say(e)); }
    busy = "";
    seen = "";
    await load();
  };
  const running = () => (kit.live()?.workloads || []).filter((w) => w.state === "running").length;
  const stops = () => { const n = running(); return n ? ` ${n === 1 ? "One workload stops" : `${n} workloads stop`}, like after a loss of power.` : ""; };
  const power = async (action) => {
    const [title, text, yes, now] = {
      restart: ["Restart the machine?", "Sign in again when it is back.", "Restart", "It restarts"],
      off: ["Power off?", "Somebody has to turn it on again at the machine.", "Power off", "It powers off"],
      install: ["Install and restart?", "If the new version does not work for a minute, the current one comes back. Sign in again when it is back.", "Install it", "Installing, this can take minutes"],
      switch: ["Go back to the other version?", "It has to work for a minute, or this one comes back. Sign in again when it is back.", "Go back", "It restarts with the other version"],
    }[action];
    if (await kit.ask(title, text + stops(), yes)) act(() => call("POST", "power", JSON.stringify({ action })), now);
  };
  const upload = () => {
    const input = h("input", { type: "file", accept: ".update" });
    input.addEventListener("change", () => {
      const f = input.files[0];
      if (f) act(() => kit.send("PUT", "update", f, (part) => { busy = part < 1 ? `Uploading, ${percent(part)}` : "Checking the update"; draw(); }), "Uploading");
    });
    input.click();
  };
  const password = async () => {
    const secret = { type: "password", required: true };
    const x = await kit.fill("Change the password", "It is for root, here and over SSH. All other sessions end.", [["old", "Current password", { ...secret, autocomplete: "current-password" }],
      ["fresh", "New password, 8 characters or more", { ...secret, minlength: 8, autocomplete: "new-password" }], ["again", "New password again", { ...secret, autocomplete: "new-password" }]], "Change it");
    if (!x) return;
    if (x.fresh !== x.again) return kit.problem("The two new passwords are different, so nothing changed.");
    act(() => call("POST", "password", JSON.stringify({ old: x.old, new: x.fresh })));
  };
  const key = async () => {
    const x = await kit.fill("Add a public key", "Paste the line of a file such as id_ed25519.pub. Who has its private key can manage everything here.", [["key", "Public key", { required: true, placeholder: "ssh-ed25519 AAAA\u2026 name" }]], "Add it");
    if (x) act(() => call("POST", "key", JSON.stringify({ key: x.key })));
  };
  const forget = async (k) => {
    if (await kit.ask("Remove this key?", `${k.comment || k.print} cannot sign in any more. Sessions that are open go on.`, "Remove it")) act(() => call("DELETE", `key?print=${encodeURIComponent(k.print)}`));
  };
  const service = async (name, on) => {
    if (!on && !await kit.ask(name === "ssh" ? "Turn SSH off?" : "Turn this console off?", name === "ssh" ? "Every SSH and SFTP session ends." : "You need the machine itself or SSH to turn it on again, with web on.", "Turn it off")) return;
    if (name === "web") {
      try { await call("POST", "access", JSON.stringify({ service: name, on })); kit.leave(); } catch (e) { kit.problem(kit.say(e)); }
      return;
    }
    act(() => call("POST", "access", JSON.stringify({ service: name, on })));
  };

  const draw = () => {
    if (!v) return;
    const u = v.update, takes = !!u.machine;
    set(heading, busy || (u.staged ? "An update is ready" : u.state === "trial" ? "A new version is on trial" : "Machine"));
    restart.hidden = u.staged;
    restart.disabled = off.disabled = !!busy || u.busy;
    const slot = (kind, title, name, text, ...actions) => h("div", { class: `slot ${kind}` }, h("span", {}, title), h("b", {}, name), h("span", {}, text), busy || !actions.some(Boolean) ? "" : h("div", { class: "actions" }, actions));
    const list = [];
    if (takes) list.push(slot("", "To fall back on", u.other || "None", u.taken_back ? `${u.taken_back} was taken back: ${u.reason}` : u.state === "trial" ? "It comes back unless the new one works" : "", u.other && u.state === "kept" && !u.staged ? button("Go back to it", () => power("switch")) : ""));
    list.push(slot("now", "Running now", u.version, u.state === "trial" ? (u.problem ? `On trial: ${u.problem}` : `On trial for ${u.seconds_left} s more`) : u.state === "restarting" ? "Restarting" : takes ? "Kept" : ""));
    if (takes) list.push(u.staged ? slot("next", "Uploaded", "Ready to install", "It is for this machine, and complete.", button("Install and restart", () => power("install"), true), button("Remove", () => act(() => call("DELETE", "file?path=/update/capybara.update"))))
      : slot("next", "Update", "Nothing uploaded", "A file such as capybara-default.update. Packages have no signature, so take only your own builds.", button("Upload an update", upload, true)));
    else list.push(slot("", "Update", "Not on this machine", u.problem ? `${u.problem[0].toUpperCase()}${u.problem.slice(1)}.` : "It starts without slots for updates."));
    slots.replaceChildren(...list);
    if (events.childElementCount !== v.events.length || events.lastChild?.textContent !== v.events.at(-1)) {
      events.replaceChildren(...v.events.map((e) => h("li", {}, e)));
      events.scrollTop = events.scrollHeight;
    }
    const part = (title, text, ...rest) => h("div", {}, h("b", {}, title), h("span", {}, text), ...rest);
    access.replaceChildren(
      part("This console", "On, with a certificate of its own.", h("div", { class: "actions" }, button("Turn off", () => service("web", false)))),
      part("SSH and SFTP", v.ssh ? `On. ${v.keys.length ? "These keys and the password can sign in." : "Only the password can sign in."}` : "Off.",
        ...v.keys.map((k) => h("div", { class: "key" }, h("span", { title: k.print }, `${k.comment || k.print}${k.ignored ? ", ignored because it has options" : ""}`), h("button", { type: "button", class: "link", onclick: () => forget(k), "aria-label": `Remove ${k.comment || k.print}` }, "Remove"))),
        h("div", { class: "actions" }, button("Add a key", key, true), button(v.ssh ? "Turn off" : "Turn on", () => service("ssh", !v.ssh)))),
      part("Password", "For root, here and over SSH.", h("div", { class: "actions" }, button("Change", password))),
      part("Signed in here", v.sessions === 1 ? "Only this browser." : `This browser and ${v.sessions - 1} more.`, h("div", { class: "actions" }, v.sessions > 1 ? button("Sign out the others", () => act(() => call("DELETE", "others"))) : "", button("Sign out", kit.signOut))),
    );
  };
  const report = h("pre", { hidden: true, tabindex: "0", "aria-label": "Last crash" });
  const crash = async () => {
    try { set(report, await (await call("GET", "crash")).text()); report.hidden = false; } catch (e) { kit.problem(kit.say(e)); }
  };
  const load = async () => {
    at = Date.now();
    try {
      const text = await (await call("GET", "system")).text();
      if (text === seen) return;
      seen = text;
      v = JSON.parse(text);
      draw();
    } catch { /* the band says that the machine is away */ }
  };

  const vital = (n, part, text) => {
    const bar = h("i");
    bar.style.width = percent(Math.min(1, Math.max(0, part)));
    return h("div", { class: "vital" }, h("b", {}, n), h("div", { class: "bar" }, bar), h("div", {}, text));
  };
  let shown = "";
  const node = h("main", { id: "page", class: "machine" }, h("section", {}, h("div", { class: "head" }, heading, about, h("div", { class: "actions" }, restart, off)), slots, vitals, warnings, report),
    h("div", { class: "split" }, h("section", {}, h("h2", {}, "Network"), network, h("div", { class: "wide" }, h("table", {}, h("thead", {}, h("tr", {}, ["Port", "Leads to", "Open to"].map((t) => h("th", { scope: "col" }, t)))), ports))),
      h("section", { class: "events" }, h("h2", {}, "System events"), events)), access);
  node.update = () => {
    if (Date.now() - at > (v?.update.state === "kept" || !v?.update.machine ? 5000 : 1000)) load();
    const live = kit.live();
    if (!live) return;
    const m = live.machine, x = m.health, n = m.network, used = m.memory_bytes - m.memory_free_bytes, busyNow = kit.busy();
    set(about, `${m.name}, up ${kit.span(m.uptime_s)}`);
    vitals.replaceChildren(...[
      x?.measured && vital(`${(x.milli / 1000).toFixed(1)}\u00b0C`, x.milli / 100000, x.slow ? "Too hot, so it is slower" : "Temperature"),
      x?.fan?.found && vital(`${x.fan.percent}%`, x.fan.percent / 100, `Fan, ${x.fan.rpm} rpm`),
      vital(percent(busyNow / m.cpus), busyNow / m.cpus, `of ${m.cpus} CPUs`), vital(bytes(used), used / m.memory_bytes, `of ${bytes(m.memory_bytes)} memory`),
    ].filter(Boolean));
    const open = [["22", "SSH and SFTP", v?.ssh !== false], ["8443", "this console", true]].filter((p) => p[2]).map(([port, to]) => [port, to, "my network"]);
    for (const w of live.workloads) if (w.state === "running") for (const p of w.ports || []) open.push([`${p.host}${p.protocol === "udp" ? "/udp" : ""}`, p.service ? `${w.name}, ${p.service}` : w.name, p.ip === "127.0.0.1" ? "this machine" : "my network"]);
    open.sort((a, b) => parseInt(a[0], 10) - parseInt(b[0], 10));
    const clock = m.clock.source === "server" ? `clock from ${m.clock.server}` : m.clock.problem ? `clock not set: ${m.clock.problem}` : "clock not set by a server yet";
    const bad = [...(x?.warnings || []).map((o) => `${o.problem}${o.now ? "" : `, ${kit.span(o.ago_s)} ago`}. ${o.advice}`), ...(m.crash_row ? [`It crashed ${m.crash_row === 1 ? "before this start" : `${m.crash_row} times in a row`}.`] : [])];
    const next = JSON.stringify([open, bad, m.crash_log_bytes, n.address, clock]);
    if (next === shown) return;
    shown = next;
    set(network, n.address ? `${n.address}/${n.bits}, gateway ${n.gateway || "none"}, DNS ${n.dns || "none"}, ${clock}` : "No network");
    ports.replaceChildren(...open.map(([port, to, who]) => h("tr", {}, h("th", { scope: "row" }, port), h("td", {}, to), h("td", {}, who))));
    warnings.replaceChildren(...bad.map((t) => h("p", { class: "bad" }, t)), m.crash_log_bytes ? h("p", {}, h("button", { type: "button", class: "button", onclick: crash }, "Show the last crash")) : "");
  };
  node.ready = load;
  return node;
}
