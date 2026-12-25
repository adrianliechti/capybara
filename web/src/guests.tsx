// The guests: what runs, and one of them with its console and settings.
import { useState } from "react";
import { Cpu, Database, Gauge, MemoryStick, Monitor, Play, Plus, Settings2, Square, SquareTerminal, Trash2 } from "lucide-react";
import { api, at, get, look, message, useGuests, useMachine, useVolumes, visible } from "./api";
import { Console } from "./console";
import { bytes, list, loss, several, span } from "./format";
import { SettingsForm } from "./settings";
import type { Disk, Guest, Machine } from "./types";
import { Button, Checkbox, Empty, Facts, Lead, Loading, Notice, Page, Panel, Problem, Stat, State, useAsk, useTell, useWork } from "./ui";

export const guestLink = (name: string, tab = "") => `#/guests/${encodeURIComponent(name)}${tab && `/${tab}`}`;

export function address(g: Guest): string {
  if (g.address_in_use) return "Its address is in use by another device";
  if (g.address) return g.address;
  if (g.state === "running" && g.own_address) return "Waits for an address";
  if (g.settings?.network === "own") return g.settings.address ? g.settings.address.split("/")[0] : "Its own, from the router";
  const ports = g.settings?.ports.map((p) => `${p.host} → ${p.guest}`).join(", ");
  return ports ? `Ports ${ports}` : "";
}

function restarts(g: Guest): string {
  if (!g.last_end) return "";
  if (g.state === "waiting") return `After ${g.last_end}`;
  return g.restarts ? `Started again ${several(g.restarts, "time")}, the last after ${g.last_end}` : "";
}

/** Start or Stop, whichever fits the state. */
function PowerButton({ guest: g, small, onStart }: { guest: Guest; small?: boolean; onStart?: () => void }) {
  const ask = useAsk();
  const tell = useTell();
  const { busy, run } = useWork();
  if (g.state === "off") {
    const start = async () => {
      try {
        await api("POST", at("guests", g.name, "/start"));
        onStart?.();
      } catch (e) {
        tell("That did not work", message(e));
      }
      await look();
    };
    return (
      <Button small={small} icon={Play} busy={busy} kind={small ? "" : "primary"} aria-label={`Start ${g.name}`} onClick={() => run(start)}>
        Start
      </Button>
    );
  }
  const stop = async () => {
    await api("POST", at("guests", g.name, "/stop"));
    await look();
  };
  const question =
    g.state === "waiting"
      ? { title: `Keep ${g.name} off?`, content: <p>It was going to start again by itself.</p>, action: "Keep it off", run: stop }
      : {
          title: `Stop ${g.name} now?`,
          danger: true,
          action: "Stop",
          run: stop,
          content: (
            <>
              <p>
                This is like pulling the plug. {g.name} loses what it has not written to a disk yet, and all that is only in its memory.
              </p>
              {g.settings && !g.settings.disks.length && !g.settings.mounts?.length && !g.settings.files && (
                <p>
                  <strong>This guest has no disk, so all its changes are lost.</strong>
                </p>
              )}
              {!g.settings || g.settings.guest === "native" || g.settings.run ? (
                <p className="muted">Many programs end in order with Ctrl-C in the console.</p>
              ) : (
                <p className="muted">
                  To shut it down in order, type <code>exit</code> in its console.
                </p>
              )}
            </>
          ),
        };
  return (
    <Button small={small} icon={Square} kind={small ? "subtle" : ""} className="ends" aria-label={`Stop ${g.name}`} onClick={() => ask(question)}>
      Stop
    </Button>
  );
}

export function GuestsPage() {
  const { data, error } = useGuests();
  const machine = useMachine().data;
  const disks = useVolumes().data;
  const guests = data && visible(data);
  return (
    <Page
      title="Guests"
      description="Your virtual machines, and what they are using right now."
      aside={
        <a className="button primary" href="#/new">
          <Plus size={16} />
          New guest
        </a>
      }
    >
      <Problem error={error} />
      {machine?.guests_held && (
        <Notice tone="warning">
          Capybara OS crashed {machine.crash_row} times in a row, so no guest started by itself. You can start them here. They start by
          themselves again after you reboot the machine. <a href="#/machine">Look at the crash log</a>
        </Notice>
      )}
      {!guests ? (
        !error && <Loading />
      ) : !guests.length ? (
        <Panel flush>
          <Empty
            icon={Monitor}
            title="Nobody here yet"
            action={
              <a className="button primary" href="#/new">
                Create your first guest
              </a>
            }
          >
            Run a guest from the shell or save a configuration here.
          </Empty>
        </Panel>
      ) : (
        <>
          {machine && <Stats guests={guests} machine={machine} disks={disks} />}
          <Panel flush>
            <table className="data-table">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>State</th>
                  <th>Network</th>
                  <th className="number">CPU</th>
                  <th className="number">Memory</th>
                  <th>
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {guests.map((g) => (
                  <Row key={`${g.id} ${g.name}`} guest={g} />
                ))}
              </tbody>
            </table>
          </Panel>
        </>
      )}
    </Page>
  );
}

function Row({ guest: g }: { guest: Guest }) {
  const hint = g.problem
    ? "Its settings have a mistake"
    : !g.settings
      ? "Temporary instance"
      : "";
  return (
    <tr>
      <td>
        <Lead icon={Monitor}>
          <a className="name" href={guestLink(g.name)}>
            {g.name}
          </a>
          {hint && <small>{hint}</small>}
          {restarts(g) && <small>{restarts(g)}</small>}
        </Lead>
      </td>
      <td>
        <State guest={g} />
      </td>
      <td className="wide">{address(g)}</td>
      <td className="number" data-label="CPU">
        {g.load !== undefined && `${g.load} %`}
      </td>
      <td className="number" data-label="Memory">
        {g.memory_bytes > 0 && bytes(g.memory_bytes)}
      </td>
      <td className="actions">
        {(g.state === "running" || g.log) && (
          <a className="button small" href={guestLink(g.name, "console")} aria-label={`Console of ${g.name}`}>
            <SquareTerminal size={14} />
            {g.state === "running" ? "Console" : "Last output"}
          </a>
        )}
        <PowerButton guest={g} small />
      </td>
    </tr>
  );
}

function Stats({ guests, machine, disks }: { guests: Guest[]; machine: Machine; disks?: Disk[] }) {
  const runs = guests.filter((g) => g.state === "running");
  const waits = guests.filter((g) => g.state === "waiting").length;
  const known = !runs.length || runs.some((g) => g.load !== undefined);
  const load = runs.reduce((sum, g) => sum + (g.load || 0), 0) / machine.cpus;
  const used = machine.memory_bytes - machine.memory_free_bytes;
  const main = disks?.find((d) => !d.disk && d.volumes_ready);
  return (
    <div className="stats">
      <Stat icon={Monitor} title="Running guests" value={String(runs.length)} of={String(guests.length)} attention={waits > 0}>
        {waits ? `${several(waits, "guest")} will start again` : runs.length === guests.length ? "All of them are up" : "The others are off"}
      </Stat>
      <Stat icon={Cpu} title="CPU" value={known ? `${Math.round(load)} %` : "…"}>
        Used by guests, out of {several(machine.cpus, "CPU")}
      </Stat>
      <Stat icon={MemoryStick} title="Memory" value={bytes(used)} of={bytes(machine.memory_bytes)} href="#/machine" attention={used > machine.memory_bytes * 0.9}>
        Used by Capybara OS and guests
      </Stat>
      {main ? (
        <Stat icon={Database} title="Free space" value={bytes(main.free)} of={bytes(main.total)} href="#/volumes" attention={main.free < main.total * 0.1}>
          For volumes on the main disk
        </Stat>
      ) : (
        <Stat icon={Database} title="Free space" value={disks ? "None" : "…"} href="#/volumes">
          {disks ? "The main disk has no place for volumes" : "For volumes on the main disk"}
        </Stat>
      )}
    </div>
  );
}

export function GuestPage({ name, tab }: { name: string; tab: string }) {
  const { data, error } = useGuests();
  const g = data?.find((g) => g.name === name);
  const above = { label: "Guests", href: "#/guests" };
  if (!g) {
    return (
      <Page title={name} above={above}>
        <Problem error={error} />
        {data ? (
          <Panel flush>
            <Empty
              icon={Monitor}
              title={`There is no guest ${name}`}
              action={
                <a className="button" href="#/guests">
                  All guests
                </a>
              }
            >
              Somebody may have deleted it.
            </Empty>
          </Panel>
        ) : (
          !error && <Loading />
        )}
      </Page>
    );
  }
  const tabs = [
    { label: "Overview", href: guestLink(name), icon: Gauge, current: !tab },
    { label: "Console", href: guestLink(name, "console"), icon: SquareTerminal, current: tab === "console" },
    { label: "Settings", href: guestLink(name, "settings"), icon: Settings2, current: tab === "settings" },
  ];
  return (
    <Page
      title={name}
      above={above}
      tabs={tabs}
      full={tab === "console"}
      aside={
        <>
          <State guest={g} />
          <PowerButton guest={g} />
        </>
      }
    >
      <Problem error={error} />
      {tab === "console" ? <Console guest={g} /> : tab === "settings" ? <GuestSettings guest={g} /> : <Overview guest={g} />}
    </Page>
  );
}

function Overview({ guest: g }: { guest: Guest }) {
  const s = g.settings;
  return (
    <div className="columns">
      <Panel title="Now">
        <Facts
          rows={[
            ["Runs for", g.state === "running" ? span(g.uptime_s) : "It is off", restarts(g)],
            g.state === "running" && ["CPU", g.load === undefined ? "…" : `${g.load} % of ${several(g.cpus, "CPU")}`],
            g.memory_bytes > 0 && ["Memory", bytes(g.memory_bytes), s && `It can have ${bytes(s.memory * 2 ** 20)}`],
            ["Network", address(g) || "Shares the address of the machine"],
          ]}
        />
      </Panel>
      <Panel title="Set up with">
        {s ? (
          <Facts
            rows={[
              ["Runs", s.run || s.image || s.guest || "The guest that came with the machine", s.run ? "A container" : s.guest === "native" && "A program that runs without Linux"],
              s.guest === "native" && ["Files", s.files ? <a href="#/volumes">{s.files}</a> : "Temporary", !s.files && "It forgets them when it ends"],
              s.guest !== "native" && ["Disks", s.disks.length ? <a href="#/volumes">{list(s.disks)}</a> : "None", !s.disks.length && !s.mounts?.length && "It forgets everything when it ends"],
              !!s.mounts?.length && ["Named volumes", <a href="#/volumes">{list(s.mounts)}</a>],
              ["Hardware", `${several(s.cpus, "CPU")}, ${bytes(s.memory * 2 ** 20)} of memory`],
              ["Starts", s.autostart ? "With the machine" : "By hand", s.restart && "And again after an error"],
            ]}
          />
        ) : (
          <p className="muted">This instance was started from the shell. It has no saved settings.</p>
        )}
        {g.problem && <Problem error={`The settings have a mistake: ${g.problem}.`} />}
      </Panel>
    </div>
  );
}

function GuestSettings({ guest: g }: { guest: Guest }) {
  const machine = useMachine();
  const volumes = useVolumes();
  const guests = useGuests();
  const ask = useAsk();
  const tell = useTell();
  const [saved, setSaved] = useState(false);
  if (!g.settings) {
    return (
      <Panel title="Settings">
        <p>{g.name} has no saved settings. Named volumes keep their data when it exits.</p>
        <p>Create a guest to save its configuration.</p>
        <div>
          <a className="button" href="#/new">
            <Plus size={16} />
            New guest
          </a>
        </div>
      </Panel>
    );
  }
  if (!machine.data || !volumes.data || !guests.data) return machine.error || volumes.error ? <Problem error={machine.error || volumes.error} /> : <Loading />;

  const remove = async () => {
    if (g.state !== "off") return tell(`${g.name} still runs`, "Stop it first. Then you can delete it.");
    // Without an answer, the dialog offers the settings only.
    const disks = await get<Disk[]>("/v1/volumes").catch((): Disk[] => []);
    const own = disks.flatMap((d) => d.volumes).filter((v) => !v.image && (g.settings!.files === v.name || g.settings!.disks.includes(v.name)));
    ask({
      title: `Delete the guest ${g.name}?`,
      danger: true,
      action: "Delete",
      content: (
        <>
          <p>Its settings are lost.</p>
          {own.map((v) => {
            const others = v.needed_by.filter((n) => n !== g.name);
            const also = others.length ? ` ${list(others)} ${others.length > 1 ? "need" : "needs"} it too.` : "";
            return <Checkbox key={v.name} name={`volume:${v.name}`} label={`Delete the volume ${v.name} too`} hint={loss(v) + also} />;
          })}
        </>
      ),
      run: async (data) => {
        await api("DELETE", at("guests", g.name));
        const kept: string[] = [];
        for (const v of own) {
          if (data.has(`volume:${v.name}`)) await api("DELETE", at("volumes", v.name)).catch((e) => kept.push(`${v.name}: ${message(e)}`));
        }
        location.hash = "#/guests";
        await look();
        if (kept.length) setTimeout(() => tell("The guest is deleted, but not all volumes", ...kept));
      },
    });
  };

  return (
    <div className="narrow">
      {g.problem && <Problem error={`The settings have a mistake: ${g.problem}. Correct and save them.`} />}
      <SettingsForm
        name={g.name}
        settings={g.settings}
        machine={machine.data}
        disks={volumes.data}
        guests={guests.data}
        action="Save"
        onChange={() => setSaved(false)}
        submit={async (settings) => {
          await api("PUT", at("guests", g.name), settings);
          setSaved(true);
          await look();
        }}
      >
        {saved && (
          <Notice tone="positive">
            {g.state === "running"
              ? `Saved. ${g.name} runs with the old settings until it stops and starts again.`
              : `Saved. ${g.name} has the new settings from its next start on.`}
          </Notice>
        )}
      </SettingsForm>
      <Panel title="Delete">
        <p>This deletes the settings. You decide what happens to the volumes.</p>
        <div>
          <Button kind="danger" icon={Trash2} onClick={remove}>
            Delete guest
          </Button>
        </div>
      </Panel>
    </div>
  );
}

