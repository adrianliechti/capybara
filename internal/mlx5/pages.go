package mlx5

// A firmware loan is a list of individual 4 KiB pages. The function can
// return any subset in any order. Keep whole blocks pinned, and reuse
// only pages whose addresses have been explicitly acknowledged.
const (
	pagesPerBlock = blockSize / page
	maxPages      = 32768
	MaxBlocks     = 1 + maxPages/pagesPerBlock // includes the queue area
)

type pageBlock struct {
	base  uint64
	lent  [pagesPerBlock / 64]uint64
	count int
}

type loans struct {
	Function uint16
	Pages    uint32
	blocks   [maxPages / pagesPerBlock]pageBlock
}

func (d *Device) provision(stage uint16) string {
	info, why := d.execute(d.request(queryPages, stage, 16), 16)
	if why != "" {
		return why
	}
	fn := get16(info[10:])
	if info[8]&0x80 != 0 || stage != 1 && fn != d.Function {
		return "unexpected firmware function"
	}
	d.Function = fn
	return d.give(get32(info[12:]))
}

func (d *Device) give(count uint32) string {
	if count > maxPages-d.Pages {
		return "too many firmware pages"
	}
	for i := 0; count > 0; i++ {
		b := &d.blocks[i]
		if b.count == pagesPerBlock {
			continue
		}
		if b.base == 0 {
			base, block := d.bus.Block()
			if base == 0 || base&(blockSize-1) != 0 || len(block) != blockSize {
				return "no firmware memory"
			}
			b.base = base
		}
		n := min(int(count), pagesPerBlock-b.count)
		in := d.request(managePages, 1, 16+8*n)
		put16(in[10:], d.Function)
		put32(in[12:], uint32(n))
		mask := b.lent
		for j, pos := 0, 0; pos < n; j++ {
			bit := uint64(1) << (uint(j) % 64)
			if mask[j/64]&bit != 0 {
				continue
			}
			mask[j/64] |= bit
			put64(in[16+8*pos:], b.base+uint64(j*page))
			pos++
		}
		if _, why := d.execute(in, 16); why != "" {
			return why
		}
		b.lent = mask
		b.count += n
		d.Pages += uint32(n)
		count -= uint32(n)
	}
	return ""
}

func (d *Device) returned(addr uint64) bool {
	if addr&(page-1) != 0 || addr == 0 {
		return false
	}
	for i := range d.blocks {
		b := &d.blocks[i]
		if b.base == 0 || addr-b.base >= blockSize {
			continue
		}
		pos := (addr - b.base) / page
		word, bit := &b.lent[pos/64], uint64(1)<<(pos%64)
		if *word&bit == 0 {
			return false
		}
		*word &^= bit
		b.count--
		d.Pages--
		return true
	}
	return false
}

func (d *Device) reclaim(count uint32) string {
	if count > d.Pages {
		return "too many pages returned"
	}
	for count > 0 {
		ask := min(count, pagesPerBlock)
		in := d.request(managePages, 2, 16)
		put16(in[10:], d.Function)
		put32(in[12:], ask)
		out, msg := d.execute(in, 16+8*int(ask))
		if msg != "" {
			return msg
		}
		got := get32(out[8:])
		if got > ask || got == 0 {
			return "unexpected firmware page count"
		}
		for i := 0; i < int(got); i++ {
			p := out[16+8*i:]
			if !d.returned(uint64(get32(p))<<32 | uint64(get32(p[4:]))) {
				return "unexpected firmware page address"
			}
		}
		count -= got
	}
	return ""
}

// Only service this function's requests. Never let a malformed event
// allocate arbitrary amounts of DMA memory or retain a stale loan.
func (d *Device) pageRequest(event []byte) string {
	if get32(event[32:]) != uint32(d.Function) {
		return "unexpected page requester"
	}
	delta := int32(get32(event[36:]))
	if delta < 0 {
		return d.reclaim(uint32(-delta))
	}
	msg := d.give(uint32(delta))
	if msg != "" && !d.stalled {
		in := d.request(managePages, 0, 16)
		put16(in[10:], d.Function)
		d.execute(in, 16)
	}
	return msg
}

func (d *Device) pollEvents() {
	for range events {
		at := eqBase + int(d.lastEvent&(events-1))*64
		entry := d.mem[at : at+64]
		if d.bus.Observe(&entry[60])&1 != d.lastEvent>>logEvents&1 {
			return
		}
		d.bus.Barrier()
		if entry[1] == 11 {
			if msg := d.pageRequest(entry); msg != "" {
				d.fail(msg, get32(entry[36:]))
				return
			}
		}
		d.lastEvent++
		// Advance without arming an interrupt.
		d.bus.Barrier()
		d.bus.Write(d.uar*page+0x48, d.eq<<24|d.lastEvent&0xffffff)
	}
}
