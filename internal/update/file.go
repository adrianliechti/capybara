package update

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Only this file on the main filesystem is an update. Partial uploads and
// updates on removable media cannot select a boot slot.
const Package = "update/capybara.update"

type Operation uint8

const (
	Check Operation = iota + 1
	Install
	Switch
)

// A Job yields between disk transfers. This keeps SSH sessions and guests
// running even when a slow SD card takes several minutes to update.
// There can be only one job on a disk at a time.
type Job struct {
	Op       Operation
	Header   Header
	disk     *Disk
	source   *fs.Volume
	file     fs.File
	verified bool
	at       uint64
	sum      uint32
}

func (j *Job) Start(d *Disk, v *fs.Volume, op Operation) string {
	if j.Op != 0 {
		return "another update is in progress"
	}
	if op != Switch && op != Check && op != Install {
		return "unknown update operation"
	}
	if op == Switch {
		switch {
		case d.Other().Size == 0:
			return "there is no other version"
		case d.Tried():
			return "the version that runs is still on trial. It gives way with the next reboot"
		}
		*j = Job{Op: op, Header: *d.Other(), disk: d}
		return ""
	}
	*j = Job{}
	switch err := v.Pin([]byte(Package), &j.file); err {
	case fs.NotFound:
		return "no update at /" + Package
	case fs.OK:
	default:
		return err.String()
	}
	if j.file.Size <= HeadSectors*block.SectorSize || j.file.Size%block.SectorSize != 0 {
		v.Unpin(&j.file)
		return "this is no update, or it is incomplete"
	}
	j.Op, j.source, j.disk = op, v, d
	return ""
}

// Cancel also releases a pinned file if the caller disappears.
func (j *Job) Cancel() {
	if j.source != nil {
		j.source.Unpin(&j.file)
	}
	if j.disk != nil {
		j.disk.next = Header{}
	}
	j.Op, j.disk, j.source = 0, nil, nil
}

// Step returns true if the caller must come back for another part. When
// it returns false, Header describes the result or problem explains a failure.
func (j *Job) Step() (more bool, problem string) {
	switch {
	case j.Op == 0:
		return false, "no update in progress"
	case j.source != nil:
		more, problem = j.readFile()
	default:
		more, problem = j.readSlot()
	}
	if !more {
		j.Cancel()
	}
	return more, problem
}

const damaged = "the checksum is wrong, the version is damaged"

// Check the whole file before clearing even the first sector of the fallback.
// The second pass copies the verified version to the other slot.
func (j *Job) readFile() (bool, string) {
	d, v, h := j.disk, j.source, &j.Header
	n, err := v.ReadAt(&j.file, j.at, d.buffer)
	if err != fs.OK || n == 0 {
		return false, "cannot read /" + Package
	}
	const header = HeaderSector * block.SectorSize
	if j.at == 0 && !j.verified {
		switch {
		case !h.Read(d.buffer[header:][:block.SectorSize]):
			return false, "this is no update, or it is damaged"
		case string(h.Machine()) != d.machine:
			return false, "this update is for another kind of machine"
		case h.Size != j.file.Size:
			return false, "the update size does not match its header"
		}
	}
	if !j.verified {
		j.sum = h.add(j.sum, j.at, d.buffer[:n])
		j.at += uint64(n)
		if j.at < h.Size {
			return true, ""
		}
		switch {
		case j.sum != h.Sum:
			return false, damaged
		case j.Op == Check:
			return false, ""
		case v.ReadOnly():
			return false, "the filesystem with the update is read-only"
		}
		if problem := d.begin(*h); problem != "" {
			return false, problem
		}
		j.verified, j.at, j.sum = true, 0, 0
		return true, ""
	}
	if problem := d.Write(j.at, d.buffer[:n]); problem != "" {
		return false, problem
	}
	j.at += uint64(n)
	if j.at < h.Size {
		return true, ""
	}
	if problem := d.flushImage(); problem != "" {
		return false, problem
	}
	// Consume the request before arming the trial. A failed boot must
	// never reinstall the same package on every subsequent restart.
	v.Unpin(&j.file)
	j.source, j.at = nil, 0
	if err := v.Remove([]byte(Package)); err != fs.OK {
		return false, "cannot remove /" + Package
	}
	return true, ""
}

// Read back the inactive slot. During installation its first sectors are
// still in memory, so a partial image cannot appear bootable on disk.
func (j *Job) readSlot() (bool, string) {
	d, h := j.disk, &j.Header
	slot := other(d.Running)
	part := d.buffer[:min(uint64(len(d.buffer)), h.Size-j.at)]
	if j.Op == Install && j.at < uint64(len(d.head)) {
		part = part[:copy(part, d.head[j.at:])]
	} else if !d.dev.Read(start(slot)+j.at/block.SectorSize, part) {
		return false, ioError
	}
	j.sum = h.add(j.sum, j.at, part)
	j.at += uint64(len(part))
	switch {
	case j.at < h.Size:
		return true, ""
	case j.sum != h.Sum:
		return false, damaged
	case j.Op == Switch:
		return false, d.try(slot)
	}
	return false, d.publish(*h)
}
