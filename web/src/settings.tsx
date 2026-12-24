// The form with the common keys of NAME.vm, and the page for a new guest.
import { useState, type FormEvent, type ReactNode } from "react";
import { ArrowRight, Ban, CopyPlus, Database, HardDrive, Plus, X } from "lucide-react";
import { api, look, useGuests, useMachine, useVolumes } from "./api";
import { bytes, diskTitle } from "./format";
import type { Disk, Guest, Machine, Settings } from "./types";
import { Button, Checkbox, Choice, exact, Field, Input, Loading, Page, Panel, Problem, Segmented, Select, useTell, useWork } from "./ui";

const maxDisks = 4;
const maxPorts = 8;

const without = <T,>(list: T[], i: number) => list.filter((_, j) => j !== i);
const instead = <T,>(list: T[], i: number, value: T) => list.map((old, j) => (j === i ? value : old));

// What it runs, as one word. Without an image it is a guest that came with the
// machine.
function programs(machine: Machine, disks: Disk[], now: string) {
  const options = disks.flatMap((d) => d.volumes).filter((v) => v.image).map((v) => ({ value: `image ${v.name}`, label: `${v.name}, an uploaded image` }));
  if (machine.bundled_guest) options.unshift({ value: `guest ${machine.bundled_guest}`, label: `${machine.bundled_guest}, built in` });
  return known(options, now);
}

// known keeps a value that does not exist any more in the list, with a word about it.
function known(options: { value: string; label: string }[], ...values: string[]) {
  const missing = values.filter((value) => value && !options.some((o) => o.value === value));
  return [...options, ...missing.map((value) => ({ value, label: `${value.replace(/^\w+ /, "")} (does not exist)` }))];
}

export function SettingsForm({
  name,
  settings,
  machine,
  disks,
  guests,
  action,
  first,
  more = maxDisks,
  children,
  onChange,
  submit,
}: {
  name: string;
  settings: Settings;
  machine: Machine;
  disks: Disk[];
  guests: Guest[];
  action: string;
  /** Fields before the others. */
  first?: ReactNode;
  /** How many disks it can have here. */
  more?: number;
  /** What comes before the button. */
  children?: ReactNode;
  onChange?: () => void;
  submit: (settings: Settings) => Promise<unknown>;
}) {
  const saved = settings.image ? `image ${settings.image}` : settings.guest ? `guest ${settings.guest}` : "";
  const [draft, setDraft] = useState(() => ({
    ...settings,
    runs: saved || programs(machine, disks, "")[0]?.value || "",
    memory: String(settings.memory),
    cpus: String(settings.cpus),
    ports: settings.ports.map((p) => ({ host: String(p.host), guest: String(p.guest) })),
  }));
  const { busy, error, run } = useWork();
  const change = (part: Partial<typeof draft>) => {
    setDraft((old) => ({ ...old, ...part }));
    onChange?.();
  };

  const images = programs(machine, disks, saved);
  const volumes = disks.flatMap((d) => d.volumes).filter((v) => !v.image);
  const whole = machine.drives.filter((d) => /^(usb|sata)/.test(d.name) && !d.main && !d.own && !d.problem);
  const choices = known(
    [
      ...volumes.map((v) => ({ value: v.name, label: `${v.name}, ${bytes(v.size)}` })),
      ...whole.map((d) => ({ value: d.name, label: `${d.name}, the whole disk${d.model ? ` ${d.model.trim()}` : ""}` })),
    ],
    ...draft.disks,
  );
  const taken = draft.ports.flatMap(({ host }) =>
    guests
      .filter((g) => g.name !== name && g.settings?.network !== "own" && g.settings?.ports.some((p) => String(p.host) === host))
      .map((g) => `${g.name} also has port ${host}.`),
  );

  const send = (e: FormEvent) => {
    e.preventDefault();
    run(async () => {
      if (draft.disks.includes("")) throw new Error("Choose a volume for each disk, or remove the disk.");
      const [kind, program] = [draft.runs.slice(0, 5), draft.runs.slice(6)];
      await submit({
        image: kind === "image" ? program : "",
        guest: kind === "guest" ? program : "",
        memory: Number(draft.memory),
        cpus: Number(draft.cpus),
        disks: draft.disks,
        ports: draft.ports.map((p) => ({ host: Number(p.host), guest: Number(p.guest) })),
        network: draft.network,
        address: draft.network === "own" ? draft.address.trim() : "",
        autostart: draft.autostart,
        restart: draft.restart,
        other: draft.other || [],
      });
    });
  };

  return (
    <form onSubmit={send}>
      {first}
      <Panel title="Linux and hardware">
        {images.length ? (
          <Select
            label="Runs"
            value={draft.runs}
            onChange={(runs) => change({ runs })}
            options={images}
            hint={
              <>
                The program that starts Linux. You can upload more under <a href="#/volumes">Volumes</a>.
              </>
            }
          />
        ) : (
          <Problem error="This machine has no image that could run. Upload one under Volumes, such as debian.elf, which make guest-debian builds." />
        )}
        <div className="pair">
          <Input
            label="Memory in MiB"
            hint={`${bytes(machine.memory_free_bytes)} of ${bytes(machine.memory_bytes)} are free.`}
            type="number"
            inputMode="numeric"
            min={64}
            max={65536}
            required
            value={draft.memory}
            onChange={(e) => change({ memory: e.target.value })}
          />
          <Input
            label="CPUs"
            hint={`The machine has ${machine.cpus}.`}
            type="number"
            inputMode="numeric"
            min={1}
            max={16}
            required
            value={draft.cpus}
            onChange={(e) => change({ cpus: e.target.value })}
          />
        </div>
        {(choices.length > 0 || !first) && (
          <Field
            label={first ? "More disks" : "Disks"}
            hint={!first && !draft.disks.length ? "Without a disk, the guest forgets everything when it ends." : undefined}
          >
            {draft.disks.map((disk, i) => (
              <div className="entry" key={i}>
                <Select bare label={`Disk ${i + 1}`} value={disk} options={choices} onChange={(value) => change({ disks: instead(draft.disks, i, value) })} />
                <button type="button" className="icon-button" aria-label={`Remove disk ${i + 1} from the guest`} onClick={() => change({ disks: without(draft.disks, i) })}>
                  <X size={16} />
                </button>
              </div>
            ))}
            {draft.disks.length < more && choices.length > 0 && (
              <div>
                <Button small icon={Plus} onClick={() => change({ disks: [...draft.disks, ""] })}>
                  Add a disk
                </Button>
              </div>
            )}
          </Field>
        )}
      </Panel>
      <Panel title="Network">
        <Segmented
          label="Network"
          value={draft.network}
          onChange={(network) => change({ network })}
          options={[
            { value: "shared", label: "Address of the machine" },
            { value: "own", label: "Its own address" },
          ]}
        />
        {draft.network === "own" ? (
          <>
            <p className="muted">Like another computer in your network, with all its ports.</p>
            <Input
              label="Fixed address (optional)"
              hint="Address, bits of the network and the router. Without it, the router gives the guest an address."
              placeholder="192.168.1.50/24,192.168.1.1"
              value={draft.address}
              onChange={(e) => change({ address: e.target.value })}
              {...exact}
            />
          </>
        ) : (
          <Field label="Ports of the machine that lead to the guest" hint={taken.length ? `${taken.join(" ")} Only one of them can run at a time.` : undefined}>
            {draft.ports.map((p, i) => {
              const port = (key: "host" | "guest", label: string) => (
                <input
                  className="input"
                  type="number"
                  inputMode="numeric"
                  min={1}
                  max={65535}
                  required
                  aria-label={label}
                  value={p[key]}
                  onChange={(e) => change({ ports: instead(draft.ports, i, { ...p, [key]: e.target.value }) })}
                />
              );
              return (
                <div className="entry port" key={i}>
                  {port("host", "Port of the machine")}
                  <ArrowRight size={15} className="shrink-0 text-muted" aria-hidden />
                  {port("guest", "Port of the guest")}
                  <button type="button" className="icon-button" aria-label="Remove this port" onClick={() => change({ ports: without(draft.ports, i) })}>
                    <X size={16} />
                  </button>
                </div>
              );
            })}
            {draft.ports.length < maxPorts && (
              <div>
                <Button small icon={Plus} onClick={() => change({ ports: [...draft.ports, { host: "", guest: "" }] })}>
                  Add a port
                </Button>
              </div>
            )}
          </Field>
        )}
      </Panel>
      <Panel title="Start">
        <Checkbox label="Start with the machine" checked={draft.autostart} onChange={(e) => change({ autostart: e.target.checked })} />
        <Checkbox
          label="Start again after an error"
          hint="Also if its Linux crashes. Not after a shutdown or Stop."
          checked={draft.restart}
          onChange={(e) => change({ restart: e.target.checked })}
        />
        {!!draft.other?.length && (
          <p className="muted">
            These settings stay as they are: <code>{draft.other.join(" ")}</code>
          </p>
        )}
      </Panel>
      {children}
      <Problem error={error} />
      <div className="form-actions">
        <Button type="submit" kind="primary" busy={busy} disabled={!images.length}>
          {action}
        </Button>
      </div>
    </form>
  );
}

const fresh: Settings = {
  image: "", guest: "", memory: 512, cpus: 1, disks: [], ports: [], network: "shared", address: "", autostart: true, restart: true,
};

type Source = "new" | "clone" | "old" | "none";

export function NewGuestPage() {
  const machine = useMachine();
  const volumes = useVolumes();
  const guests = useGuests();
  const error = machine.error || volumes.error || guests.error;
  return (
    <Page title="New guest" description="Ready in a few seconds. You can change all of this later." above={{ label: "Guests", href: "#/guests" }}>
      {machine.data && volumes.data && guests.data ? (
        <NewGuest machine={machine.data} disks={volumes.data} guests={guests.data} />
      ) : error ? (
        <Problem error={error} />
      ) : (
        <Loading />
      )}
    </Page>
  );
}

// The names of volumes on other disks begin with that of the disk.
const prefix = (volume: string) => (volume.includes(":") ? `${volume.split(":")[0]}:` : "");

function NewGuest({ machine, disks, guests }: { machine: Machine; disks: Disk[]; guests: Guest[] }) {
  const places = disks.filter((d) => d.volumes_ready);
  const volumes = disks.flatMap((d) => d.volumes).filter((v) => !v.image);
  const [name, setName] = useState("");
  const [source, setSource] = useState<Source>(places.length ? "new" : "none");
  const [size, setSize] = useState("8");
  const [place, setPlace] = useState(places[0]?.disk || "");
  const [from, setFrom] = useState(volumes[0]?.name || "");
  const [old, setOld] = useState(volumes.find((v) => !v.user)?.name || "");
  const [start, setStart] = useState(true);
  const tell = useTell();

  const create = async (settings: Settings) => {
    const request: Record<string, unknown> = { name, settings, start };
    if (source === "new") request.new_disk = { name: (place && `${place}:`) + name, size_mib: Number(size) * 1024, from: "" };
    if (source === "clone") request.new_disk = { name: prefix(from) + name, size_mib: 0, from };
    if (source === "old") {
      if (!old) throw new Error("Choose a volume that no guest uses now.");
      settings.disks.unshift(old);
    }
    const { problem } = await (await api("POST", "/v1/guests", request)).json();
    await look();
    location.hash = `#/guests/${encodeURIComponent(name)}${start && !problem ? "/console" : ""}`;
    if (problem) {
      setTimeout(() => tell(`${name} did not start`, `The guest is there, but it could not start: ${problem}`, "You can change its settings and try again."));
    }
  };

  const options = [
    { value: "new" as const, label: "A new, empty disk", description: "Linux sets it up at the first start.", icon: HardDrive, ready: places.length },
    { value: "clone" as const, label: "A clone of a volume", description: "The same contents, and its own way from then on.", icon: CopyPlus, ready: volumes.length },
    { value: "old" as const, label: "A volume that is there", description: "Such as one that you uploaded.", icon: Database, ready: volumes.length },
    { value: "none" as const, label: "No disk", description: "It forgets everything when it ends.", icon: Ban, ready: 1 },
  ].filter((o) => o.ready);

  return (
    <div className="narrow">
      <SettingsForm
        name=""
        settings={fresh}
        machine={machine}
        disks={disks}
        guests={guests}
        action="Create guest"
        more={source === "none" ? maxDisks : maxDisks - 1}
        submit={create}
        first={
          <Panel title="Name and disk">
            <Input
              label="Name"
              hint="Letters, digits, dots, dashes and underscores. The disk gets the same name."
              placeholder="web"
              required
              autoFocus
              maxLength={45}
              pattern="[A-Za-z0-9._\-]+"
              value={name}
              onChange={(e) => setName(e.target.value)}
              {...exact}
            />
            <Field label="Disk">
              <Choice label="Disk" value={source} onChange={setSource} options={options} />
            </Field>
            {source === "new" && (
              <div className="pair">
                <Input
                  label="Size in GiB"
                  hint="It only takes the space that the guest fills. Debian needs 4 GiB or more."
                  type="number"
                  inputMode="numeric"
                  min={1}
                  max={512}
                  required
                  value={size}
                  onChange={(e) => setSize(e.target.value)}
                />
                {places.length > 1 && (
                  <Select label="On" value={place} onChange={setPlace} options={places.map((d) => ({ value: d.disk, label: `${diskTitle(d.disk)}, ${bytes(d.free)} free` }))} />
                )}
              </div>
            )}
            {source === "clone" && (
              <Select
                label="Clone of"
                value={from}
                onChange={setFrom}
                options={volumes.map((v) => ({ value: v.name, label: `${v.name}, ${bytes(v.size)}, ${bytes(v.used)} used` }))}
                hint="If a guest uses it now, the clone is like its disk after a loss of power."
              />
            )}
            {source === "old" && (
              <Select
                label="Volume"
                value={old}
                onChange={setOld}
                options={volumes.map((v) => ({ value: v.name, label: `${v.name}, ${bytes(v.size)}${v.user ? `, in use by ${v.user}` : ""}`, disabled: !!v.user }))}
              />
            )}
          </Panel>
        }
      >
        <Checkbox label="Start it now" checked={start} onChange={(e) => setStart(e.target.checked)} />
      </SettingsForm>
    </div>
  );
}
