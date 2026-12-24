// The console of a guest.
import { useEffect, useRef, useState } from "react";
import { Keyboard, Maximize2 } from "lucide-react";
import { api, at, message, Refusal, unreachable } from "./api";
import { Terminal, touch } from "./terminal";
import type { Guest } from "./types";
import { Button, Notice, Problem } from "./ui";

// The guest does not tell the size that it takes the terminal to have, so this
// window remembers what it said last.
const sizeOf = (name: string) => `size of ${name}`;

// Keys that a phone does not have, or that belong to the browser.
const keys: [label: string, title: string, key: string][] = [
  ["Esc", "Escape", "Escape"], ["Tab", "Tab", "Tab"], ["Ctrl", "Ctrl for the next key", ""], ["^C", "Ctrl C", "\x03"],
  ["←", "Left", "ArrowLeft"], ["↑", "Up", "ArrowUp"], ["↓", "Down", "ArrowDown"], ["→", "Right", "ArrowRight"],
  ...["/", "-", "|", "~"].map((key): [string, string, string] => [key, key, key]),
];

const wait = (ms: number) => new Promise((done) => setTimeout(done, ms));

export function Console({ guest }: { guest: Guest }) {
  const { name, state } = guest;
  const running = state === "running";
  const frame = useRef<HTMLDivElement>(null);
  const terminal = useRef<Terminal>(null);
  const [held, setHeld] = useState(false);
  const [open, setOpen] = useState(touch);
  const [size, setSize] = useState("");
  const [lost, setLost] = useState<unknown>(null);
  const [untold, setUntold] = useState<unknown>(null);

  // A shorter uptime is that of another process.
  const seen = useRef({ id: 0, uptime: 0, run: 0 });
  if (running) {
    const last = seen.current;
    const again = guest.id !== last.id || guest.uptime_s + 1 < last.uptime;
    seen.current = { id: guest.id || 0, uptime: guest.uptime_s, run: last.run + Number(again) };
  }
  const run = seen.current.run;

  useEffect(() => {
    const t = (terminal.current = new Terminal(`Console of ${name}`, () => {}));
    t.onhold = setHeld;
    frame.current!.append(t.node);
    const [columns, rows] = (sessionStorage.getItem(sizeOf(name)) || "80 24").split(" ").map(Number);
    t.resize(columns, rows);
    setSize(`${columns} × ${rows}`);
    const resized = new ResizeObserver(() => t.scale());
    resized.observe(t.node);
    if (!touch) t.focus();
    return () => {
      resized.disconnect();
      t.node.remove();
    };
  }, [name]);

  useEffect(() => {
    const t = terminal.current!;
    const stop = new AbortController();
    const over = () => stop.signal.aborted;

    // show writes what there was before. It can have questions, whose answers
    // somebody else has given.
    const show = (data: ArrayBuffer) => {
      t.replays = true;
      t.write(data);
      t.replays = false;
    };

    if (!running) {
      t.send = () => {};
      api("GET", at("guests", name, "/log"), undefined, stop.signal)
        .then((answer) => answer.arrayBuffer())
        .then((data) => {
          t.reset();
          show(data);
        })
        .catch(() => {});
      return () => stop.abort();
    }

    // Typing. One request after the other keeps the keys in order.
    let waiting = "";
    let typing = false;
    t.send = async (text) => {
      waiting += text;
      if (typing) return;
      typing = true;
      try {
        while (waiting && !over()) {
          const part = waiting.slice(0, 4096);
          waiting = waiting.slice(part.length);
          await api("POST", at("guests", name, `/console?id=${seen.current.id}`), new TextEncoder().encode(part));
        }
        setUntold(null);
      } catch (e) {
        waiting = "";
        if (!over() && !(e instanceof Refusal && e.status === 404)) setUntold(e);
      }
      typing = false;
    };

    // Reading. Each request waits for output, and the next one says how far
    // this terminal is.
    const read = async () => {
      let next = 0;
      let first = true;
      t.reset();
      while (!over()) {
        if (document.hidden) {
          await wait(300);
          continue;
        }
        try {
          const answer = await api("GET", at("guests", name, `/console?id=${seen.current.id}&from=${next}`), undefined, stop.signal);
          const data = await answer.arrayBuffer();
          const from = next;
          next = Number(answer.headers.get("Next"));
          if (next - data.byteLength > from) t.skip();
          if (first) show(data);
          else t.write(data);
          first = false;
          setLost(null);
        } catch (e) {
          if (over()) return;
          if (e instanceof Refusal && (e.status === 401 || e.status === 404)) return; // it ended
          setLost(e instanceof Refusal ? e : new Error(unreachable));
          await wait(1500);
        }
      }
    };
    read();
    return () => {
      stop.abort();
      setLost(null);
    };
  }, [name, running, run]);

  const press = (label: string, key: string) => {
    const t = terminal.current!;
    if (label === "Ctrl") t.hold(!t.control);
    else t.key(key);
  };

  const fill = () => {
    const t = terminal.current!;
    const [columns, rows] = t.fill();
    sessionStorage.setItem(sizeOf(name), `${columns} ${rows}`);
    setSize(`${columns} × ${rows}`);
    t.send(`stty cols ${columns} rows ${rows}\r`);
    t.focus();
  };

  return (
    <>
      <Problem error={lost} />
      {untold != null && <Problem error={`The machine did not get what you typed. ${message(untold)}`} />}
      {!running && (
        <Notice>
          {guest.log ? `${name} does not run. This is the end of its last output.` : `${name} does not run, and there is no output of it.`}
        </Notice>
      )}
      <div className="console" ref={frame}>
        <div className="console-bar">
          <span>{size}</span>
          <Button small kind="subtle" icon={Keyboard} aria-expanded={open} title="Such as Ctrl and W, which closes the tab of a browser" onClick={() => setOpen(!open)}>
            Keys
          </Button>
          <Button
            small
            kind="subtle"
            icon={Maximize2}
            disabled={!running}
            title="Types a command with the new size. Use it at the prompt of a shell, not in a program"
            onClick={fill}
          >
            Fit to window
          </Button>
        </div>
        {open && (
          // The keyboard of a phone stays open.
          <div className="keys" role="group" aria-label="Keys" onPointerDown={(e) => e.preventDefault()}>
            {keys.map(([label, title, key]) => (
              <button key={label} type="button" aria-label={title} aria-pressed={label === "Ctrl" ? held : undefined} onClick={() => press(label, key)}>
                {label}
              </button>
            ))}
          </div>
        )}
      </div>
    </>
  );
}
