// Copies of volumes. They go on while somebody looks at other pages, and show
// below all of them.
import { useSyncExternalStore } from "react";
import { X } from "lucide-react";
import { api, at, authorization, get, look } from "./api";
import { bytes } from "./format";
import type { Download } from "./types";
import { Button, Meter } from "./ui";

type Upload = { id: number; name: string; request: XMLHttpRequest; done: number; size: number; failed: string; over: boolean };

let transfers: { uploads: Upload[]; downloads: Download[] } = { uploads: [], downloads: [] };
const watchers = new Set<() => void>();

function set(part: Partial<typeof transfers>) {
  transfers = { ...transfers, ...part };
  watchers.forEach((watch) => watch());
}

const change = (id: number, part: Partial<Upload>) => set({ uploads: transfers.uploads.map((u) => (u.id === id ? { ...u, ...part } : u)) });
const remove = (id: number) => set({ uploads: transfers.uploads.filter((u) => u.id !== id) });

window.addEventListener("beforeunload", (e) => {
  if (transfers.uploads.some((u) => !u.failed && !u.over)) e.preventDefault();
});

let ids = 0;

export function upload(file: File, name: string, image: boolean) {
  // Only this kind of request tells how much is sent.
  const request = new XMLHttpRequest();
  const id = ++ids;
  set({ uploads: [...transfers.uploads, { id, name, request, done: 0, size: file.size, failed: "", over: false }] });
  const fail = (failed: string) => {
    change(id, { failed });
    look();
  };
  request.upload.onprogress = (e) => change(id, { done: Math.min(e.loaded, file.size) });
  request.onload = () => {
    if (request.status >= 300) return fail(request.responseText.trim());
    change(id, { done: file.size, over: true });
    look();
  };
  request.onerror = () => fail("The connection ended.");
  request.onabort = () => {
    remove(id);
    setTimeout(look, 500);
  };
  request.open("PUT", at(image ? "images" : "volumes", name));
  for (const [key, value] of Object.entries(authorization())) request.setRequestHeader(key, value);
  if (!image && /\.gz$/i.test(file.name)) request.setRequestHeader("Content-Encoding", "gzip");
  request.send(file);
}

export async function download(name: string) {
  const { path } = await (await api("POST", "/v1/downloads", { name })).json();
  const link = document.createElement("a");
  link.href = path;
  link.download = "";
  link.click();
  follow();
}

// follow asks how far the downloads are, until all of them are over.
let following = false;
let again = false;
export async function follow() {
  again = true;
  if (following) return;
  following = true;
  try {
    while (again || transfers.downloads.length) {
      again = false;
      set({ downloads: await get<Download[]>("/v1/downloads") });
      await new Promise((done) => setTimeout(done, 1000));
    }
  } catch {
    set({ downloads: [] });
  }
  following = false;
}

function Line({ text, done, size, stop, close }: { text: string; done?: number; size?: number; stop?: () => void; close?: () => void }) {
  return (
    <div className="transfer">
      <span>{text}</span>
      {stop && (
        <Button small onClick={stop}>
          Cancel
        </Button>
      )}
      {close && (
        <button type="button" className="icon-button" aria-label="Close" onClick={close}>
          <X size={16} />
        </button>
      )}
      {!!size && <Meter value={done || 0} max={size} label={text} />}
    </div>
  );
}

export function Transfers() {
  const { uploads, downloads } = useSyncExternalStore(
    (watch) => {
      watchers.add(watch);
      return () => watchers.delete(watch);
    },
    () => transfers,
  );
  if (!uploads.length && !downloads.length) return null;
  return (
    <section className="transfers" aria-label="Uploads and downloads">
      {uploads.map((u) =>
        u.failed ? (
          <Line key={u.id} text={`${u.name} was not uploaded. ${u.failed}`} close={() => remove(u.id)} />
        ) : u.over ? (
          <Line key={u.id} text={`${u.name} is uploaded.`} close={() => remove(u.id)} />
        ) : u.done === u.size ? (
          <Line key={u.id} text={`Storing the rest of ${u.name}…`} done={u.done} size={u.size} />
        ) : (
          <Line key={u.id} text={`Uploading ${u.name}, ${bytes(u.done)} of ${bytes(u.size)}`} done={u.done} size={u.size} stop={() => u.request.abort()} />
        ),
      )}
      {downloads.map((d, i) =>
        d.state === "failed" ? (
          <Line key={i} text={`The download of ${d.name} did not complete.`} />
        ) : d.state === "done" ? (
          <Line key={i} text={`${d.name} is downloaded.`} />
        ) : (
          <Line key={i} text={d.size ? `Downloading ${d.name}, ${Math.floor((100 * d.done) / d.size)} % of ${bytes(d.size)}` : `Downloading ${d.name}…`} done={d.done} size={d.size} />
        ),
      )}
    </section>
  );
}
