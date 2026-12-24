import { useSyncExternalStore } from "react";
import { QueryClient, useQuery } from "@tanstack/react-query";
import type { Disk, Guest, Machine, Update } from "./types";

// Where somebody is: at the login, inside, or waiting for a machine that is
// away because this page sent it there.
type Place = { at: "start" } | { at: "login"; why: string } | { at: "inside" } | { at: "away"; reboot: boolean };

let place: Place = { at: "start" };
const watchers = new Set<() => void>();

function go(next: Place) {
  place = next;
  watchers.forEach((watch) => watch());
}

export const usePlace = () =>
  useSyncExternalStore(
    (watch) => {
      watchers.add(watch);
      return () => watchers.delete(watch);
    },
    () => place,
  );

// The network of a machine can work without the Internet, whatever the browser
// thinks of its own connection.
export const query = new QueryClient({
  defaultOptions: {
    queries: { retry: false, networkMode: "always" },
    mutations: { retry: false, networkMode: "always" },
  },
});

// The session is a number that the service gives for the password. The password
// itself is not kept. Another window of the same browser may ask for the
// session. Both this storage and the channel belong to the address with its
// port, so a guest at another port sees neither.
const windows = new BroadcastChannel("session");
let session = sessionStorage.getItem("session") || "";

windows.onmessage = ({ data }) => {
  if (data === "who" && session) windows.postMessage({ session });
  else if (data === "out") forget("You logged out in another window.");
};

function keep(id: string) {
  session = id;
  sessionStorage.setItem("session", id);
}

function forget(why: string) {
  if (!session) return;
  session = "";
  sessionStorage.removeItem("session");
  query.clear();
  if (place.at !== "away") go({ at: "login", why });
}

// start looks for a session that still works.
export async function start() {
  if (!session) {
    await new Promise<void>((done) => {
      const other = new BroadcastChannel("session");
      const stop = () => {
        other.close();
        done();
      };
      other.onmessage = ({ data }) => {
        if (!data.session) return;
        keep(data.session);
        stop();
      };
      other.postMessage("who");
      setTimeout(stop, 150);
    });
  }
  if (!session) return go({ at: "login", why: "" });
  try {
    await api("GET", "/v1/session");
  } catch (e) {
    if (e instanceof Refusal) {
      forget(e.message);
      return go({ at: "login", why: e.message });
    }
  }
  go({ at: "inside" });
}

export async function logIn(password: string) {
  const answer = await request("POST", "/v1/session", JSON.stringify({ password }), { "Content-Type": "application/json" });
  keep((await answer.json()).session);
  go({ at: "inside" });
}

export async function logOut() {
  await api("DELETE", "/v1/session").catch(() => {});
  windows.postMessage("out");
  forget("");
}

export function leave(reboot: boolean) {
  go({ at: "away", reboot });
  query.clear();
}

export function comeBack() {
  session = "";
  sessionStorage.removeItem("session");
  go({ at: "login", why: "The machine is back. Please log in again." });
}

export const unreachable =
  "The machine does not answer. It may be off or starting, or your device is on another network now.";

// A Refusal is an answer of the machine, unlike no answer at all.
export class Refusal extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
  }
}

export const authorization = () => ({ Authorization: `Session ${session}` });

async function request(method: string, path: string, body: BodyInit | null, headers: HeadersInit, signal?: AbortSignal) {
  let answer: Response;
  try {
    answer = await fetch(path, { method, headers, body, signal, cache: "no-store", credentials: "omit", redirect: "error" });
  } catch (e) {
    if (signal?.aborted) throw e;
    throw new Error(unreachable);
  }
  if (!answer.ok) {
    const text = (await answer.text()).trim();
    throw new Refusal(text || `The machine answered with the error ${answer.status}.`, answer.status);
  }
  return answer;
}

// api sends a request of the session, with JSON unless the contents are bytes.
export async function api(method: string, path: string, contents?: object | Uint8Array<ArrayBuffer>, signal?: AbortSignal) {
  const headers: Record<string, string> = authorization();
  let body: BodyInit | null = null;
  if (contents instanceof Uint8Array) body = contents;
  else if (contents) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(contents);
  }
  try {
    return await request(method, path, body, headers, signal);
  } catch (e) {
    if (e instanceof Refusal && e.status === 401) forget(e.message);
    throw e;
  }
}

export const get = async <T>(path: string, signal?: AbortSignal): Promise<T> =>
  (await api("GET", path, undefined, signal)).json();

export const at = (kind: "guests" | "volumes" | "images", name: string, rest = "") =>
  `/v1/${kind}/${encodeURIComponent(name)}${rest}`;

export const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

// How much of a CPU each guest takes comes from two looks at it.
const before = new Map<string, { cpu: number; at: number; load?: number }>();

function measure(g: Guest) {
  const key = `${g.id} ${g.name}`;
  const now = performance.now();
  const last = before.get(key);
  if (g.state !== "running") return;
  if (last && now - last.at < 500) {
    g.load = last.load;
    return;
  }
  if (last && g.cpu_ms >= last.cpu) {
    g.load = Math.min(Math.round((100 * (g.cpu_ms - last.cpu)) / (now - last.at)), 100 * g.cpus);
  }
  before.set(key, { cpu: g.cpu_ms, at: now, load: g.load });
}

export const guestsQuery = {
  queryKey: ["guests"],
  queryFn: async ({ signal }: { signal: AbortSignal }) => {
    const guests = await get<Guest[]>("/v1/guests", signal);
    guests.forEach(measure);
    return guests.filter((g) => !g.service);
  },
};
export const machineQuery = {
  queryKey: ["machine"],
  queryFn: ({ signal }: { signal: AbortSignal }) => get<Machine>("/v1/machine", signal),
};
export const volumesQuery = {
  queryKey: ["volumes"],
  queryFn: ({ signal }: { signal: AbortSignal }) => get<Disk[]>("/v1/volumes", signal),
};

export const useGuests = () => useQuery({ ...guestsQuery, refetchInterval: 2000 });
export const useMachine = () => useQuery({ ...machineQuery, refetchInterval: 3000 });
// The space on the disks changes slowly.
export const useVolumes = (pause = 10_000) => useQuery({ ...volumesQuery, refetchInterval: pause });
export const useUpdate = () =>
  useQuery({
    queryKey: ["update"],
    queryFn: ({ signal }) => get<Update>("/v1/update", signal),
    refetchInterval: 3000,
  });

// look asks for everything again that a change can have an effect on.
export const look = () => query.invalidateQueries();

// Guests that somebody made, that run, or that came with the machine.
export const visible = (guests: Guest[]) =>
  guests.filter((g) => g.settings || g.state !== "off" || g.bundled);
