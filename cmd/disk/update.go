package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/update"
)

// repair puts a version of Capybara into the first slot of a card, which then
// starts from there. It is for one that does not start any more, in this
// computer. The card can be a device, whose size nobody has to know.
func repair(path, file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	const at, size = update.HeaderSector * block.SectorSize, update.HeadSectors * block.SectorSize
	var h update.Header
	if !h.Check(bytes.Clone(data)) {
		return fmt.Errorf("%s is no update, or it is damaged", file)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var sector, old [block.SectorSize]byte
	if _, err := f.ReadAt(sector[:], 0); err != nil {
		return err
	}
	if block.CardStart(sector[:]) != update.DataStart {
		return fmt.Errorf("%s has no place for two versions of Capybara", path)
	}
	// Do not put the kernel of a PC on the card of a Raspberry Pi.
	const slot = update.SlotStart * block.SectorSize
	for _, start := range []int64{slot, slot + update.SlotSectors*block.SectorSize} {
		var other update.Header
		if _, err := f.ReadAt(old[:], start+at); err != nil {
			return err
		}
		if other.Read(old[:]) && !bytes.Equal(other.Machine(), h.Machine()) {
			return fmt.Errorf("%s is for the kind of machine %q, and %s for %q", file, h.Machine(), path, other.Machine())
		}
	}
	// The start comes last, so a slot that is not complete does not start.
	if _, err := f.WriteAt(make([]byte, size), slot); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if _, err := f.WriteAt(data[size:], slot+size); err != nil {
		return err
	}
	if _, err := f.WriteAt(data[:size], slot); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	back := make([]byte, len(data))
	if _, err := f.ReadAt(back, slot); err != nil {
		return err
	}
	if !bytes.Equal(back, data) {
		return errors.New("the card returned other data than it got")
	}
	(&update.State{Start: update.A}).Encode(sector[:])
	if _, err := f.WriteAt(sector[:], update.StateSector*block.SectorSize); err != nil {
		return err
	}
	return f.Sync()
}
