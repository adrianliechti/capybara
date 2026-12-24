package fs

import (
	"math/rand/v2"
	"testing"
)

func TestRecordLocks(t *testing.T) {
	var locks FileLocks
	write := RecordLock{File: 4, Owner: 7, Start: 1, End: 100, Write: true}
	want(t, locks.Change(write, false), OK)
	read := RecordLock{File: 4, Owner: 7, Start: 10, End: 20}
	want(t, locks.Change(read, false), OK)
	other := read
	other.Owner = -1
	want(t, locks.Change(other, false), OK)
	want(t, locks.Change(write, false), Busy)
	other.Start--
	want(t, locks.Change(other, false), Busy)
	other.File++
	want(t, locks.Change(other, false), OK)
	locks.Release(4, -1)
	want(t, locks.Change(write, false), OK)
	want(t, locks.Change(read, true), OK)
	other.File--
	other.Start++
	want(t, locks.Change(other, false), OK)
	other.End++
	want(t, locks.Change(other, false), Busy)
	locks.Release(4, 7)
	want(t, locks.Change(other, false), OK)
	if old, ok := locks.Conflict(write); !ok || old != other {
		t.Fatal(old, ok)
	}
}

func TestFullLockTable(t *testing.T) {
	var locks FileLocks
	n := len(locks.tables[0].entries)
	r := RecordLock{Owner: 1, Start: 1, End: 5, Write: true}
	for i := range n {
		r.File = i
		want(t, locks.Change(r, false), OK)
	}
	middle := r
	middle.Start, middle.End = 2, 3
	want(t, locks.Change(middle, true), Full)
	middle.Owner++
	if old, ok := locks.Conflict(middle); !ok || old != r {
		t.Fatal("partial unlock on full table", old, ok)
	}
	r.Start = 5
	r.End = 7
	want(t, locks.Change(r, false), OK)
	middle.Owner--
	locks.Release(0, 1)
	want(t, locks.Change(middle, true), OK)
}

func TestLockChanges(t *testing.T) {
	// Compare the interval implementation with a lock on each byte.
	var locks FileLocks
	var held [5][32]byte
	rng := rand.New(rand.NewPCG(13, 90))
	for i := range 5000 {
		pid, start := rng.IntN(len(held)), rng.IntN(len(held[0]))
		end := start + 1 + rng.IntN(len(held[0])-start)
		mode := byte(rng.IntN(3))
		r := RecordLock{Owner: pid, File: 1, Start: uint64(start), End: uint64(end), Write: mode == 2}
		conflict := false
		for id := range held {
			if id != pid {
				for _, b := range held[id][start:end] {
					conflict = conflict || b == 2 || b == 1 && r.Write
				}
			}
		}
		if _, blocked := locks.Conflict(r); blocked != conflict {
			t.Fatal(i, r, "conflict", blocked)
		}
		if mode != 0 && conflict {
			want(t, locks.Change(r, false), Busy)
		} else {
			want(t, locks.Change(r, mode == 0), OK)
			for b := start; b < end; b++ {
				held[pid][b] = mode
			}
		}
	}
}
