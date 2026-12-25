package media

// The htree uses a 31-bit major hash. The low bit of a separator is
// reserved for a continuation of the previous bucket. Old mkfs versions
// used either signed or unsigned filename bytes, recorded in s_flags.
func (x *ext4) hashByte(c byte) uint32 {
	if x.unsigned {
		return uint32(c)
	}
	return uint32(int8(c))
}

func (x *ext4) dirHash(version byte, name []byte) uint32 {
	state := x.hashSeed
	if state == [4]uint32{} {
		state = [4]uint32{0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476}
	}
	var hash uint32
	if version == 0 {
		a, b := uint32(0x12a3fe2d), uint32(0x37abe8f9)
		for _, c := range name {
			a, b = b+(a^(x.hashByte(c)*7152373)), a
			if a>>31 != 0 {
				a -= 0x7fffffff
			}
		}
		hash = a << 1
	} else {
		width := 8
		if version == 2 {
			width = 4
		}
		for len(name) != 0 {
			// The length at the beginning of each chunk is the padding
			// byte, even for a partial word at the very end.
			var words [8]uint32
			pad := uint32(len(name)) * 0x01010101
			for i := range width {
				w := pad
				for j := 0; j < 4 && len(name) > 0; j++ {
					w = w<<8 + x.hashByte(name[0])
					name = name[1:]
				}
				words[i] = w
			}
			if version == 1 {
				extHalfMD4(&state, &words)
				hash = state[1]
			} else {
				a, b := state[0], state[1]
				var sum uint32
				for range 16 {
					sum += 0x9e3779b9
					a += (b<<4 + words[0]) ^ (b + sum) ^ (b>>5 + words[1])
					b += (a<<4 + words[2]) ^ (a + sum) ^ (a>>5 + words[3])
				}
				state[0] += a
				state[1] += b
				hash = state[0]
			}
		}
	}
	return min(hash&^1, 0xfffffffc)
}

// ext4's half-MD4 filename hash consumes eight packed words at
// a time. The word order and rotation count differ in each round.
func extHalfMD4(state *[4]uint32, input *[8]uint32) {
	order := [3][8]byte{
		{0, 1, 2, 3, 4, 5, 6, 7},
		{1, 3, 5, 7, 0, 2, 4, 6},
		{3, 7, 2, 6, 1, 5, 0, 4},
	}
	rotate := [3][4]byte{{3, 7, 11, 19}, {3, 5, 9, 13}, {3, 9, 11, 15}}
	a, b, c, d := state[0], state[1], state[2], state[3]
	for round, indices := range order {
		for i, j := range indices {
			w := a + input[j]
			switch round {
			case 0:
				w += (b & c) | (^b & d)
			case 1:
				w += ((b & c) | (c & d) | (b & d)) + 0x5a827999
			case 2:
				w += (b ^ c ^ d) + 0x6ed9eba1
			}
			n := rotate[round][i%4]
			a, b, c, d = d, w<<n|w>>(32-n), b, c
		}
	}
	state[0] += a
	state[1] += b
	state[2] += c
	state[3] += d
}
