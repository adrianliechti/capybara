// The answers of the service, see internal/web.

export type Port = { host: number; guest: number; protocol?: "tcp" | "udp"; ip?: string };

export type Settings = {
  image: string; // a volume, or empty for the guest that came with the machine
  guest: string; // mola, timmy, or "native" for an image that is a Linux program without Linux
  run?: string; // the image of a container, for timmy
  files?: string; // the volume for the files of such a program
  args?: string[]; // of such a program or a container
  env?: string[];
  memory: number; // MiB
  cpus: number;
  disks: string[];
  mounts?: string[]; // NAME:/path[:ro] inside a container
  ports: Port[];
  network: "own" | "shared";
  address: string;
  autostart: boolean;
  restart: boolean;
  other?: string[]; // words that the form does not know
};

export type Guest = {
  name: string;
  state: "running" | "waiting" | "off";
  service?: boolean;
  bundled?: boolean; // it came with the machine and needs no file
  id?: number;
  cpu_ms: number;
  uptime_s: number;
  memory_bytes: number;
  cpus: number;
  address?: string;
  own_address: boolean;
  address_in_use?: boolean;
  restarts: number;
  last_end?: string;
  starts_in_s?: number;
  log: boolean;
  settings?: Settings;
  problem?: string;
  load?: number; // percent of one CPU, which api.ts works out
};

export type Volume = {
  name: string;
  image: boolean;
  size: number;
  used: number;
  shared: number;
  user?: string;
  copied?: boolean;
  needed_by: string[];
};

export type Disk = {
  disk: string; // empty for the main one
  volumes_ready: boolean;
  read_only: boolean;
  damaged: boolean;
  total: number;
  free: number;
  files: number;
  volumes: Volume[];
};

export type Drive = {
  device_path?: string;
  uuid?: string;
  mount?: string;
  name: string;
  model?: string;
  bytes?: number;
  main: boolean;
  own: boolean;
  next?: boolean;
  user?: string;
  problem?: string;
};

export type Warning = { problem: string; advice: string; now: boolean; ago_s: number };

export type Health = {
  measured: boolean;
  milli: number;
  slow: boolean;
  watched: boolean;
  fan?: { found: boolean; percent: number; rpm: number };
  warnings: Warning[] | null;
};

export type Machine = {
  name: string;
  arch: string;
  built: number;
  uptime_s: number;
  cpus: number;
  memory_bytes: number;
  memory_free_bytes: number;
  bundled_guests?: string[];
  clock: { time: number; source: "server" | "machine" | "build"; server: string; synced_s: number; problem?: string };
  network: {
    name: string;
    mac: string;
    address: string;
    bits: number;
    gateway: string;
    dns: string;
    received: number;
    sent: number;
    dropped: number;
  };
  health?: Health;
  drives: Drive[];
  crash_row: number;
  guests_held: boolean;
  crash_log_bytes: number;
  watchdog: boolean;
  stays_after_crash: boolean;
};

export type Update = {
  version: string;
  slot?: string;
  state?: "kept" | "trial" | "restarting";
  seconds_left?: number;
  other?: string;
  taken_back?: string;
  reason?: string;
  problem?: string;
};

export type Download = { name: string; state: string; done: number; size: number };
