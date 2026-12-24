// The machine itself.
import { useQuery } from "@tanstack/react-query";
import { HardDrive, Power, RotateCw } from "lucide-react";
import { api, get, leave, look, message, useMachine, useUpdate } from "./api";
import { bytes, list, sentence, several, span, time } from "./format";
import type { Drive, Guest, Health, Machine, Update } from "./types";
import { Button, Empty, Facts, Lead, Loading, Meter, Notice, Page, Panel, Problem, useAsk, useTell } from "./ui";

type Power = "reboot" | "poweroff" | "switch";

function usePower() {
  const ask = useAsk();
  const tell = useTell();
  return async (what: Power) => {
    let runs: Guest[];
    try {
      runs = (await get<Guest[]>("/v1/guests")).filter((g) => !g.service && g.state === "running");
    } catch (e) {
      return tell("That did not work", message(e));
    }
    const again = runs.filter((g) => g.settings?.autostart).map((g) => g.name);
    const reboot = what !== "poweroff";
    ask({
      title: { switch: "Go to the other version?", reboot: "Reboot the machine?", poweroff: "Power off the machine?" }[what],
      action: { switch: "Restart with it", reboot: "Reboot", poweroff: "Power off" }[what],
      danger: true,
      content: (
        <>
          {what === "switch" && <p>The machine starts again with it. It stays if it works for a minute. Otherwise this version comes back.</p>}
          {runs.length ? (
            <p>
              <strong>
                {list(runs.map((g) => g.name))} {runs.length > 1 ? "end" : "ends"} at once, like after a loss of power.
              </strong>{" "}
              What their Linux has not written to a disk is lost.
            </p>
          ) : (
            <p>No guest runs.</p>
          )}
          {!reboot && <p>This page cannot switch the machine on again. Somebody has to do that at the machine.</p>}
          {reboot && runs.length > 0 && (
            <p>{again.length ? `${list(again)} ${again.length > 1 ? "start" : "starts"} again with the machine.` : "None of them starts again by itself."}</p>
          )}
          {reboot && <p className="muted">You have to log in again afterwards.</p>}
        </>
      ),
      run: async () => {
        await api("POST", what === "switch" ? "/v1/update/switch" : `/v1/machine/${what}`);
        leave(reboot);
      },
    });
  };
}

export function MachinePage() {
  const { data: m, error } = useMachine();
  const update = useUpdate();
  const power = usePower();
  return (
    <Page
      title="Machine"
      description="The hardware underneath, and how it is doing."
      aside={
        <>
          <Button icon={RotateCw} onClick={() => power("reboot")}>
            Reboot
          </Button>
          <Button icon={Power} className="ends" onClick={() => power("poweroff")}>
            Power off
          </Button>
        </>
      }
    >
      <Problem error={error} />
      {m ? (
        <>
          <div className="columns">
            <Overview machine={m} />
            <div className="column">
              {update.data && <Version machine={m} update={update.data} go={() => power("switch")} />}
              <Network machine={m} />
            </div>
          </div>
          <Drives drives={m.drives} />
          <CrashLog size={m.crash_log_bytes} />
        </>
      ) : (
        !error && <Loading />
      )}
    </Page>
  );
}

function Overview({ machine: m }: { machine: Machine }) {
  const used = m.memory_bytes - m.memory_free_bytes;
  const source = {
    server: `From ${m.clock.server || "a time server"}, ${span(m.clock.synced_s)} ago`,
    machine: "From the clock of the machine",
    build: "Wrong: the machine has no clock, and no time server has answered yet",
  }[m.clock.source];
  return (
    <Panel title={m.name}>
      {m.health?.warnings?.map((w) => (
        <Notice key={w.problem} tone={w.now ? "danger" : "warning"}>
          <strong>
            {sentence(w.problem)}, {w.now ? "now" : `${span(w.ago_s)} ago`}.
          </strong>{" "}
          Please {w.advice}.
        </Notice>
      ))}
      <Facts
        rows={[
          ["Runs for", span(m.uptime_s)],
          ["CPUs", `${m.cpus}, ${{ arm64: "ARM, 64 bits", amd64: "x86, 64 bits" }[m.arch] || m.arch}`],
          [
            "Memory",
            <>
              {bytes(used)} of {bytes(m.memory_bytes)} in use
              <Meter value={used} max={m.memory_bytes} label="Memory in use" />
            </>,
          ],
          m.health && ["Temperature", m.health.measured ? `${(m.health.milli / 1000).toFixed(1)} °C` : "Unknown, the sensor does not answer", cooling(m.health)],
          ["Time", time(m.clock.time), source + (m.clock.problem ? `. The last answer: ${m.clock.problem}` : "")],
          [
            "After a crash",
            m.stays_after_crash ? "Stays off, because of the file crash.stop" : "Starts again by itself",
            m.watchdog ? "A watchdog also ends a hang" : "No watchdog, so it cannot end a hang",
          ],
        ]}
      />
    </Panel>
  );
}

function cooling({ slow, watched, fan }: Health) {
  const words: string[] = [];
  if (fan?.found) words.push(!fan.percent ? "The fan is off" : fan.rpm ? `The fan turns at ${fan.percent} %, ${fan.rpm} rpm` : "The fan should turn, but does not");
  else if (fan) words.push("No fan found");
  if (slow) words.push("The firmware slows the CPU down");
  if (!watched) words.push("The firmware does not say whether the voltage is right");
  return words.join(". ");
}

function Version({ machine: m, update: u, go }: { machine: Machine; update: Update; go: () => void }) {
  const trial = u.state === "trial";
  return (
    <Panel title="Version">
      {u.taken_back && (
        <Notice tone="danger">
          <strong>Version {u.taken_back} was taken back</strong>: {u.reason}
        </Notice>
      )}
      {trial && (
        <Notice tone="warning">
          This version is on trial. {u.problem ? `It does not work yet: ${u.problem}.` : `It stays if it works for ${u.seconds_left} s more.`} Otherwise the other
          one comes back.
        </Notice>
      )}
      <Facts
        rows={[
          ["Runs now", u.version, `${u.slot ? `Slot ${u.slot}. ` : ""}Built ${time(m.built)}`],
          u.slot && [
            "Other version",
            u.other || "None",
            u.other && !trial && (
              <Button small icon={RotateCw} onClick={go}>
                Go to this version
              </Button>
            ),
          ],
          [
            "New versions",
            u.slot ? (
              <>
                Install one with <code>capy update FILE</code>
              </>
            ) : (
              <span className="muted">Not possible: {u.problem}</span>
            ),
          ],
        ]}
      />
    </Panel>
  );
}

function Network({ machine: { network: n } }: { machine: Machine }) {
  return (
    <Panel title="Network">
      {n.name ? (
        <Facts
          rows={[
            ["Address", n.address ? `${n.address}/${n.bits}` : "None yet"],
            ["Router", n.gateway || "None"],
            ["Name server", n.dns || "None"],
            ["Controller", n.name, n.mac],
            ["Packets", `${n.received} received, ${n.sent} sent, ${n.dropped} dropped`],
          ]}
        />
      ) : (
        <p>The machine has no network controller that Capybara OS knows.</p>
      )}
    </Panel>
  );
}

function purpose(d: Drive) {
  if (d.problem) return `Not usable: ${d.problem}`;
  const use = d.main
    ? "The disk of Capybara OS"
    : d.next
      ? "The disk of Capybara OS from the next start on"
      : d.own
        ? "Has files and volumes of Capybara OS"
        : "Not used by Capybara OS";
  return use + (d.user ? `, in use by ${d.user}` : "");
}

const Drives = ({ drives }: { drives: Drive[] }) => (
  <Panel flush title="Disks" aside={<a href="#/volumes">Volumes and free space</a>}>
    {drives.length ? (
      <table className="data-table">
        <thead>
          <tr>
            <th>Name</th>
            <th>Use</th>
            <th className="number">Size</th>
          </tr>
        </thead>
        <tbody>
          {drives.map((d) => (
            <tr key={d.name}>
              <td>
                <Lead icon={HardDrive}>
                  <span className="name">{d.name}</span>
                  {d.model?.trim() && <small>{d.model.trim()}</small>}
                </Lead>
              </td>
              <td className="wide">{purpose(d)}</td>
              <td className="number">{!!d.bytes && bytes(d.bytes)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    ) : (
      <Empty icon={HardDrive} title="No disk">
        Files and volumes need one.
      </Empty>
    )}
  </Panel>
);

function CrashLog({ size }: { size: number }) {
  const ask = useAsk();
  const { data: text = "", error } = useQuery({
    queryKey: ["crash-log", size],
    queryFn: async ({ signal }) => (await (await api("GET", "/v1/machine/crash-log", undefined, signal)).text()).trim(),
    enabled: size > 0,
    staleTime: Infinity,
  });
  if (!size) {
    return (
      <Panel title="Crash log">
        <p className="muted">No crashes on record.</p>
      </Panel>
    );
  }
  const crashes = several(text.match(/^=== /gm)?.length || 1, "crash", "crashes");
  const remove = () =>
    ask({
      title: "Delete the crash log?",
      danger: true,
      action: "Delete",
      content: <p>The report of {crashes} is lost.</p>,
      run: async () => {
        await api("DELETE", "/v1/machine/crash-log");
        await look();
      },
    });
  return (
    <Panel
      title="Crash log"
      aside={
        <Button small kind="danger" onClick={remove}>
          Delete the log
        </Button>
      }
    >
      <Problem error={error} />
      <p>
        {sentence(crashes)}, the newest first. <strong>Read it before you pass it on.</strong> It has the last lines of the console.
      </p>
      <pre className="log" tabIndex={0}>
        {text}
      </pre>
    </Panel>
  );
}
