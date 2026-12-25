// The words for numbers.
import type { Volume } from "./types";

export function bytes(n: number): string {
  for (const [unit, size] of [["TiB", 2 ** 40], ["GiB", 2 ** 30], ["MiB", 2 ** 20], ["KiB", 2 ** 10]] as const) {
    if (n >= size) {
      const value = n / size;
      const exact = value < (size > 2 ** 20 ? 99.95 : 9.95);
      return `${exact ? value.toFixed(1).replace(".0", "") : Math.round(value)} ${unit}`;
    }
  }
  return `${n} bytes`;
}

export function span(seconds: number): string {
  if (seconds < 1) return "0 s";
  const parts = [["day", 86400], ["h", 3600], ["min", 60], ["s", 1]] as const;
  const i = parts.findIndex(([, size]) => seconds >= size);
  const say = ([unit]: readonly [string, number], n: number) => (n ? `${n} ${unit === "day" && n > 1 ? "days" : unit}` : "");
  const first = Math.floor(seconds / parts[i][1]);
  const next = parts[i + 1];
  const rest = next && i < 2 && first < 10 ? say(next, Math.floor((seconds % parts[i][1]) / next[1])) : "";
  return [say(parts[i], first), rest].filter(Boolean).join(" ");
}

export const time = (seconds: number) =>
  new Date(seconds * 1000).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

export const several = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

export const list = (names: string[]) =>
  names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;

export const sentence = (text: string) => text.slice(0, 1).toUpperCase() + text.slice(1);

export const diskTitle = (disk: string) => disk ? `/mnt/${disk}` : "Main disk";

export const volumeRoot = (disk: string) => disk ? `/mnt/${disk}/.volumes/` : "";

export const volumePrefix = (name: string) => name.slice(0, name.lastIndexOf("/") + 1);
export const volumeName = (name: string) => name.slice(name.lastIndexOf("/") + 1);

// loss says what goes with a volume. Clones have a part of the data too.
export function loss(v: Pick<Volume, "used" | "shared">): string {
  if (!v.used) return "It is empty.";
  if (!v.shared) return `Its ${bytes(v.used)} of data are lost for good.`;
  if (v.shared >= v.used) return "All of its data is also in other volumes and stays there, so this frees no space.";
  return `${bytes(v.used - v.shared)} of data are only in this volume and lost for good. The other ${bytes(v.shared)} are also in other volumes and stay there.`;
}
