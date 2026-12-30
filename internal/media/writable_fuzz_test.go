package media

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Start each mutation on a page actually accessed during mount or update.
// An entirely random LBA would almost always select unused disk space.
// Restore every sector touched by an accepted edit before the next trial.
func FuzzPlannedEdits(f *testing.F) {
	type device struct {
		disk    *powerCut
		part    block.Part
		offsets []int
	}
	path := []byte("probe")
	change := bytes.Repeat([]byte("positioned update"), 59)
	var disks []device
	v := new(Volume)
	for i, kind := range []string{"exFAT", "NTFS", "ext4", "APFS", "APFS-provenance"} {
		var img *image
		if kind == "APFS-provenance" {
			img = apProvenanceFixture(f, nil)
			kind = "APFS"
		} else {
			img = fixture(f, kind)
		}
		part := block.Part{System: kind, Sectors: img.Sectors()}
		*v = Volume{}
		if r := v.Mount(img, part, false); r != fs.OK {
			f.Fatal(r)
		}
		if _, r := v.HostIO(fs.HostCreate, path, 0, bytes.Repeat([]byte{0x51}, 4097), testTime); r != fs.OK {
			f.Fatal(r)
		}
		d := &requestLog{image: img}
		*v = Volume{}
		if r := v.Mount(d, part, false); r != fs.OK {
			f.Fatal(r)
		}
		if _, r := v.HostIO(fs.HostWrite, path, 4011, change, testTime); r != fs.OK {
			f.Fatal(r)
		}
		dev := device{part: part, disk: &powerCut{image: img, cut: 1 << 30, before: map[uint64][sector]byte{}}}
		seen := map[int]bool{}
		for _, op := range d.ops {
			for n := int(op.at * sector); n < int(op.at*sector)+op.n; n += pageSize {
				at := n &^ (pageSize - 1)
				if !seen[at] {
					dev.offsets = append(dev.offsets, at)
					seen[at] = true
				}
			}
		}
		disks = append(disks, dev)
		for _, n := range []int{0, len(dev.offsets) / 2, len(dev.offsets) - 1} {
			for _, at := range []uint16{0, 32, 256, 1024, pageSize - 1} {
				f.Add(byte(i), uint16(n), at, []byte{0xff, 0x7f, 0xff, 0xff})
			}
		}
	}
	// Expect new bytes even when a mutation leaves the medium unchanged.
	// Repeating the discovery pass's payload could mask a dropped write.
	for i := range change {
		change[i] ^= 0xff
	}
	f.Fuzz(func(t *testing.T, kind byte, which, at uint16, mutation []byte) {
		dev := disks[int(kind)%len(disks)]
		d := dev.disk
		base := dev.offsets[int(which)%len(dev.offsets)]
		page := d.data[base:][:pageSize]
		prior := [pageSize]byte(page)
		offset := int(at) % pageSize
		for i, b := range mutation[:min(len(mutation), pageSize-offset, 64)] {
			page[offset+i] ^= b
		}
		if dev.part.System == "APFS" && u64(prior[:]) == apCheck(prior[:]) {
			put64(page, apCheck(page))
		}
		*v = Volume{}
		r := v.Mount(d, dev.part, false)
		if d.steps != 0 {
			t.Fatal("mount issued writes")
		}
		if r == fs.OK {
			locked := v.ReadOnly()
			n, r := v.HostIO(fs.HostWrite, path, 4011, change, testTime)
			if locked && (r != fs.ReadOnly || d.steps != 0) || r != fs.OK && (d.steps != 0 || n != 0) {
				t.Fatalf("%s: %d writes after failed edit at %#x, %v", dev.part.System, d.steps, base+offset, r)
			}
			if r == fs.OK {
				if n != len(change) || d.steps == 0 {
					t.Fatalf("short or missing write: %d, %d", n, d.steps)
				}
				steps := d.steps
				*v = Volume{}
				if r := v.Mount(d, dev.part, false); r != fs.OK || d.steps != steps || v.ReadOnly() {
					t.Fatalf("%s: update at %#x could not be remounted writable: %v", dev.part.System, base+offset, r)
				}
				got := make([]byte, len(change))
				if n, r = v.HostIO(fs.HostRead, path, 4011, got, 0); r != fs.OK || n != len(got) || !bytes.Equal(got, change) {
					t.Fatalf("%s: successful update at %#x read back %d, %v", dev.part.System, base+offset, n, r)
				}
			}
		}
		d.restore()
		copy(page, prior[:])
	})
}
