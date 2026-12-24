// Screen follows what a VT100, with the colors and the second screen of an
// xterm, does with the output of shells, top and vi. It knows nothing of the
// page, so tests run it alone. terminal.ts draws it.

type Color = number | string; // -1 for that of the terminal

export type Pen = {
  fg: Color; bg: Color; bold?: boolean; dim?: boolean; italic?: boolean; underline?: boolean; inverse?: boolean; hidden?: boolean; strike?: boolean;
};
// A character of two columns has an empty text in the second one.
export type Line = { text: string[]; pens: Pen[] };
type Place = { row: number; column: number; pen: Pen; set: number; origin: boolean; full: boolean; sets: boolean[] };

const plain: Pen = Object.freeze({ fg: -1, bg: -1 });
const maxHistory = 2000;

// The line-drawing characters of a VT100, from _ to ~.
const drawing = " ◆▒␉␌␍␊°±␤␋┘┐┌└┼⎺⎻─⎼⎽├┤┴┬│≤≥π≠£·";

// Characters of two columns, and those that belong to the one before.
const wide = /[\u1100-\u115f\u2e80-\u303e\u3041-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe6f\uff00-\uff60\uffe0-\uffe6\u{1f300}-\u{1f64f}\u{1f680}-\u{1f6ff}\u{1f900}-\u{1faff}\u{20000}-\u{3fffd}]/u;
const joined = /[\p{Mn}\p{Me}\p{Cf}]/u;

const blank = (columns: number, pen: Pen): Line => ({ text: Array(columns).fill(" "), pens: Array(columns).fill(pen) });

export class Screen {
  columns: number;
  rows: number;
  reply: (text: string) => void;
  history!: Line[]; // lines that left at the top since somebody took them
  cleared!: boolean; // and those before are gone
  lines!: Line[];
  other!: { lines: Line[]; saved: Place | null } | null; // the main screen while a program has the second one
  row!: number;
  column!: number;
  top!: number;
  bottom!: number;
  pen!: Pen;
  tabs!: boolean[] | null; // every eighth column
  sets!: boolean[]; // whether G0 and G1 have the line-drawing characters
  set!: number;
  full!: boolean; // the next character starts a new line
  last!: string;
  wraps!: boolean;
  inserts!: boolean;
  origin!: boolean;
  arrows!: boolean;
  pastes!: boolean;
  visible!: boolean;
  saved!: Place | null;
  dirty: Set<number> = new Set();
  state!: (ch: string, code: number) => void;
  marks = "";
  values = "";
  length = 0;

  // reply gets what a terminal answers to questions. It is only the position of
  // the cursor or a constant, never something that the output contained.
  constructor(columns: number, rows: number, reply: (text: string) => void = () => {}) {
    this.columns = columns;
    this.rows = rows;
    this.reply = reply;
    this.reset();
  }

  reset() {
    this.history = [];
    this.cleared = true;
    this.lines = Array.from({ length: this.rows }, () => blank(this.columns, plain));
    this.other = null;
    this.row = this.column = 0;
    this.top = 0;
    this.bottom = this.rows - 1;
    this.pen = plain;
    this.tabs = null;
    this.sets = [false, false];
    this.set = 0;
    this.full = false;
    this.last = "";
    this.wraps = true;
    this.inserts = this.origin = this.arrows = this.pastes = false;
    this.visible = true;
    this.saved = null;
    this.state = this.ground;
    this.changed();
  }

  changed(from = 0, to = this.rows - 1) {
    for (let i = from; i <= to; i++) this.dirty.add(i);
  }

  write(text: string) {
    for (const ch of text) this.state(ch, ch.codePointAt(0)!);
  }

  resize(columns: number, rows: number) {
    const fit = (lines: Line[]) => {
      for (const line of lines) {
        while (line.text.length < columns) { line.text.push(" "); line.pens.push(plain); }
        line.text.length = line.pens.length = columns;
      }
    };
    // Lines below the cursor go first, then those at the top.
    const cut = (lines: Line[], cursor: { row: number }, main: boolean) => {
      fit(lines);
      while (lines.length > rows) {
        if (cursor.row < lines.length - 1) lines.pop();
        else {
          const line = lines.shift()!;
          if (main) this.leave(line);
          cursor.row--;
        }
      }
      while (lines.length < rows) lines.push(blank(columns, plain));
    };
    cut(this.lines, this, !this.other);
    if (this.other) cut(this.other.lines, this.saved || { row: 0 }, true);
    this.columns = columns;
    this.rows = rows;
    this.top = 0;
    this.bottom = rows - 1;
    this.row = Math.max(0, Math.min(this.row, rows - 1));
    this.column = Math.min(this.column, columns - 1);
    this.full = false;
    this.dirty = new Set();
    this.changed();
  }

  leave(line: Line) {
    this.history.push(line);
    if (this.history.length > maxHistory) this.history.shift();
  }

  // States: each takes one character and may choose the next state.

  ground(ch: string, code: number): void {
    if (code < 32 || code === 127) this.control(code);
    else if (code >= 0x80 && code < 0xa0) return; // C1, which UTF-8 does not use
    else this.print(ch, code);
  }

  control(code: number): void {
    switch (code) {
      case 8:
        if (this.column > 0 && !this.full) this.column--;
        this.full = false;
        break;
      case 9: this.tab(1); break;
      case 10: case 11: case 12: this.index(); break;
      case 13: this.column = 0; this.full = false; break;
      case 14: this.set = 1; break;
      case 15: this.set = 0; break;
      case 24: case 26: this.state = this.ground; break;
      case 27: this.state = this.escape; this.marks = ""; break;
    }
  }

  escape(ch: string, code: number): void {
    if (code < 32) return this.control(code);
    this.state = this.ground;
    if (this.marks) {
      if (this.marks === "(" || this.marks === ")") this.sets[this.marks === "(" ? 0 : 1] = ch === "0";
      else if (this.marks === "#" && ch === "8") {
        this.lines = this.lines.map(() => ({ text: Array(this.columns).fill("E"), pens: Array(this.columns).fill(plain) }));
        this.changed();
      }
      return;
    }
    if (code < 48) {
      this.marks = ch;
      this.state = this.escape;
      return;
    }
    switch (ch) {
      case "[": this.state = this.sequence; this.values = ""; this.marks = ""; break;
      case "]": case "P": case "X": case "^": case "_": this.state = this.string; this.length = 0; break;
      case "7": this.save(); break;
      case "8": this.restore(); break;
      case "D": this.index(); break;
      case "E": this.column = 0; this.index(); break;
      case "M": this.reverse(); break;
      case "H": this.stops()[this.column] = true; break;
      case "Z": this.reply("\x1b[?1;2c"); break;
      case "c": this.reset(); break;
    }
  }

  // string is for the owner of the terminal, such as a title. Nobody reads it.
  // One without an end would hide the rest of the output.
  string(_: string, code: number): void {
    if (code === 7 || code === 24 || code === 26 || ++this.length > 4096) this.state = this.ground;
    else if (code === 27) this.state = this.escape, this.marks = "";
  }

  sequence(ch: string, code: number): void {
    if (code < 32) return this.control(code);
    if (code >= 64) {
      this.state = this.ground;
      if (code < 127) this.command(ch, this.marks, this.values);
    } else if (code >= 48 && code < 60) {
      if (this.values.length < 256) this.values += ch;
    } else if (this.marks.length < 8) this.marks += ch;
  }

  // What characters do

  print(ch: string, code: number): void {
    if (joined.test(ch)) {
      const at = this.full ? this.column : this.column - 1;
      const line = this.lines[this.row];
      if (at >= 0 && line.text[at].length < 16) line.text[at] += ch;
      return this.changed(this.row, this.row);
    }
    if (this.sets[this.set] && code >= 95 && code < 127) ch = drawing[code - 95];
    const width = code >= 0x1100 && wide.test(ch) && this.columns > 1 ? 2 : 1;
    if (this.wraps && (this.full || this.column + width > this.columns)) {
      this.column = 0;
      this.index();
    }
    this.column = Math.min(this.column, this.columns - width);
    const line = this.lines[this.row];
    if (this.inserts) {
      line.text.splice(this.column, 0, ...Array(width).fill(" "));
      line.pens.splice(this.column, 0, ...Array(width).fill(this.pen));
      line.text.length = line.pens.length = this.columns;
    }
    line.text[this.column] = this.last = ch;
    line.pens[this.column] = this.pen;
    if (width === 2) {
      line.text[this.column + 1] = "";
      line.pens[this.column + 1] = this.pen;
    }
    this.column += width;
    this.full = this.column >= this.columns;
    if (this.full) this.column = this.columns - 1;
    this.changed(this.row, this.row);
  }

  index() {
    this.full = false;
    if (this.row === this.bottom) this.scroll(1);
    else if (this.row < this.rows - 1) this.row++;
  }

  reverse() {
    this.full = false;
    if (this.row === this.top) this.scroll(-1);
    else if (this.row > 0) this.row--;
  }

  // scroll moves the lines of the region up, or down for a negative number.
  scroll(n: number, top = this.top) {
    const height = this.bottom - top + 1;
    for (let i = Math.min(Math.abs(n), height); i > 0; i--) {
      const empty = blank(this.columns, this.erased());
      if (n > 0) {
        const [line] = this.lines.splice(top, 1);
        if (top === 0 && !this.other) this.leave(line);
        this.lines.splice(this.bottom, 0, empty);
      } else {
        this.lines.splice(this.bottom, 1);
        this.lines.splice(top, 0, empty);
      }
    }
    this.changed(top, this.bottom);
  }

  stops() {
    this.tabs ||= Array.from({ length: 512 }, (_, i) => i % 8 === 0);
    return this.tabs;
  }

  tab(n: number) {
    const stops = this.stops();
    const step = Math.sign(n);
    for (let i = Math.min(Math.abs(n), this.columns); i > 0; i--) {
      do this.column += step; while (this.column > 0 && this.column < this.columns - 1 && !stops[this.column]);
      this.column = Math.max(0, Math.min(this.column, this.columns - 1));
    }
    this.full = false;
  }

  save() {
    const { row, column, pen, set, origin, full } = this;
    this.saved = { row, column, pen, set, origin, full, sets: [...this.sets] };
  }

  restore() {
    Object.assign(this, this.saved || { row: 0, column: 0, pen: plain, set: 0, origin: false, full: false, sets: [false, false] });
    this.sets = [...this.sets];
    this.row = Math.min(this.row, this.rows - 1);
    this.column = Math.min(this.column, this.columns - 1);
  }

  // The color of the background stays where something was erased.
  erased(): Pen { return this.pen.bg === -1 ? plain : { fg: -1, bg: this.pen.bg }; }

  move(row: number, column: number) {
    const [top, bottom] = this.origin ? [this.top, this.bottom] : [0, this.rows - 1];
    this.row = Math.max(top, Math.min(row, bottom));
    this.column = Math.max(0, Math.min(column, this.columns - 1));
    this.full = false;
  }

  erase(row: number, from: number, to: number) {
    const line = this.lines[row];
    const pen = this.erased();
    for (let i = from; i < to; i++) {
      line.text[i] = " ";
      line.pens[i] = pen;
    }
    this.changed(row, row);
  }

  command(ch: string, marks: string, values: string): void {
    const list = values.split(";").map((v) => Math.min(parseInt(v, 10) || 0, 9999));
    const n = Math.max(1, list[0]);
    const { row, column } = this;
    const line = this.lines[row];
    if (marks === "?" && (ch === "h" || ch === "l")) return list.forEach((mode) => this.mode(mode, ch === "h"));
    if (marks === ">" && ch === "c") return this.reply("\x1b[>0;0;0c");
    if (marks === "!" && ch === "p") {
      this.wraps = this.visible = true;
      this.inserts = this.origin = this.arrows = false;
      this.top = 0;
      this.bottom = this.rows - 1;
      this.pen = plain;
      return;
    }
    if (marks && !(marks === "?" && (ch === "J" || ch === "K"))) return;
    switch (ch) {
      case "A": this.up(n); break;
      case "B": case "e": this.down(n); break;
      case "C": case "a": this.move2(row, column + n); break;
      case "D": this.move2(row, column - n); break;
      case "E": this.down(n); this.column = 0; break;
      case "F": this.up(n); this.column = 0; break;
      case "G": case "`": this.move2(row, n - 1); break;
      case "d": this.move((this.origin ? this.top : 0) + n - 1, column); break;
      case "H": case "f": this.move((this.origin ? this.top : 0) + n - 1, Math.max(1, list[1] || 1) - 1); break;
      case "I": this.tab(n); break;
      case "Z": this.tab(-n); break;
      case "J":
        if (list[0] === 3) {
          this.history = [];
          this.cleared = true;
          break;
        }
        if (list[0] !== 1) this.erase(row, list[0] ? 0 : column, this.columns);
        else this.erase(row, 0, column + 1);
        for (let i = 0; i < this.rows; i++) if (list[0] === 2 || (list[0] ? i < row : i > row)) this.erase(i, 0, this.columns);
        this.full = false;
        break;
      case "K":
        this.erase(row, list[0] ? 0 : column, list[0] === 1 ? column + 1 : this.columns);
        this.full = false;
        break;
      case "L": case "M":
        if (row >= this.top && row <= this.bottom) {
          const lines = this.lines;
          for (let i = Math.min(n, this.bottom - row + 1); i > 0; i--) {
            lines.splice(ch === "L" ? this.bottom : row, 1);
            lines.splice(ch === "L" ? row : this.bottom, 0, blank(this.columns, this.erased()));
          }
          this.column = 0;
          this.full = false;
          this.changed(row, this.bottom);
        }
        break;
      case "@": case "P": {
        const count = Math.min(n, this.columns - column);
        const pen = this.erased();
        const [cut, put] = ch === "P" ? [column, this.columns - count] : [this.columns - count, column];
        line.text.splice(cut, count);
        line.pens.splice(cut, count);
        line.text.splice(put, 0, ...Array(count).fill(" "));
        line.pens.splice(put, 0, ...Array(count).fill(pen));
        this.full = false;
        this.changed(row, row);
        break;
      }
      case "X": this.erase(row, column, Math.min(column + n, this.columns)); this.full = false; break;
      case "S": this.scroll(n); break;
      case "T": this.scroll(-n); break;
      case "b": for (let i = Math.min(n, this.columns * this.rows); i > 0 && this.last; i--) this.print(this.last, this.last.codePointAt(0)!); break;
      case "g":
        if (list[0] === 3) this.stops().fill(false);
        else if (list[0] === 0) this.stops()[column] = false;
        break;
      case "h": case "l": if (list.includes(4)) this.inserts = ch === "h"; break;
      case "m": this.style(values); break;
      case "n":
        if (list[0] === 5) this.reply("\x1b[0n");
        else if (list[0] === 6) this.reply(`\x1b[${row + 1 - (this.origin ? this.top : 0)};${column + 1}R`);
        break;
      case "c": if (!list[0]) this.reply("\x1b[?1;2c"); break;
      case "r": {
        const bottom = Math.min(list[1] || this.rows, this.rows) - 1;
        if (n - 1 < bottom) {
          this.top = n - 1;
          this.bottom = bottom;
          this.move(this.origin ? this.top : 0, 0);
        }
        break;
      }
      case "s": this.save(); break;
      case "u": this.restore(); break;
    }
  }

  move2(row: number, column: number) {
    this.row = row;
    this.column = Math.max(0, Math.min(column, this.columns - 1));
    this.full = false;
  }

  // The cursor stops at the end of the region, if it was inside.
  up(n: number) { this.move2(Math.max(this.row - n, this.row >= this.top ? this.top : 0), this.column); }
  down(n: number) { this.move2(Math.min(this.row + n, this.row <= this.bottom ? this.bottom : this.rows - 1), this.column); }

  mode(mode: number, on: boolean) {
    switch (mode) {
      case 1: this.arrows = on; break;
      case 6: this.origin = on; this.move(on ? this.top : 0, 0); break;
      case 7: this.wraps = on; break;
      case 25: this.visible = on; break;
      case 47: case 1047: case 1049:
        if (on === !!this.other) break;
        if (on) {
          if (mode === 1049) this.save();
          this.other = { lines: this.lines, saved: this.saved };
          this.lines = Array.from({ length: this.rows }, () => blank(this.columns, plain));
        } else {
          this.lines = this.other!.lines;
          this.saved = this.other!.saved;
          this.other = null;
          if (mode === 1049) this.restore();
        }
        this.changed();
        break;
      case 2004: this.pastes = on; break;
    }
  }

  style(values: string) {
    const list = values.replace(/:/g, ";").split(";").map((v) => parseInt(v, 10) || 0);
    let pen: Pen = { ...this.pen };
    const color = (key: "fg" | "bg") => {
      if (list[0] === 5) {
        pen[key] = Math.min(list[1] || 0, 255);
        list.splice(0, 2);
      } else if (list[0] === 2) {
        const [r, g, b] = [1, 2, 3].map((i) => Math.min(list[i] || 0, 255));
        pen[key] = `rgb(${r},${g},${b})`;
        list.splice(0, 4);
      }
    };
    while (list.length) {
      const n = list.shift()!;
      if (n === 0) pen = { ...plain };
      else if (n === 1) pen.bold = true;
      else if (n === 2) pen.dim = true;
      else if (n === 3) pen.italic = true;
      else if (n === 4 || n === 21) pen.underline = true;
      else if (n === 7) pen.inverse = true;
      else if (n === 8) pen.hidden = true;
      else if (n === 9) pen.strike = true;
      else if (n === 22) pen.bold = pen.dim = false;
      else if (n === 23) pen.italic = false;
      else if (n === 24) pen.underline = false;
      else if (n === 27) pen.inverse = false;
      else if (n === 28) pen.hidden = false;
      else if (n === 29) pen.strike = false;
      else if (n >= 30 && n < 38) pen.fg = n - 30;
      else if (n === 38) color("fg");
      else if (n === 39) pen.fg = -1;
      else if (n >= 40 && n < 48) pen.bg = n - 40;
      else if (n === 48) color("bg");
      else if (n === 49) pen.bg = -1;
      else if (n >= 90 && n < 98) pen.fg = n - 82;
      else if (n >= 100 && n < 108) pen.bg = n - 92;
    }
    this.pen = pen;
  }

  // text is what one sees, for tests and for copying.
  text() { return this.lines.map((line) => line.text.join("").trimEnd()).join("\n").trimEnd(); }
}
