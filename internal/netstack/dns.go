package netstack

// ParseIP accepts dotted decimal IPv4 unicast addresses.
func ParseIP(b []byte) IP {
	var addr IP
	var n, digits, dots int
	for _, c := range b {
		if c == '.' && digits != 0 && dots < 3 {
			addr = addr<<8 | IP(n)
			n, digits = 0, 0
			dots++
		} else if c >= '0' && c <= '9' && digits < 3 {
			n = n*10 + int(c-'0')
			digits++
			if n > 255 {
				return 0
			}
		} else {
			return 0
		}
	}
	addr = addr<<8 | IP(n)
	if dots != 3 || digits == 0 || !unicast(addr) {
		return 0
	}
	return addr
}

// DNSQuery writes one uncompressed A/IN question. It returns zero for an
// invalid name or insufficient buffer space.
func DNSQuery(dst, name []byte, id uint16) int {
	if len(name) > 0 && name[len(name)-1] == '.' {
		name = name[:len(name)-1]
	}
	if len(name) == 0 || len(name) > 253 || len(dst) < len(name)+18 {
		return 0
	}
	clear(dst[:12])
	put16(dst, id)
	dst[2], dst[5] = 1, 1 // recursion desired, one question
	at := 12
	dst[at] = 0
	for _, c := range name {
		if c == '.' {
			if dst[at] == 0 {
				return 0
			}
			at += int(dst[at]) + 1
			dst[at] = 0
			continue
		}
		if dst[at] >= 63 || !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return 0
		}
		dst[at]++
		dst[at+int(dst[at])] = c
	}
	if dst[at] == 0 {
		return 0
	}
	at += int(dst[at]) + 1
	dst[at] = 0
	put16(dst[at+1:], 1)
	put16(dst[at+3:], 1)
	return at + 5
}

// Expand one DNS name into a lowercase wire-format name. Follow only
// backward pointers with bounded depth and keep the original resume offset.
func dnsName(b []byte, off int, name *[255]byte) int {
	*name = [255]byte{}
	next, pos := 0, 0
	for steps := 0; steps < 144 && off < len(b); steps++ {
		n := int(b[off])
		off++
		if n == 0 {
			if next != 0 {
				return next
			}
			return off
		}
		if n&0xc0 == 0xc0 {
			if off >= len(b) {
				return 0
			}
			ptr := (n&63)<<8 | int(b[off])
			if ptr < 12 || ptr >= off-1 {
				return 0
			}
			if next == 0 {
				next = off + 1
			}
			off = ptr
			continue
		}
		if n > 63 || n > len(b)-off || pos+1+n >= len(name) {
			return 0
		}
		name[pos] = byte(n)
		pos++
		for _, c := range b[off : off+n] {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			name[pos] = c
			pos++
		}
		off += n
	}
	return 0
}

// DNSAnswer accepts only a response to our question and follows at most
// eight aliases. DNS over TCP and truncated UDP responses are unsupported.
func DNSAnswer(query, answer []byte) IP {
	if len(query) < 18 || len(answer) < 12 || u16(query) != u16(answer) || u16(answer[2:])&0xfa0f != 0x8000 || u16(answer[4:]) != 1 {
		return 0
	}
	var want, got [255]byte
	if dnsName(query, 12, &want) == 0 {
		return 0
	}
	off := dnsName(answer, 12, &got)
	if off == 0 || off+4 > len(answer) || got != want || u32(answer[off:]) != 0x00010001 {
		return 0
	}
	count := int(u16(answer[6:]))
	aliases := 0
	for off += 4; count > 0; count-- {
		off = dnsName(answer, off, &got)
		if off == 0 || off+10 > len(answer) {
			return 0
		}
		kind, class, n := u16(answer[off:]), u16(answer[off+2:]), int(u16(answer[off+8:]))
		off += 10
		if n > len(answer)-off {
			return 0
		}
		if got == want && class == 1 {
			if kind == 1 && n == 4 {
				ip := IP(u32(answer[off:]))
				if unicast(ip) {
					return ip
				}
			}
			if kind == 5 {
				aliases++
				if aliases > 8 || dnsName(answer, off, &want) != off+n {
					return 0
				}
			}
		}
		off += n
	}
	return 0
}
