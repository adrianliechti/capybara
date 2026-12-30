// The page with volumes, drives and files.

const columns = 64, rows = 8;

export function storagePage(kit) {
  const { h, set, call, bytes } = kit;
  let st = null, seen = "", chosen = "", at = 0, dir = "/", listing = "";
  const heading = h("h1", {}, "Storage"), about = h("p", { class: "soft" });
  const svg = (tag) => document.createElementNS("http://www.w3.org/2000/svg", tag);
  const map = svg("svg"), parts = ["none", "used", "mine"].map((c) => { const p = svg("path"); p.setAttribute("class", c); return p; });
  map.setAttribute("viewBox", `0 0 ${columns * 21 - 4} ${rows * 21 - 4}`);
  map.setAttribute("class", "blocks");
  map.setAttribute("role", "img");
  map.append(...parts);
  const volumes = h("tbody"), drives = h("div"), entries = h("tbody"), where = h("h2"), more = h("p", { hidden: true }, "There are more. SFTP shows all of them.");
  const table = (heads, body) => h("div", { class: "wide" }, h("table", {}, h("thead", {}, h("tr", {}, heads.map(([t, c]) => h("th", { scope: "col", class: c }, t)))), body));
  const link = (text, onclick, props = {}) => h("button", { type: "button", class: "link", onclick, ...props }, text);
  const progress = h("p", { class: "progress", role: "status", hidden: true });

  /** act does something, shows why it did not work, and looks again. */
  const act = async (what) => {
    try { await what(); kit.problem(""); } catch (e) { kit.problem(kit.say(e)); }
    progress.hidden = true;
    await Promise.all([load(), browse(dir)]);
  };
  const track = (name) => (part) => { progress.hidden = false; set(progress, `Uploading ${name}, ${Math.round(part * 100)}%`); };
  /** file lets somebody choose one. It resolves to nothing if they do not. */
  const file = () => new Promise((done) => {
    const input = h("input", { type: "file" });
    input.addEventListener("change", () => done(input.files[0]));
    input.addEventListener("cancel", () => done());
    input.click();
  });
  const download = (what) => act(async () => {
    const { ticket } = await (await call("POST", "download", JSON.stringify(what))).json();
    h("a", { href: `/api/download/${ticket}`, download: "" }).click();
  });

  const create = async () => {
    const v = await kit.fill("New volume", "It only takes the space that it needs.", [["name", "Name", { required: true }], ["size", "It can grow to, in GiB", { type: "number", min: 1, max: 512, value: 32, required: true }]], "Create it");
    if (v) act(() => call("POST", "volume", JSON.stringify({ name: v.name.trim(), mib: Math.round(+v.size * 1024) })));
  };
  const restore = async () => {
    const f = await file();
    if (!f) return;
    const v = await kit.fill("Volume from a file", "A backup that you downloaded here, or a raw disk.", [["name", "Name of the new volume", { required: true, value: f.name.replace(/(\.raw|\.img)?(\.gz)?$/, "") }]], "Upload it");
    if (v) act(() => kit.send("POST", `volume/import?name=${encodeURIComponent(v.name.trim())}`, f, track(f.name)));
  };
  const clone = async (o) => {
    const path = o.name.slice(0, o.name.lastIndexOf("/") + 1), base = o.name.slice(path.length);
    const day = new Date().toISOString().slice(5, 10).replace("-", "");
    const v = await kit.fill(`Copy ${base}`, "It takes a moment, and the two share what they have in common. If a workload uses the volume, the copy is like after a loss of power.", [["name", "Name of the copy", { required: true, value: `${base}-${day}` }]], "Copy it");
    if (v) act(() => call("POST", "volume/clone", JSON.stringify({ from: o.name, name: path + v.name.trim() })));
  };
  const remove = async (o) => {
    const users = o.needed_by.length ? ` ${o.needed_by.join(", ")} cannot start without it.` : "";
    if (await kit.ask(`Delete ${o.name}?`, `All its data is gone for good.${users}`, "Delete it")) act(() => call("DELETE", `volume?name=${encodeURIComponent(o.name)}`));
  };

  const draw = () => {
    const main = st.disks.find((d) => d.disk === ""), all = st.disks.flatMap((d) => d.volumes.map((v) => ({ ...v, main: d === main })));
    set(heading, main?.volumes_ready ? `${bytes(main.free)} free of ${bytes(main.total)}` : "No space for volumes");
    map.toggleAttribute("hidden", !main?.volumes_ready);
    if (!all.some((v) => v.name === chosen)) chosen = all.find((v) => v.main)?.name || "";
    if (main?.volumes_ready) {
      // One block is a round size, so that the disk fills most of the map.
      let block = 1048576;
      while (main.total / block > columns * rows) block *= 2;
      const count = Math.ceil(main.total / block), blocks = (n) => (n ? Math.max(1, Math.round(n / block)) : 0);
      const own = main.volumes.map((v) => [v.name, blocks(v.used - v.shared)]);
      const sum = own.reduce((a, [, n]) => a + n, 0), used = Math.min(count, Math.max(sum, blocks(main.total - main.free)));
      let next = used - sum;
      const from = {};
      for (const [name, k] of own) { from[name] = [next, next + k]; next += k; }
      const [low, high] = from[chosen] || [0, 0];
      const d = ["", "", ""];
      for (let k = 0; k < count; k++) d[k >= used ? 0 : k >= low && k < high ? 2 : 1] += `M${Math.floor(k / rows) * 21} ${(k % rows) * 21}h17v17h-17z`;
      parts.forEach((p, i) => p.setAttribute("d", d[i]));
      map.setAttribute("aria-label", `${used} of ${count} blocks are in use`);
      const v = all.find((x) => x.name === chosen);
      set(about, `Each block is ${block >= 1073741824 ? `${block / 1073741824} GiB` : `${block / 1048576} MiB`}.${!v?.main ? "" : v.used && v.shared >= v.used ? ` ${v.name} shares all that it has.` : v.shared ? ` ${v.name} is lit, without what it shares.` : v.used ? ` ${v.name} is lit.` : ` ${v.name} is empty.`}`);
    } else set(about, main?.damaged ? "The main disk has errors." : "The main disk is too small, or volume format has not run yet.");
    volumes.replaceChildren(...all.map((v) => h("tr", {},
      h("th", { scope: "row" }, h("button", { type: "button", class: "link pick", "aria-pressed": String(v.name === chosen), onclick: () => { chosen = v.name; draw(); } }, h("i"), v.name)),
      h("td", { class: "right" }, v.image ? "program" : bytes(v.size)), h("td", { class: "right" }, kit.size(v.used)), h("td", { class: "right" }, v.shared ? kit.size(v.shared) : ""),
      h("td", {}, v.copied ? "a transfer" : v.user || v.needed_by.join(", ") || "nobody"),
      h("td", { class: "do" }, v.copied ? "" : [link("Copy", () => clone(v)), link("Download", () => download({ volume: v.name })), link("Delete", () => remove(v), { disabled: !!v.user })]))));
    if (!all.length) volumes.append(h("tr", {}, h("td", { colspan: 6 }, "No volumes yet.")));

    const drive = (name, action) => act(() => call("POST", "drive", JSON.stringify({ name, action })));
    drives.replaceChildren(...st.drives.map((d) => {
      const systems = d.filesystems || [], places = d.main ? ["/"] : [...(d.mount ? [d.mount] : []), ...systems.map((f) => f.mount).filter(Boolean)];
      const kind = d.main ? "the main disk" : d.own ? "Capybara's" : systems.map((f) => `${f.system}${f.read_only ? ", read-only" : ""}${f.damaged ? ", with errors" : ""}`).join(" and ");
      const conflict = d.mount_conflict || systems.find((f) => f.mount_conflict)?.mount_conflict;
      const button = d.user || d.main || d.own || d.problem ? "" : systems.length ? h("button", { type: "button", class: "button main", onclick: () => drive(d.name, "unmount") }, "Release")
        : h("button", { type: "button", class: "button main", onclick: () => drive(d.name, "mount") }, "Mount");
      return h("div", { class: "drive" }, h("div", {}, h("b", {}, d.model || d.name), h("div", {}, [d.model && d.name, d.bytes && bytes(d.bytes), kind].filter(Boolean).join(", ")),
        h("div", {}, d.problem || (d.user ? `${d.user} uses it` : conflict ? `Two drives are named ${conflict}` : places.length ? ["Files at ", ...places.map((p) => link(p, () => browse(p)))] : "not mounted"))), button);
    }));
  };

  const load = async () => {
    at = Date.now();
    try {
      const text = await (await call("GET", "storage")).text();
      if (text === seen) return;
      seen = text;
      st = JSON.parse(text);
      draw();
    } catch { /* the band says that the machine is away */ }
  };

  const join = (name) => (dir === "/" ? `/${name}` : `${dir}/${name}`);
  const browse = async (path) => {
    let v;
    try { v = await (await call("GET", `files?path=${encodeURIComponent(path)}`)).json(); } catch (e) {
      kit.problem(kit.say(e));
      if (path !== "/" && path === dir) browse("/"); // it is gone
      return;
    }
    const text = JSON.stringify(v);
    if (text === listing) return;
    listing = text;
    dir = v.path;
    set(where, `Files in ${dir}`);
    more.hidden = !v.more;
    const list = v.entries.filter((e) => !e.volume && !(e.directory && e.name === ".volumes")).sort((a, b) => b.directory - a.directory || a.name.localeCompare(b.name));
    entries.replaceChildren(...(dir === "/" ? [] : [h("tr", {}, h("th", { scope: "row" }, link("..", () => browse(dir.slice(0, dir.lastIndexOf("/")) || "/"), { "aria-label": "Up" })), h("td"), h("td"), h("td"))]),
      ...list.map((e) => h("tr", {}, h("th", { scope: "row" }, e.directory ? link(`${e.name}/`, () => browse(join(e.name))) : e.name),
        h("td", { class: "right" }, e.directory ? "" : kit.size(e.size)), h("td", { class: "right" }, e.modified_ns > 0 && !e.directory ? new Date(e.modified_ns / 1e6).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" }) : ""),
        h("td", { class: "do" }, e.directory ? "" : link("Download", () => download({ path: join(e.name) })), dir === "/" && e.name === "mnt" || dir.startsWith("/mnt") && dir.split("/").length < 3 ? "" : link("Delete", () => erase(e))))));
    if (!list.length) entries.append(h("tr", {}, h("td", { colspan: 4 }, "Nothing here yet.")));
  };
  const erase = async (e) => {
    const path = join(e.name);
    if (await kit.ask(`Delete ${e.name}?`, e.directory ? "Only an empty folder can be deleted." : "The file is gone for good.", "Delete it")) act(() => call("DELETE", `file?path=${encodeURIComponent(path)}`));
  };
  const upload = async () => {
    const to = dir, f = await file();
    if (!f) return;
    const path = to === "/" ? `/${f.name}` : `${to}/${f.name}`;
    const there = JSON.parse(listing || "{}").entries?.some((e) => e.name === f.name);
    if (there && !await kit.ask(`Replace ${f.name}?`, "The file that is there now is gone for good.", "Replace it")) return;
    act(() => kit.send("PUT", `file?path=${encodeURIComponent(path)}${there ? "&replace=1" : ""}`, f, track(f.name)));
  };
  const folder = async () => {
    const to = dir, v = await kit.fill("New folder", `In ${to}`, [["name", "Name", { required: true }]], "Create it");
    if (v) act(() => call("POST", `folder?path=${encodeURIComponent(`${to === "/" ? "" : to}/${v.name.trim()}`)}`));
  };

  const node = h("main", { id: "page", class: "storage" }, h("section", {}, h("div", { class: "head" }, heading, about, h("div", { class: "actions" }, h("button", { type: "button", class: "button", onclick: restore }, "From a file"), h("button", { type: "button", class: "button main", onclick: create }, "New volume"))),
    progress, map, table([["Volume"], ["Can grow to", "right"], ["Uses", "right"], ["Shared", "right"], ["Used by"], ["Do"]], volumes)),
  h("section", { class: "amber halves" }, h("div", {}, h("h2", {}, "Drives"), drives),
    h("div", {}, h("div", { class: "head" }, where, h("div", { class: "actions" }, h("button", { type: "button", class: "button", onclick: folder }, "New folder"), h("button", { type: "button", class: "button main", onclick: upload }, "Upload"))),
      table([["Name"], ["Size", "right"], ["Changed", "right"], ["Do"]], entries), more)));
  node.ready = () => { load(); browse("/"); };
  node.update = () => { if (Date.now() - at > 5000) load(); };
  return node;
}
