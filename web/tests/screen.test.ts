import test from "node:test";
import assert from "node:assert/strict";
import { Screen } from "../src/screen.ts";

type Tested = Screen & { said?: string };

function screen(columns: number, rows: number, ...texts: string[]) {
  const s: Tested = new Screen(columns, rows, (text) => { s.said = (s.said || "") + text; });
  texts.forEach((text) => s.write(text));
  return s;
}

const shows = (s: Screen, ...lines: string[]) => assert.deepEqual(s.text().split("\n"), lines);
const at = (s: Screen, row: number, column: number) => assert.deepEqual([s.row, s.column], [row, column]);

test("lines, history and the end of a line", () => {
  const s = screen(5, 3, "one\r\ntwo\r\nthree");
  at(s, 2, 4); // the last column, until there is another character
  shows(s, "one", "two", "three");
  s.write("\r\n4");
  shows(s, "two", "three", "4");
  assert.equal(s.history[0].text.join(""), "one  ");
  s.write("\x1b[H\x1b[J" + "abcdefg");
  shows(s, "abcde", "fg");
  s.write("\x1b[?7l\x1b[3;1H1234567");
  shows(s, "abcde", "fg", "12347");
});

test("backspace, tabs and carriage return", () => {
  shows(screen(20, 2, "ab\b \bc\tx\rz"), "zc      x");
  const s = screen(20, 1, "\x1b[3g\x1b[1;4H\x1bH\r\tx");
  shows(s, "   x");
});

test("the cursor stays on the screen", () => {
  const s = screen(10, 4, "\x1b[99;99H");
  at(s, 3, 9);
  s.write("\x1b[99A\x1b[99D");
  at(s, 0, 0);
  s.write("\x1b[2B\x1b[3C");
  at(s, 2, 3);
  s.write("\x1b[6n\x1b[c");
  assert.equal(s.said, "\x1b[3;4R\x1b[?1;2c");
  s.write("\x1b7\x1b[H\x1b8");
  at(s, 2, 3);
  s.write("\x1b[2G\x1b[4d");
  at(s, 3, 1);
});

test("erase, insert and delete", () => {
  const full = "\x1b[Habcde\r\nfghij\r\nklmno";
  shows(screen(5, 3, full, "\x1b[2;3H\x1b[K"), "abcde", "fg", "klmno");
  shows(screen(5, 3, full, "\x1b[2;3H\x1b[1K"), "abcde", "   ij", "klmno");
  shows(screen(5, 3, full, "\x1b[2;3H\x1b[J"), "abcde", "fg");
  shows(screen(5, 3, full, "\x1b[2;3H\x1b[1J"), "", "   ij", "klmno");
  shows(screen(5, 3, full, "\x1b[2;2H\x1b[2@"), "abcde", "f  gh", "klmno");
  shows(screen(5, 3, full, "\x1b[2;2H\x1b[2P"), "abcde", "fij", "klmno");
  shows(screen(5, 3, full, "\x1b[2;2H\x1b[2X"), "abcde", "f  ij", "klmno");
  shows(screen(5, 3, full, "\x1b[2;2H\x1b[L"), "abcde", "", "fghij");
  shows(screen(5, 3, full, "\x1b[2;2H\x1b[M"), "abcde", "klmno");
  shows(screen(5, 3, full, "\x1b[4h\x1b[1;2HX"), "aXbcd", "fghij", "klmno");
  shows(screen(5, 3, "a\x1b[3b"), "aaaa");
});

test("a region that scrolls, as vi uses it", () => {
  const s = screen(3, 5, "1\r\n2\r\n3\r\n4\r\n5\x1b[2;4r");
  at(s, 0, 0);
  s.write("\x1b[4;1H\nx");
  shows(s, "1", "3", "4", "x", "5");
  s.write("\x1b[2;1H\x1bMy");
  shows(s, "1", "y", "3", "4", "5");
  assert.equal(s.history.length, 0);
  s.write("\x1b[S");
  shows(s, "1", "3", "4", "", "5");
  s.write("\x1b[T");
  shows(s, "1", "", "3", "4", "5");
});

test("the second screen brings the first one back", () => {
  const s = screen(10, 3, "prompt$ ", "\x1b[?1049h\x1b[2J\x1b[Hediting\r\n\r\n\r\n\r\n");
  shows(s, "");
  assert.equal(s.history.length, 0);
  s.write("\x1b[?1049l");
  shows(s, "prompt$");
  at(s, 0, 8);
});

test("colors", () => {
  const s = screen(40, 1, "\x1b[1;31;44mA\x1b[38;5;200;48;2;1;2;999mB\x1b[0;7mC\x1b[91mD\x1b[mE\x1b[38;5mF");
  const pens = s.lines[0].pens;
  assert.deepEqual(pens[0], { fg: 1, bg: 4, bold: true });
  assert.deepEqual(pens[1], { fg: 200, bg: "rgb(1,2,255)", bold: true });
  assert.deepEqual(pens[2], { fg: -1, bg: -1, inverse: true });
  assert.equal(pens[3].fg, 9);
  assert.deepEqual(pens[4], { fg: -1, bg: -1 });
  assert.equal(s.text(), "ABCDEF");
});

test("characters of two columns, joined ones, and line drawing", () => {
  const s = screen(6, 2, "a漢e\u0301x");
  assert.deepEqual(s.lines[0].text, ["a", "漢", "", "e\u0301", "x", " "]);
  shows(screen(3, 2, "ab漢"), "ab", "漢");
  shows(screen(5, 1, "\x1b(0lqk\x1b(Bq"), "┌─┐q");
});

test("what is not for the screen does not get there", () => {
  const s = screen(20, 2, "a\x1b]0;title\x07b\x1b]52;c;QUJD\x1b\\c\x1bPq#0\x1b\\d\x1b[?2004h\x1b[>4;1me\x1b[=5uf\x1b(Bg\x1b[1;2");
  shows(s, "abcdefg");
  assert.ok(s.pastes);
  assert.equal(s.said, undefined);
  // The sequence goes on in the next piece.
  s.write("HX");
  shows(s, "aXcdefg");
  // No answer has something that the output chose.
  s.write("\x1b[5n\x1b[21t\x1b]11;?\x07\x1bP$qm\x1b\\\x1b[>c");
  assert.equal(s.said, "\x1b[0n\x1b[>0;0;0c");
});

test("another size", () => {
  const s = screen(10, 4, "1\r\n2\r\n3\r\n4 is long");
  s.resize(5, 2);
  shows(s, "3", "4 is");
  at(s, 1, 4);
  assert.equal(s.history.length, 2);
  s.resize(12, 5);
  shows(s, "3", "4 is");
  const t = screen(10, 4, "1\r\n");
  t.resize(10, 2);
  shows(t, "1");
  at(t, 1, 0);
  // Also while vi has the second screen.
  const u = screen(10, 4, "1\r\n2\r\n3$ ", "\x1b[?1049hvi");
  u.resize(10, 2);
  u.write("\x1b[?1049l");
  shows(u, "2", "3$");
  at(u, 1, 3);
});

test("any bytes at all", () => {
  let seed = 7;
  const random = (n: number) => (seed = (seed * 48271) % 2147483647) % n;
  const parts = ["\x1b[", "\x1b", "\x1b]", "\x07", ";", "?", "9999", "1", "\n", "\r", "\t", "漢", "\u0301", "x", "\b", "\x9b", "\x1b[?1049h", "\x1b[?1049l"];
  const s = new Screen(30, 10);
  for (let i = 0; i < 100000; i++) {
    s.write(random(3) ? parts[random(parts.length)] : String.fromCharCode(32 + random(95)));
    if (i % 1000 === 0) s.resize(20 + random(40), 5 + random(20));
    if (i % 50 === 0) {
      assert.equal(s.lines.length, s.rows);
      for (const line of s.lines) assert.ok(line.text.length === s.columns && line.pens.length === s.columns);
      assert.ok(s.row >= 0 && s.row < s.rows && s.column >= 0 && s.column < s.columns);
    }
  }
});
