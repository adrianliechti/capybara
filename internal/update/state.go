package update

import "github.com/adrianliechti/capybara/internal/block"

// State is what the deciding sector says. It is the file autoboot.txt, in which
// the firmware of a Raspberry Pi finds the partition to start from, and the
// other one for a start that the kernel has asked for with the flag tryboot.
// The first line is for Capybara and for the loader of a PC, in
// kernel/amd64/choose.c. It has each letter at a fixed place.
type State struct {
	Start int // the slot that starts
	Once  int // the one that the loader of a PC starts instead, only once
	Trial int // the one that has been started or will be, and is not kept yet
	// The version that was taken back last, and why.
	Failed, Reason Text
}

const (
	firstLine = "# Capybara starts A, once B, tries B.\n"
	startAt   = 18
	onceAt    = 26
	trialAt   = 35
	failed    = "# Taken back: "
	reason    = "# Because: "
)

// Text is one short line. The firmware reads no longer ones.
type Text struct {
	data [80]byte
	n    int
}

func (t *Text) Bytes() []byte { return t.data[:t.n] }

// Add leaves out what does not fit, and what is not on one line.
func (t *Text) Add(b []byte) {
	for _, ch := range b {
		if ch == '\n' {
			break
		}
		if t.n < len(t.data) && ch >= 32 && ch < 127 {
			t.data[t.n] = ch
			t.n++
		}
	}
}

func (t *Text) AddText(s string) {
	for i := range len(s) {
		if t.n < len(t.data) {
			t.data[t.n] = s[i]
			t.n++
		}
	}
}

func letter(slot int) byte {
	if slot == 0 {
		return '-'
	}
	return 'A' + byte(slot-A)
}

func slotOf(ch byte) int {
	if ch == 'A' || ch == 'B' {
		return int(ch-'A') + A
	}
	return 0
}

// Encode fills the sector.
func (s *State) Encode(sector []byte) {
	n := 0
	text := func(t string) { n += copy(sector[n:block.SectorSize], t) }
	text(firstLine)
	sector[startAt], sector[onceAt], sector[trialAt] = letter(s.Start), letter(s.Once), letter(s.Trial)
	text("[all]\ntryboot_a_b=1\nboot_partition=")
	n += copy(sector[n:], []byte{'0' + byte(s.Start+1), '\n'})
	// Without a trial, a flag that nobody has set does no harm.
	tries := s.Trial
	if tries == 0 {
		tries = s.Start
	}
	text("[tryboot]\nboot_partition=")
	n += copy(sector[n:], []byte{'0' + byte(tries+1), '\n'})
	if s.Failed.n != 0 {
		text(failed)
		n += copy(sector[n:], s.Failed.Bytes())
		text("\n" + reason)
		n += copy(sector[n:], s.Reason.Bytes())
	}
	for ; n < block.SectorSize; n++ {
		sector[n] = '\n'
	}
}

// Decode returns false if the sector does not say which slot starts.
func (s *State) Decode(sector []byte) bool {
	*s = State{}
	for i := range len(firstLine) {
		if i != startAt && i != onceAt && i != trialAt && sector[i] != firstLine[i] {
			return false
		}
	}
	s.Start, s.Once, s.Trial = slotOf(sector[startAt]), slotOf(sector[onceAt]), slotOf(sector[trialAt])
	for at := len(firstLine); at < block.SectorSize; {
		end := at
		for end < block.SectorSize && sector[end] != '\n' {
			end++
		}
		line := sector[at:end]
		if len(line) > len(failed) && string(line[:len(failed)]) == failed {
			s.Failed.Add(line[len(failed):])
		} else if len(line) > len(reason) && string(line[:len(reason)]) == reason {
			s.Reason.Add(line[len(reason):])
		}
		at = end + 1
	}
	return s.Start != 0
}
