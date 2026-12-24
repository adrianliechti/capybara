// The volumes, which are the disks and images of guests, and their copies.
import { api, at, authorization, button, bytes, dialog, diskTitle, error, field, h, head, lead, list, loss, show, sign, tell, watch } from "./lib.js";
import { waitingRow } from "./guests.js";

const pattern = "((usb|sata)[2-9]?:)?[A-Za-z0-9._\\-]+";
const nameInput = (value = "", more = {}) => h("input", { type: "text", name: "name", required: true, value, maxlength: 37, pattern, autocapitalize: "off", autocomplete: "off", spellcheck: "false", ...more });
const nameHint = "Up to 32 letters, digits, dots, dashes and underscores.";

export function volumesPage(main) {
  const top = h("div"), body = h("div", { class: "stack" }, waitingRow());
  let disks = [];
  main.append(head(null, "Volumes", "Disks for your guests, and the images they start from.", h("div", { class: "actions" },
    button([sign("upload"), "Upload"], () => upload(disks, () => look.now())), button([sign("add"), "New volume"], () => create(disks, () => look.now()), "primary"))), top, body);
  const look = watch(async () => {
    try {
      disks = await api("GET", "/v1/volumes");
      show(top, "");
    } catch (e) {
      return show(top, error(e.message));
    }
    if (!disks.length) return show(body, h("div", { class: "card empty" }, h("h2", {}, "No disk"), h("p", {}, "The machine has no disk that Capybara OS could use.")));
    show(body, disks.map((d) => section(d, () => look.now())));
  }, 4000);
  return look;
}

function section(d, look) {
  const title = diskTitle(d.disk);
  const used = d.total - d.free;
  return h("section", { class: "card table" },
    h("div", { class: "head" }, h("h2", {}, title), d.volumes_ready && h("span", { class: "quiet" }, `${bytes(d.free)} free of ${bytes(d.total)}`)),
    d.volumes_ready && h("div", { class: "space" }, h("meter", { min: 0, max: d.total, value: used, high: d.total * 0.9, optimum: 0, "aria-label": `Space in use on ${title}` }),
      d.files > 0 && h("p", { class: "hint" }, `${bytes(d.files)} of it are files of the shell.`)),
    d.read_only && h("p", { class: "notice bad" }, "This disk is read-only.", d.damaged && " Files are missing because the disk is damaged."),
    !d.volumes_ready ? h("div", { class: "empty" }, h("p", {}, "This disk has no place for volumes. ", h("code", {}, "volume format"), " in the shell of Capybara OS makes one, if the disk is large enough."))
      : !d.volumes.length ? h("div", { class: "empty" }, h("p", {}, "There are no volumes yet. A volume is the disk of a guest, or an image that starts one."))
      : h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, "Name"), h("th", {}, "For"), ["Size", "Used", "Shared"].map((t) => h("th", { class: "number" }, t)), h("th", {}, h("span", { class: "unseen" }, "Actions")))),
        h("tbody", {}, d.volumes.map((v) => h("tr", {},
          lead(v.image ? "image" : "volume", h("span", { class: "name" }, v.name)),
          h("td", {}, owner(v)),
          h("td", { class: "number", "data-label": "Size" }, bytes(v.size)),
          h("td", { class: "number", "data-label": "Used" }, bytes(v.used)),
          v.shared ? h("td", { class: "number wide", "data-label": "Shared with others" }, bytes(v.shared)) : h("td"),
          h("td", { class: "wide" }, h("div", { class: "actions" },
            button("Clone", () => clone(v, look), "", { "aria-label": "Clone " + v.name }),
            button("Download", () => download(v), "", { "aria-label": "Download " + v.name }),
            button("Delete", () => remove(v, look), "ends", { "aria-label": "Delete " + v.name }))))))));
}

function owner(v) {
  if (v.image) return "Image that starts guests";
  if (v.copied) return "Being copied";
  if (v.user) return ["Runs in ", h("a", { href: "#/guests/" + v.user }, v.user)];
  if (v.needed_by.length) return ["Disk of ", v.needed_by.map((name, i) => [i ? ", " : "", h("a", { href: "#/guests/" + name }, name)])];
  return h("span", { class: "quiet" }, "No guest");
}

const place = (disks) => {
  const ready = disks.filter((d) => d.volumes_ready);
  return ready.length > 1 && field("On", h("select", { name: "disk" }, ready.map((d) => h("option", { value: d.disk && d.disk + ":" }, `${diskTitle(d.disk)}, ${bytes(d.free)} free`))));
};

function create(disks, look) {
  dialog("New volume", h("div", { class: "stack" }, field("Name", nameInput(), nameHint),
    field("Size in GiB", h("input", { type: "number", name: "size", min: 1, max: 512, step: 1, value: 8, required: true, inputmode: "numeric" }), "It only takes the space that a guest fills."), place(disks)),
  "Create", async (data) => {
    await api("POST", "/v1/volumes", { name: (data.get("disk") || "") + data.get("name"), size_mib: data.get("size") * 1024, from: "" });
    look();
  });
}

function clone(v, look) {
  const prefix = v.name.includes(":") ? v.name.split(":")[0] + ":" : "";
  dialog(`Clone ${v.name}`, h("div", { class: "stack" }, h("p", {}, "The clone has the same contents and takes no space until one of the two changes.",
    v.user && ` ${v.user} runs, so the clone is like its disk after a loss of power. Type sync in the guest first, for all that it has in memory.`),
  field("Name of the clone", nameInput(v.name.slice(0, 26) + "-copy"), nameHint)), "Clone", async (data) => {
    const name = data.get("name");
    await api("POST", "/v1/volumes", { name: name.includes(":") ? name : prefix + name, size_mib: 0, from: v.name });
    look();
  });
}

function remove(v, look) {
  if (v.user || v.copied) {
    return void tell(`${v.name} is in use`, v.copied ? "It is being copied. Wait until that is done." : `Stop the guest ${v.user} first.`);
  }
  dialog(`Delete the volume ${v.name}?`, h("div", { class: "stack" },
    v.image ? h("p", {}, "The image is lost. Guests that run already go on, but cannot start again without it.")
      : h("p", {}, loss(v)),
    v.needed_by.length > 0 && h("p", {}, h("strong", {}, `${list(v.needed_by)} ${v.needed_by.length > 1 ? "do" : "does"} not start without it.`))),
  "Delete", async () => {
    await api("DELETE", at("volumes", v.name));
    look();
  }, true);
}

// Copies go on while somebody looks at other pages, and show below all of them.

const transfers = h("section", { class: "transfers", "aria-label": "Uploads and downloads" });
const uploads = new Set();
let downloading = [];

export const transferList = () => transfers;

const line = (text, done, size, action) => h("div", { class: "transfer" }, h("span", {}, text), action || h("span"),
  size > 0 && h("progress", { max: size, value: done, "aria-label": text }));

function draw() {
  show(transfers, [...uploads].map((u) => u.failed
    ? line(`${u.name} was not uploaded. ${u.failed}`, 0, 0, button("Close", () => { uploads.delete(u); draw(); }))
    : u.done === u.size ? line(u.over ? `${u.name} is uploaded.` : `Storing the rest of ${u.name}…`, u.done, u.over ? 0 : u.size, u.over && button("Close", () => { uploads.delete(u); draw(); }))
    : line(`Uploading ${u.name}, ${bytes(u.done)} of ${bytes(u.size)}`, u.done, u.size, button("Cancel", () => u.request.abort(), "", { "aria-label": "Cancel the upload of " + u.name }))),
  downloading.map((d) => d.state === "failed" ? line(`The download of ${d.name} did not complete.`, 0, 0)
    : d.state === "done" ? line(`${d.name} is downloaded.`, 0, 0)
    : line(d.size ? `Downloading ${d.name}, ${Math.floor(100 * d.done / d.size)} % of ${bytes(d.size)}` : `Downloading ${d.name}…`, d.done, d.size)));
}

window.addEventListener("beforeunload", (e) => { if ([...uploads].some((u) => !u.failed && !u.over)) e.preventDefault(); });

// follow asks how far the downloads are, until all of them are over.
let following = false, again = false;
export async function follow() {
  again = true;
  if (following) return;
  following = true;
  try {
    while (again || downloading.length) {
      again = false;
      downloading = await api("GET", "/v1/downloads");
      draw();
      await new Promise((done) => setTimeout(done, 1000));
    }
  } catch { downloading = []; draw(); }
  following = false;
}

async function start(name) {
  const { path } = await api("POST", "/v1/downloads", { name });
  h("a", { href: path, download: "" }).click();
  follow();
}

function download(v) {
  if (!v.user) return start(v.name).catch((e) => tell("That did not work", e.message));
  dialog(`Download ${v.name}`, h("p", {}, `${v.user} uses this volume, so you get a copy as of now, like its disk after a loss of power. Type sync in the guest first, for all that it has in memory. The guest goes on meanwhile.`), "Download", () => start(v.name));
}

function upload(disks, look) {
  const file = h("input", { type: "file", name: "file", required: true });
  const name = nameInput();
  const image = h("input", { type: "radio", name: "kind", value: "image" });
  const disk = h("input", { type: "radio", name: "kind", value: "disk", checked: true });
  const where = place(disks);
  file.onchange = async () => {
    const f = file.files[0];
    if (!f) return;
    if (!name.value) name.value = f.name.replace(/(\.(raw|img|elf|gz))+$/i, "").replace(/[^A-Za-z0-9._-]/g, "-").slice(0, 32);
    const [a, b, c, d] = new Uint8Array(await f.slice(0, 4).arrayBuffer());
    (a === 0x7f && b === 0x45 && c === 0x4c && d === 0x46 ? image : disk).checked = true; // ELF
  };
  dialog("Upload", h("div", { class: "stack" }, field("File", file, "A raw image of a disk, one that you downloaded here (.raw.gz), or a program that starts guests, such as debian.elf."),
    h("fieldset", { class: "options" }, h("legend", {}, "It is"), h("label", { class: "check" }, disk, h("span", {}, "The disk of a guest")), h("label", { class: "check" }, image, h("span", {}, "An image that starts guests"))),
    field("Name of the new volume", name, nameHint), where), "Upload", async () => {
    const full = (where ? where.querySelector("select").value : "") + name.value;
    if (disks.some((d) => d.volumes.some((v) => v.name === full))) throw new Error(`There already is a volume ${full}. Choose another name.`);
    send(file.files[0], full, image.checked, look);
  });
}

function send(file, name, image, look) {
  // Only this kind of request tells how much is sent.
  const request = new XMLHttpRequest();
  const u = { name, request, done: 0, size: file.size, failed: "", over: false };
  uploads.add(u);
  request.upload.onprogress = (e) => { u.done = Math.min(e.loaded, u.size); draw(); };
  const fail = (text) => { u.failed = text; draw(); look(); };
  request.onload = () => {
    if (request.status >= 300) return fail(request.responseText.trim());
    u.done = u.size;
    u.over = true;
    draw();
    look();
  };
  request.onerror = () => fail("The connection ended.");
  request.onabort = () => { uploads.delete(u); draw(); setTimeout(look, 500); };
  request.open("PUT", at(image ? "images" : "volumes", name));
  for (const [key, value] of Object.entries(authorization())) request.setRequestHeader(key, value);
  if (!image && /\.gz$/i.test(file.name)) request.setRequestHeader("Content-Encoding", "gzip");
  request.send(file);
  draw();
}
