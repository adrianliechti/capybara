//go:build baremetal

package main

// GICv3, single security state, affinity routing. The distributor owns
// SPIs, each redistributor the 32 private interrupts. EL2 presents the
// highest priority signal through a hardware list register. The trapped
// ICC_* accesses below acknowledge the real INTID and complete it.
const (
	maxIRQs         = 1024
	firstSpecialIRQ = 1020
	spurious        = 1023
)

type irqBank struct {
	group, enabled, latched, active, edge, level uint32
	priority                                     [32]uint8
}

func (b *irqBank) pending() uint32 { return b.latched | b.level&^b.edge }

func (b *irqBank) line(mask uint32, high bool) {
	if high {
		b.latched |= mask & b.edge &^ b.level
		b.level |= mask
	} else {
		b.level &^= mask
	}
}

type vgicCPU struct {
	private          irqBank
	awake            bool
	pmr, ctl, groups uint8
	binary           [2]uint8
	active           [2]uint32 // active priorities per group
	lpis             bool
	prop, pend       uint64
}

type vgic struct {
	created, initialized bool
	cpus, count          int
	dist, redist         uint64
	ctl                  uint32
	spi                  [maxIRQs / 32]irqBank
	route                [maxIRQs]uint64
	cpu                  [maxCPUs]vgicCPU
	its                  vgicTranslator
}

func (g *vgic) init() {
	g.initialized = true
	for i := range g.cpu {
		g.cpu[i].private.edge = 65535
		g.cpu[i].awake = true
	}
}

func (g *vgic) bank(id, n int) *irqBank {
	if n < 32 {
		return &g.cpu[id].private
	}
	return &g.spi[n>>5]
}

func (g *vgic) target(id, n int) int {
	if n < 32 {
		return id
	}
	route := g.route[n]
	if route&(1<<31) != 0 { // one of N
		return 0
	}
	if route >= uint64(g.cpus) {
		return -1
	}
	return int(route)
}

func (k *kvmVM) setIRQ(id, n int, high bool) {
	g := &k.devices.gic
	g.bank(id, n).line(1<<(n&31), high)
	if cpu := g.target(id, n); cpu >= 0 && high {
		k.wake(cpu)
	}
}

func (k *kvmVM) pendIRQ(id, n int) {
	g := &k.devices.gic
	g.bank(id, n).latched |= 1 << (n & 31)
	if cpu := g.target(id, n); cpu >= 0 {
		k.wake(cpu)
	}
}

func (c *vgicCPU) runningPriority() uint8 {
	mask := c.active[0] | c.active[1]
	if mask == 0 {
		return 255
	}
	priority := uint8(0)
	for mask&1 == 0 {
		priority += 8
		mask >>= 1
	}
	return priority
}

func (g *vgic) pick(id int) (number, group int, priority uint8) {
	c := &g.cpu[id]
	number, priority = spurious, min(c.pmr, c.runningPriority())
	groups := c.groups & uint8(g.ctl)
	if !c.awake || groups == 0 || priority == 0 {
		return
	}
	for start := 0; start < g.count; start += 32 {
		b := g.bank(id, start)
		pending := b.pending() & b.enabled &^ b.active
		if start == maxIRQs-32 {
			pending &= 0x0fffffff // INTIDs 1020–1023 are special
		}
		if groups&1 == 0 {
			pending &= b.group
		}
		if groups&2 == 0 {
			pending &^= b.group
		}
		for i := 0; pending != 0; i++ {
			if pending&1 != 0 && b.priority[i] < priority && g.target(id, start+i) == id {
				number, group, priority = start+i, int(b.group>>i&1), b.priority[i]
			}
			pending >>= 1
		}
	}
	if groups&2 != 0 && c.lpis {
		for n := g.its.head[id]; n != 0; n = g.its.pending[n].next {
			cfg := g.its.pending[n].config
			if cfg&1 != 0 && cfg&0xf8 < priority {
				number, group, priority = int(n), 1, cfg&0xf8
			}
		}
	}
	return
}

func (k *kvmVM) interrupts(id int, level uint64) uint64 {
	g := &k.devices.gic
	if !g.initialized {
		return k.cpu[id].lines
	}
	c := &g.cpu[id]
	c.private.line(1<<27, level&1 != 0)
	c.private.line(1<<30, level&2 != 0)
	if n, group, _ := g.pick(id); n != spurious {
		return 1 << uint(group)
	}
	return 0
}

func (g *vgic) ack(id, group int, take bool) uint64 {
	n, grp, priority := g.pick(id)
	if n == spurious || group != grp {
		return spurious
	}
	if take {
		if n >= firstLPI {
			g.its.remove(uint16(n))
		} else {
			b, mask := g.bank(id, n), uint32(1)<<(n&31)
			b.latched &^= mask
			b.active |= mask
		}
		g.cpu[id].active[group] |= 1 << (priority >> 3)
	}
	return uint64(n)
}

func (g *vgic) end(id, group, n int, drop bool) {
	if n >= g.count && (n < firstLPI || n >= maxLPI) {
		return
	}
	c := &g.cpu[id]
	if drop {
		c.active[group] &= c.active[group] - 1
		if c.ctl&2 != 0 {
			return
		}
	}
	if n < firstLPI {
		g.bank(id, n).active &^= 1 << (n & 31)
	}
}

// ICC registers are addressed by their AArch64 system register encoding.
func (k *kvmVM) icc(id int, code uint16, read bool, value *uint64) bool {
	g := &k.devices.gic
	c := &g.cpu[id]
	group := int(code >> 5 & 1)
	switch code {
	case 0xc230: // PMR
		if read {
			*value = uint64(c.pmr)
		} else {
			c.pmr = uint8(*value) & 0xf8
		}
	case 0xc640, 0xc660, 0xc642, 0xc662: // IAR, HPPIR
		if read {
			*value = g.ack(id, group, code&2 == 0)
		}
	case 0xc641, 0xc661, 0xc659: // EOIR, DIR
		if !read {
			g.end(id, group, int(*value&0xffffff), code != 0xc659)
		}
	case 0xc643, 0xc663: // BPR
		if read {
			*value = uint64(max(2, c.binary[group]))
		} else {
			c.binary[group] = uint8(*value) & 7
		}
	case 0xc644, 0xc648: // AP0R0, AP1R0
		i := code >> 3 & 1
		if read {
			*value = uint64(c.active[i])
		} else {
			c.active[i] = uint32(*value)
		}
	case 0xc658: // RPR
		if read {
			*value = uint64(c.runningPriority())
		}
	case 0xc65d, 0xc65e, 0xc65f: // SGI1R, ASGI1R, SGI0R
		if !read {
			all := *value&(1<<40) != 0
			for i := 0; i < g.cpus; i++ {
				if all && i != id || !all && *value&(1<<i) != 0 && *value&0x00ff00ff00ff0000 == 0 {
					k.pendIRQ(i, int(*value>>24&15))
				}
			}
		}
	case 0xc664: // CTLR, five priority bits
		if read {
			*value = 0x400 | uint64(c.ctl)
		} else {
			c.ctl = uint8(*value) & 3
		}
	case 0xc665: // SRE
		if read {
			*value = 7
		}
	case 0xc666, 0xc667: // IGRPEN0, IGRPEN1
		bit := uint8(1) << (code & 1)
		if read {
			*value = uint64(c.groups / bit & 1)
		} else {
			c.groups &^= bit
			if *value&1 != 0 {
				c.groups |= bit
			}
		}
	default:
		return false
	}
	return true
}

// The 32-interrupt words have identical layouts in the distributor and
// the redistributor SGI frame. Reserved and unimplemented fields are RAZ/WI.
func (g *vgic) registers(id int, private bool, off uint64, size uint32, write bool, data *uint64) {
	var first int
	switch {
	case off >= 0x80 && off < 0x400:
		first = int((off&0x7f)>>2) * 32
	case off >= 0x400 && off < 0x800:
		first = int(off - 0x400)
	case off >= 0xc00 && off < 0xd00:
		first = int(off-0xc00) / 4 * 16
	default:
		return
	}
	if first >= g.count || (first < 32) != private {
		return
	}
	b := g.bank(id, first)
	if off >= 0x400 && off < 0x800 {
		for i := 0; i < int(size) && i+(first&31) < 32; i++ {
			p := &b.priority[(first&31)+i]
			if write {
				*p = uint8(*data>>uint(8*i)) & 0xf8
			} else {
				*data |= uint64(*p) << uint(8*i)
			}
		}
		return
	}
	if size != 4 {
		return
	}
	in := uint32(*data)
	switch off &^ 0x7f {
	case 0x80:
		if write {
			b.group = in
		} else {
			*data = uint64(b.group)
		}
	case 0x100, 0x180, 0x200, 0x280, 0x300, 0x380:
		p := &b.enabled
		switch off & 0xf00 {
		case 0x200:
			p = &b.latched
		case 0x300:
			p = &b.active
		}
		if !write {
			*data = uint64(*p)
			if p == &b.latched {
				*data = uint64(b.pending())
			}
		} else if off&0x80 != 0 {
			*p &^= in
		} else {
			*p |= in
		}
	case 0xc00, 0xc80:
		for i := 0; i < 16; i++ {
			bit := uint32(1) << uint((first&31)+i)
			if write {
				if first == 0 {
					continue
				} // SGIs are always edge triggered
				b.edge &^= bit
				if in&(2<<(2*i)) != 0 {
					b.edge |= bit
				}
			} else if b.edge&bit != 0 {
				*data |= 2 << (2 * i)
			}
		}
	}
}

func (k *kvmVM) gicMMIO(id int, addr uint64, size uint32, write bool, data *uint64) bool {
	g := &k.devices.gic
	if g.its.initialized && g.its.base != vgicUnset && addr-g.its.base < 0x20000 {
		k.itsMMIO(addr-g.its.base, size, write, data)
		return true
	}
	off := addr - g.dist
	redist := addr - g.redist
	if g.dist != vgicUnset && off < 0x10000 {
		switch {
		case off == 0:
			if write {
				g.ctl = uint32(*data) & 3
			} else {
				*data = 0x50 | uint64(g.ctl)
			}
		case off == 4:
			*data = uint64(g.count/32-1) | 15<<19 | 1<<25 | 1<<24
			if g.its.initialized {
				*data |= 1 << 17
			}
		case off == 8:
			*data = 0x43b
		case off == 0xffe8:
			*data = 0x30 // PIDR2.ArchRev
		case off >= 0x6100 && off < 0x6000+uint64(g.count)*8:
			gicRegister(&g.route[(off-0x6000)/8], off, size, write, data)
		default:
			g.registers(id, false, off, size, write, data)
		}
		return true
	}
	if g.redist == vgicUnset || redist >= uint64(g.cpus)*0x20000 {
		return false
	}
	target := int(redist >> 17)
	off = redist & 0x1ffff
	c := &g.cpu[target]
	switch {
	case off == 0 && g.its.initialized:
		if write {
			c.lpis = *data&1 != 0
		} else if c.lpis {
			*data = 1
		}
	case off == 4:
		*data = 0x43b
	case off == 8 || off == 12:
		typer := uint64(target)<<32 | uint64(target)<<8
		if g.its.initialized {
			typer |= 1
		}
		if target == g.cpus-1 {
			typer |= 16
		}
		*data = typer >> ((off - 8) * 8)
	case off == 0x14:
		if write {
			c.awake = *data&2 == 0
		} else if !c.awake {
			*data = 6
		}
	case off&^7 == 0x70 && g.its.initialized:
		gicRegister(&c.prop, off, size, write, data)
	case off&^7 == 0x78 && g.its.initialized:
		gicRegister(&c.pend, off, size, write, data)
		c.pend &^= 1 << 62 // PTZ reads as zero
	case off == 0xa0 && write:
		k.refreshLPI(uint16(*data))
	case off == 0xb0 && write:
		k.refreshLPIs(target)
	case off == 0xffe8:
		*data = 0x30
	case off >= 0x10000:
		g.registers(target, true, off-0x10000, size, write, data)
	}
	return true
}

// A 64-bit GIC register may also be accessed as two 32-bit halves.
func gicRegister(reg *uint64, off uint64, size uint32, write bool, data *uint64) {
	shift := (off & 7) * 8
	mask := ^uint64(0) >> (64 - 8*size)
	if write {
		*reg = (*reg &^ (mask << shift)) | ((*data & mask) << shift)
	} else {
		*data = *reg >> shift & mask
	}
}
