package piboot

// RP1Windows translates RP1's peripheral BAR and finds the return path for
// DMA in the BCM2712 PCIe root complex left running by the EEPROM. The
// addresses assigned by firmware can differ from those assigned by Linux.
// Register offsets are relative to PCIe2. A zero CPU address means that
// the complete peripheral block or the DMA buffers are inaccessible.
func RP1Windows(bar1 uint32, reg func(uintptr) uint32) (uint64, uint64) {
	const (
		block = 4 << 20
		low   = 0x1c00000000 // start of PCIe2 in the kernel's page tables
		high  = 0x2000000000
	)
	bar := uint64(bar1 &^ 15)
	if bar1&1 != 0 || bar%block != 0 {
		return 0, 0
	}
	for i := uintptr(0); i < 4; i++ {
		bus := uint64(reg(0x4010+i*8))<<32 | uint64(reg(0x400c+i*8)&^3)
		// Each limit is inclusive, in units of 1 MiB.
		limits := reg(0x4070 + i*4)
		first := uint64(reg(0x4080+i*8)&255)<<32 | uint64(limits&0xfff0)<<16
		last := uint64(reg(0x4084+i*8)&255)<<32 | uint64(limits&0xfff00000) | 0xfffff
		if bus > bar || first < low || last >= high || first+bar-bus+block-1 > last {
			continue
		}
		if dma, ok := inbound(reg); ok {
			return first + bar - bus, dma
		}
		break
	}
	return 0, 0
}

func inbound(reg func(uintptr) uint32) (uint64, bool) {
	// BCM2712 has ten inbound windows. The first three have their own
	// register bank. Use an enabled mapping of the first 32 MiB of RAM
	// (the xHCI and GEM buffers occupy parts of 18 through 21 MiB).
	for i := uintptr(0); i < 10; i++ {
		cfg, remap := 0x402c+i*8, 0x40ac+i*8
		if i >= 3 {
			cfg, remap = 0x40d4+(i-3)*8, 0x410c+(i-3)*8
		}
		lo := reg(cfg)
		size := lo & 31 // size codes 1..22 represent 2^(code+15) bytes
		if size < 10 || size > 22 || reg(remap)&0xfffff001 != 1 || reg(remap+4) != 0 {
			continue
		}
		addr := uint64(reg(cfg+4))<<32 | uint64(lo&^31)
		if addr < 1<<40 && addr&((1<<(size+15))-1) == 0 {
			return addr, true
		}
	}
	return 0, false
}
