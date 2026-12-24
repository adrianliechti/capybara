package fs

// Root returns the entry of the root directory that is in a slot, if there is
// one. Unlike Next, all of them together look at the table only once, and in
// no order. Usage tells how many slots there are.
func (v *Volume) Root(slot int) (Info, bool) {
	if n := v.node(slot); !n.named() || n.parent() != 0 {
		return Info{}, false
	}
	return v.info(slot), true
}

// Sum is the checksum of the contents of a file that Root returned.
func (v *Volume) Sum(slot int) uint32 { return v.node(slot).sum() }

// Alone counts for every volume the bytes that no other has. This is what
// Common tells about one of them, but looks at each chunk only once for all.
func (s *Store) Alone(bytes *[MaxVolumes]uint64) {
	clear(bytes[:])
	for c := uint32(1); int(c) <= s.chunks; c++ {
		if i := int(s.users[(c-1)*2+1]); s.count(c) == 1 && i < MaxVolumes {
			bytes[i] += ChunkSize
		}
	}
}
