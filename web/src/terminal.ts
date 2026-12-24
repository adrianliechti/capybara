// Terminal draws a Screen and turns keys into what a VT100 sends.
import { Screen, type Line, type Pen } from "./screen";

// h makes an element. What a guest writes only gets into the page as text.
function h<K extends keyof HTMLElementTagNameMap>(tag: K, props: Record<string, string> = {}, ...children: (Node | string)[]) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) node.setAttribute(key, value);
  node.append(...children);
  return node;
}

const colors = ["#2e3a40", "#f0867c", "#8fce9b", "#e0bd6b", "#85b5ea", "#cfa1e0", "#7cc7d0", "#d6dde1",
  "#71828c", "#ffa79f", "#abe3b6", "#f3d588", "#a8cdf7", "#e2bdf0", "#9fe0e8", "#ffffff"];
export const touch = matchMedia("(pointer: coarse)").matches;
const back = "#171717", front = "#f5f5f5";

function color(value: number | string, bold?: boolean): string {
  if (typeof value === "string") return value;
  if (value < 8 && bold) value += 8;
  if (value < 16) return colors[value];
  if (value >= 232) return `rgb(${Array(3).fill(8 + 10 * (value - 232))})`;
  const level = (n: number) => (n ? 55 + 40 * n : 0);
  value -= 16;
  return `rgb(${level(Math.floor(value / 36))},${level(Math.floor(value / 6) % 6)},${level(value % 6)})`;
}

const keys: Record<string, string> = {
  Enter: "\r", Tab: "\t", Escape: "\x1b", Backspace: "\x7f", Insert: "\x1b[2~", Delete: "\x1b[3~", PageUp: "\x1b[5~", PageDown: "\x1b[6~",
  F1: "\x1bOP", F2: "\x1bOQ", F3: "\x1bOR", F4: "\x1bOS", F5: "\x1b[15~", F6: "\x1b[17~", F7: "\x1b[18~", F8: "\x1b[19~",
  F9: "\x1b[20~", F10: "\x1b[21~", F11: "\x1b[23~", F12: "\x1b[24~",
};
const arrows: Record<string, string> = { ArrowUp: "A", ArrowDown: "B", ArrowRight: "C", ArrowLeft: "D", End: "F", Home: "H" };
const apple = /Mac|iPhone|iPad/.test(navigator.platform);

export class Terminal {
  send: (text: string) => void;
  replays = false; // old output, whose questions are answered already
  control = false; // the next character is one with Ctrl
  onhold?: (on: boolean) => void;
  screen: Screen;
  node: HTMLElement;
  private input: HTMLTextAreaElement;
  private view: HTMLElement;
  private past = h("div");
  private now = h("div");
  private decoder = new TextDecoder();
  private frame = 0;
  private cursor = -1;

  // send gets what somebody types.
  constructor(label: string, send: (text: string) => void) {
    this.send = send;
    this.screen = new Screen(80, 24, (text) => { if (!this.replays) send(text); });
    // Phones only tell about Backspace if there is something to remove.
    this.input = h("textarea", {
      "aria-label": `${label}. Shift and Tab leave it.`, autocapitalize: "off", autocomplete: "off", autocorrect: "off", spellcheck: "false", rows: "1",
    });
    this.input.value = " ";
    this.view = h("div", { class: "screen" }, this.past, this.now, this.input);
    this.node = h("div", { class: "terminal", tabindex: "-1" }, this.view);
    this.listen();
  }

  // write takes bytes, and draws them with the next picture.
  write(data: ArrayBuffer) {
    this.screen.write(this.decoder.decode(data, { stream: true }));
    this.draw();
  }

  // skip is for output that is missing, maybe in the middle of a sequence.
  skip() {
    this.decoder = new TextDecoder();
    this.screen.state = this.screen.ground;
  }

  reset() {
    this.decoder = new TextDecoder();
    this.screen.reset();
    this.draw();
  }

  draw() {
    this.frame ||= requestAnimationFrame(() => {
      this.frame = 0;
      const { node, screen } = this;
      const follows = node.scrollTop + node.clientHeight >= node.scrollHeight - 8;
      if (screen.cleared) this.past.replaceChildren();
      screen.cleared = false;
      this.past.append(...screen.history.map((line) => this.line(line)));
      screen.history = [];
      while (this.past.childNodes.length > 2000) this.past.firstChild!.remove();
      this.past.hidden = !!screen.other;
      while (this.now.childNodes.length > screen.rows) this.now.lastChild!.remove();
      while (this.now.childNodes.length < screen.rows) this.now.append(h("div"));
      if (this.cursor >= 0) screen.dirty.add(this.cursor);
      this.cursor = screen.row;
      screen.dirty.add(this.cursor);
      for (const row of screen.dirty) {
        if (row < screen.rows) this.now.childNodes[row].replaceWith(this.line(screen.lines[row], row === screen.row && screen.visible ? screen.column : -1));
      }
      screen.dirty = new Set();
      // The place of the input is where a phone shows its keyboard's help.
      this.input.style.top = `${(this.past.hidden ? 0 : this.past.offsetHeight) + (this.now.childNodes[screen.row] as HTMLElement).offsetTop - this.now.offsetTop}px`;
      this.input.style.left = `${Math.min(screen.column, 78)}ch`;
      if (follows) node.scrollTop = node.scrollHeight;
    });
  }

  private line({ text, pens }: Line, cursor = -1) {
    const node = h("div", { class: "line" });
    let end = text.length;
    while (end > cursor + 1 && text[end - 1] === " " && pens[end - 1].bg === -1 && !pens[end - 1].inverse) end--;
    for (let i = 0; i < end;) {
      const pen = pens[i];
      let n = i + 1;
      if (i !== cursor) while (n < end && pens[n] === pen && n !== cursor) n++;
      else while (n < end && text[n] === "") n++;
      const part = text.slice(i, n).join("");
      if (i !== cursor && pen.bg === -1 && pen.fg === -1 && Object.keys(pen).length === 2) node.append(part);
      else node.append(this.run(part, pen, i === cursor));
      i = n;
    }
    if (!node.firstChild) node.append(h("br")); // so that it is copied as a line
    return node;
  }

  private run(text: string, pen: Pen, cursor: boolean) {
    const names: string[] = (["bold", "dim", "italic", "underline", "strike"] as const).filter((name) => pen[name]);
    if (cursor) names.push("cursor");
    const span = h("span", { class: names.join(" ") }, pen.hidden ? " ".repeat(text.length) : text);
    let fg = pen.fg === -1 ? "" : color(pen.fg, pen.bold), bg = pen.bg === -1 ? "" : color(pen.bg);
    if (pen.inverse) [fg, bg] = [bg || back, fg || front];
    // The policy for this page forbids style attributes, but not this.
    if (fg) span.style.color = fg;
    if (bg) span.style.backgroundColor = bg;
    return span;
  }

  // Size

  private measure() {
    const probe = h("span", { class: "line" }, "0".repeat(100));
    this.now.append(probe);
    const size = parseFloat(getComputedStyle(this.node).fontSize);
    const width = probe.getBoundingClientRect().width / 100 / size;
    probe.remove();
    const style = getComputedStyle(this.node);
    return { width, room: this.node.clientWidth - parseFloat(style.paddingLeft) * 2, height: this.node.clientHeight - parseFloat(style.paddingTop) * 2 };
  }

  // scale chooses letters with which all columns fit, unless they get too
  // small. Then the terminal scrolls sideways.
  scale() {
    const { width, room, height } = this.measure();
    if (!room || !width) return;
    const { columns, rows } = this.screen;
    const size = Math.min(room / columns / width, Math.max(height / rows / 1.25, 13), 18);
    this.node.style.fontSize = Math.max(Math.floor(size * 10) / 10, 9) + "px";
    // Older lines are above the view, or they look like a part of vi.
    this.now.style.minHeight = height + "px";
    this.draw();
    this.node.scrollTop = this.node.scrollHeight;
  }

  // fill makes the terminal as large as there is room with letters of a good
  // size, and returns the columns and rows. The guest has to learn them.
  fill() {
    const { width, room, height } = this.measure();
    const size = touch ? 12 : 14;
    this.resize(Math.floor(room / (size * width)), Math.floor(height / (size * 1.25)));
    return [this.screen.columns, this.screen.rows];
  }

  resize(columns: number, rows: number) {
    this.screen.resize(Math.min(Math.max(columns, 20), 300), Math.min(Math.max(rows, 5), 120));
    this.scale();
  }

  // Input

  key(name: string) { // of the row of keys, or an arrow
    if (arrows[name]) this.send((this.screen.arrows ? "\x1bO" : "\x1b[") + arrows[name]);
    else this.type(keys[name] || name);
  }

  type(text: string) {
    if (this.control && text.length === 1) {
      const code = text.toUpperCase().charCodeAt(0);
      if (code >= 63 && code < 96) text = String.fromCharCode(code === 63 ? 127 : code & 31);
      else if (text === " ") text = "\0";
      this.hold(false);
    }
    this.send(text);
  }

  hold(on: boolean) {
    this.control = on;
    this.onhold?.(on);
  }

  private press(e: KeyboardEvent): boolean {
    const { key } = e;
    if (e.isComposing || key === "Dead" || key === "Process" || key === "Unidentified" || e.metaKey) return false;
    if (key === "Tab" && e.shiftKey) return false; // the way out for a keyboard
    const letter = [...key].length === 1;
    if (letter && e.getModifierState("AltGraph")) return false;
    if (letter && e.ctrlKey) {
      if (e.shiftKey && /^[cv]$/i.test(key)) return false;
      const code = key === " " ? 64 : key === "/" ? 95 : key.toUpperCase().charCodeAt(0);
      if (code < 63 || code > 95) return false;
      this.send((e.altKey ? "\x1b" : "") + String.fromCharCode(code & 31));
      return true;
    }
    if (letter) {
      if (!e.altKey || apple) return false; // it comes as input
      this.send("\x1b" + key);
      return true;
    }
    if (arrows[key]) {
      const more = 1 + Number(e.shiftKey) + 2 * Number(e.altKey) + 4 * Number(e.ctrlKey);
      if (more === 1) this.key(key);
      else this.send(`\x1b[1;${more}${arrows[key]}`);
      return true;
    }
    if (!keys[key]) return false;
    if (e.shiftKey && (key === "PageUp" || key === "PageDown")) this.node.scrollBy(0, (key === "PageUp" ? -0.9 : 0.9) * this.node.clientHeight);
    else this.send((e.altKey ? "\x1b" : "") + keys[key]);
    return true;
  }

  private listen() {
    const { node, input } = this;
    const again = () => {
      input.value = " ";
      input.setSelectionRange(1, 1);
    };
    node.addEventListener("keydown", (e) => {
      const selected = !getSelection()?.isCollapsed;
      if (e.target !== input) {
        // Somebody selected text with the mouse. Copying works, and all other
        // keys are for the guest.
        if (e.metaKey || e.ctrlKey && /^c$/i.test(e.key) && selected || ["Control", "Shift", "Alt", "Meta", "Tab"].includes(e.key)) return;
        input.focus({ preventScroll: true });
      }
      if (this.press(e)) {
        e.preventDefault();
        node.scrollTop = node.scrollHeight;
      }
    });
    const typed = () => {
      const text = input.value;
      if (text === "") this.send("\x7f");
      else if (text !== " ") this.type(text.replace(/^ /, "").replace(/\n/g, "\r"));
      again();
      node.scrollTop = node.scrollHeight;
    };
    input.addEventListener("input", (e) => { if (!(e as InputEvent).isComposing) typed(); });
    input.addEventListener("compositionend", typed);
    input.addEventListener("focus", again);
    node.addEventListener("paste", (e) => {
      e.preventDefault();
      this.paste(e.clipboardData?.getData("text/plain") || "");
    });
    node.addEventListener("mouseup", () => { if (getSelection()?.isCollapsed) input.focus({ preventScroll: true }); });
  }

  // paste leaves out the character that could end a bracketed paste, so that a
  // copied text cannot type commands behind it.
  private paste(text: string) {
    text = text.replace(/\r?\n/g, "\r").replace(/\x1b/g, "");
    if (text) this.send(this.screen.pastes ? `\x1b[200~${text}\x1b[201~` : text);
  }

  focus() { this.input.focus({ preventScroll: true }); }
}
