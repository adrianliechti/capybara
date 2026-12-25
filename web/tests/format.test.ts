import test from "node:test";
import assert from "node:assert/strict";
import { bytes, diskTitle, list, loss, several, span, volumeName, volumePrefix, volumeRoot } from "../src/format.ts";

test("sizes", () => {
  assert.deepEqual([0, 1023, 1024, 2 ** 20 * 9.94, 2 ** 20 * 48, 2 ** 30, 2 ** 30 * 99.9, 2 ** 40 * 1.5].map(bytes),
    ["0 bytes", "1023 bytes", "1 KiB", "9.9 MiB", "48 MiB", "1 GiB", "99.9 GiB", "1.5 TiB"]);
});

test("times", () => {
  assert.deepEqual([0, 0.5, 59, 60, 3600, 3700, 86400, 90000, 864000, 900000].map(span),
    ["0 s", "0 s", "59 s", "1 min", "1 h", "1 h 1 min", "1 day", "1 day 1 h", "10 days", "10 days"]);
});

test("words", () => {
  assert.equal(several(1, "crash", "crashes"), "1 crash");
  assert.equal(several(0, "guest"), "0 guests");
  assert.deepEqual([[], ["a"], ["a", "b"], ["a", "b", "c"]].map(list), ["", "a", "a and b", "a, b and c"]);
});

test("what a volume takes with it", () => {
  assert.equal(loss({ used: 0, shared: 0 }), "It is empty.");
  assert.match(loss({ used: 2048, shared: 0 }), /^Its 2 KiB/);
  assert.match(loss({ used: 2048, shared: 2048 }), /frees no space/);
  assert.match(loss({ used: 3072, shared: 1024 }), /^2 KiB .* other 1 KiB/);
});

test("names of thin volumes on mounted disks", () => {
  assert.equal(diskTitle(""), "/");
  assert.equal(volumeRoot(""), "");
  assert.equal(volumeName("db"), "db");
  assert.equal(volumePrefix("db"), "");
  for (const disk of ["archive", "by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305"]) {
    assert.equal(diskTitle(disk), "/mnt/" + disk);
    const prefix = `/mnt/${disk}/.volumes/`;
    assert.equal(volumeRoot(disk), prefix);
    assert.equal(volumePrefix(prefix + "data"), prefix);
    assert.equal(volumeName(prefix + "data"), "data");
  }
});
