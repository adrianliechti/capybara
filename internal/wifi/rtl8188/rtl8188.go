// Package rtl8188 drives the Realtek RTL8188CUS, a USB adapter for 802.11 b/g/n
// at 2.4 GHz with one antenna. It uses the rates of b and g. The sequences
// follow rtwn.c and if_urtwn.c of OpenBSD, whose terms are in tables.go.
package rtl8188

// Bus reaches the adapter over USB. Buffers belong to the Driver.
type Bus interface {
	// Read and Write move up to 196 bytes of registers in a control transfer.
	Read(register uint16, b []byte) bool
	Write(register uint16, b []byte) bool
	// Send writes to the first bulk endpoint, and ends with a short packet.
	Send(b []byte) bool
	// Receive returns zero if there is nothing yet, and is less than zero for
	// an error.
	Receive(b []byte) int
	Wait(us uint32)
	Random(b []byte)
}

// Supported tells an adapter by its USB identity.
func Supported(vendor, product uint16) bool {
	switch uint32(vendor)<<16 | uint32(product) {
	case 0x73927811, // Edimax EW-7811Un
		0x0bda8176, // Realtek's own, which many brands use
		0x0bda8170, 0x0bda817e, 0x0bda817a, 0x0bda817b:
		return true
	}
	return false
}

const (
	sysIsolation  = 0x000
	sysEnable     = 0x002
	power         = 0x004
	sysClock      = 0x008
	regulator     = 0x011
	lock          = 0x01c
	radioControl  = 0x01f
	regulator12   = 0x021
	regulatorHCI  = 0x022
	crystal       = 0x024
	pll           = 0x028
	efuse         = 0x030
	pins          = 0x040
	led           = 0x04c
	download      = 0x080
	mailboxMore   = 0x088
	identity      = 0x0f0
	command       = 0x100
	mediaStatus   = 0x102
	pageSize      = 0x104
	dmaControl    = 0x10c
	fifoBoundary  = 0x114
	interruptMask = 0x120
	interrupts    = 0x124
	mailboxFull   = 0x1cc
	mailbox       = 0x1d0
	pageLinks     = 0x1e0
	pages         = 0x200
	sendDMA       = 0x208
	sendCheck     = 0x20c
	pagesNormal   = 0x214
	receiveBatch  = 0x280
	sendQueue     = 0x420
	hardwareCount = 0x423
	boundaryBeac  = 0x424
	boundaryMgmt  = 0x425
	retries       = 0x42a
	fallbackData  = 0x430
	fallbackReply = 0x438
	replyRates    = 0x440
	aggregateMax  = 0x458
	boundaryLoop  = 0x45d
	rateRTS       = 0x480
	rateFirst     = 0x484
	aggregateNum  = 0x4ca
	accessVoice   = 0x500
	accessVideo   = 0x504
	accessBest    = 0x508
	accessBack    = 0x50c
	beaconConfig  = 0x510
	aggregateTime = 0x51a
	slot          = 0x51b
	sendPause     = 0x522
	beaconGuard   = 0x540
	beaconControl = 0x550
	clockReset    = 0x553
	beaconEvery   = 0x554
	beaconEarly   = 0x558
	beaconDMA     = 0x559
	beaconErrors  = 0x55d
	admission     = 0x5c0
	randomSeed    = 0x5cc
	macPower      = 0x600
	bandwidth     = 0x603
	receiveFilter = 0x608
	statusSize    = 0x60f
	macAddress    = 0x610
	bssid         = 0x618
	multicast     = 0x620
	answerTimeout = 0x640
	keyCommand    = 0x670
	security      = 0x680
	takeManage    = 0x6a0
	takeControl   = 0x6a2
	takeData      = 0x6a4

	modem        = 0x800
	serialA      = 0x820
	serialB      = 0x828
	serialReadA  = 0x824
	radioWrite   = 0x840
	interfaceOut = 0x860
	interfaceSet = 0x870
	analog       = 0x884
	readSerial   = 0x8a0
	readParallel = 0x8b8
	modem1       = 0x900
	gainA        = 0xc50
	gainB        = 0xc58
	gainTable    = 0xc78
	longSymbols  = 0xd00
	batchTimeout = 0xfe5b

	radioMode    = 0x00
	radioBias    = 0x15
	radioChannel = 0x18

	headerSize = 32  // of a frame to send
	statusLine = 24  // in front of a received frame
	lastPage   = 248 // for sending. The rest of 256 is for beacons.
	receiveMax = 10240
)

// Driver is a wifi.Radio. All its calls come from one CPU at a time.
type Driver struct {
	bus     Bus
	Failure string // of Start
	MAC     [6]byte

	rom       [128]byte
	bias      byte
	channel   uint32 // the radio's register, without the number
	strongCCK bool
	box       byte
	followed  bool
	failed    bool // since Start began
	Lost      int  // transfers that failed

	word  [8]byte
	block [196]byte
	out   [2048]byte // the most that needs no other memory of the USB driver
	in    [8 << 10]byte
	next  int // in what in has
	size  int
}

func (d *Driver) read(register uint16, n int) uint32 {
	clear(d.word[:])
	if !d.bus.Read(register, d.word[:n]) {
		d.failed = true
		d.Lost++
		return 0
	}
	return uint32(d.word[0]) | uint32(d.word[1])<<8 | uint32(d.word[2])<<16 | uint32(d.word[3])<<24
}

func (d *Driver) write(register uint16, n int, v uint32) {
	put32(d.word[:], v)
	if !d.bus.Write(register, d.word[:n]) {
		d.failed = true
		d.Lost++
	}
}

func (d *Driver) read8(r uint16) uint32     { return d.read(r, 1) }
func (d *Driver) read16(r uint16) uint32    { return d.read(r, 2) }
func (d *Driver) read32(r uint16) uint32    { return d.read(r, 4) }
func (d *Driver) write8(r uint16, v uint32) { d.write(r, 1, v) }
func (d *Driver) write16(r uint16, v uint32) {
	d.write(r, 2, v)
}
func (d *Driver) write32(r uint16, v uint32) { d.write(r, 4, v) }

// change clears bits of a register, then sets some.
func (d *Driver) change(r uint16, n int, off, on uint32) {
	d.write(r, n, d.read(r, n)&^off|on)
}

func (d *Driver) await(r uint16, n int, mask, want uint32) bool {
	for range 1000 {
		if d.read(r, n)&mask == want {
			return true
		}
		if d.failed {
			return false
		}
		d.bus.Wait(20)
	}
	return false
}

func put32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

func get32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

// Start makes the adapter ready to receive on channel 1. It takes about a
// second, and works again on an adapter that was in use.
func (d *Driver) Start(bus Bus) bool {
	*d = Driver{bus: bus}
	d.Failure = d.start()
	if d.Failure == "" && d.failed {
		d.Failure = "it does not answer over USB"
	}
	return d.Failure == ""
}

func (d *Driver) start() string {
	id := d.read32(identity)
	switch {
	case d.failed:
		return "it does not answer over USB"
	case id&(1<<23) != 0 || id&(1<<27) != 0 || id&(1<<19) != 0:
		return "this version of the chip is not supported"
	}
	if d.read8(command) != 0 && d.read8(command) != 0xea {
		d.Stop() // somebody used it before
	}
	if !d.powerOn() {
		return "it does not turn on"
	}
	if !d.readROM() {
		return "it has no address"
	}
	if !d.setQueues() {
		return "its memory does not work"
	}
	d.setMAC()
	if !d.loadFirmware() {
		return "its firmware does not start"
	}
	for _, s := range macValues {
		d.write8(s.reg, s.value)
	}
	d.startModem()
	d.startRadio()
	d.change(modem, 4, 0, 3<<24) // CCK and OFDM
	d.write32(keyCommand, 1<<31|1<<30)
	d.write16(security, 0) // the owner has the keys
	d.write8(hardwareCount, 0xff)
	d.calibrate()
	d.calibrateOscillator()
	// Less interference from USB.
	d.write8(0xfe40, 0xe0)
	d.write8(0xfe41, 0x8d)
	d.write8(0xfe42, 0x80)
	if d.bias&1 == 0 {
		for _, v := range [...]uint32{0x0f406, 0x4f406, 0x8f406, 0xcf406} {
			d.writeRadio(radioBias, v)
		}
	}
	if d.bias&0x10 == 0 {
		d.change(0x16, 1, 0xf0, 0x90)
	}
	d.change(pins, 1, 0x20, 0)
	d.write8(0x15, 0xe9)
	d.write8(sendPause, 0)
	d.Follow([6]byte{})
	d.Tune(1)
	d.light(false)
	return ""
}

func (d *Driver) powerOn() bool {
	if !d.await(power, 1, 2, 2) {
		return false
	}
	d.write8(lock, 0)
	d.write8(regulator, 0x2b)
	d.bus.Wait(100)
	if v := d.read8(regulator12); v&1 == 0 {
		d.write8(regulator12, v|1)
		d.bus.Wait(100)
		d.change(sysIsolation, 1, 1, 0)
	}
	d.change(power, 2, 0, 1<<8)
	if !d.await(power, 2, 1<<8, 0) {
		return false
	}
	d.write16(power, 0x0812)
	d.change(sysIsolation, 2, 0x200, 0)
	d.change(macPower, 1, 0x40, 0)
	if !d.await(macPower, 1, 0x80, 0) {
		return false
	}
	d.change(command, 2, 0, 0x02ff)
	d.write8(0xfe10, 0x19)
	return !d.failed
}

// Stop leaves the adapter silent and ready for another Start.
func (d *Driver) Stop() {
	d.write8(sendPause, 0xff)
	d.writeRadio(radioMode, 0)
	d.write8(macPower, 0x40)
	d.write8(sysEnable, 0x16)
	d.write8(sysEnable, 0x14)
	if d.read8(download)&2 != 0 {
		d.resetProcessor()
	}
	d.write8(sysEnable+1, 0x54)
	d.write8(download, 0)
	d.write16(command, 0)
	d.write16(sysIsolation+0, d.read16(sysIsolation)|0x200)
	d.write16(power, 0x0812|1<<9) // turn the MAC off
	d.await(power, 2, 1<<9, 0)
	d.failed = false
}

func (d *Driver) fuse(address uint32) byte {
	d.write32(efuse, d.read32(efuse)&^(1<<31|0x3ff00)|address<<8)
	for range 100 {
		v := d.read32(efuse)
		if v&(1<<31) != 0 {
			return byte(v)
		}
		d.bus.Wait(5)
	}
	d.failed = true
	return 0xff
}

// readROM collects the settings from the factory. Fuses cannot be written
// twice, so they are a list of changes.
func (d *Driver) readROM() bool {
	d.change(sysIsolation, 2, 0, 1<<15)
	d.change(sysEnable, 2, 0, 1<<12)
	d.change(sysClock, 2, 0, 0x22)
	for i := range d.rom {
		d.rom[i] = 0xff
	}
	for at := uint32(0); at < 512 && !d.failed; {
		head := d.fuse(at)
		at++
		if head == 0xff {
			break
		}
		for i := range 4 {
			if head&(1<<uint(i)) != 0 {
				continue
			}
			to := int(head>>4)*8 + i*2
			d.rom[to], d.rom[to+1] = d.fuse(at), d.fuse(at+1)
			at += 2
		}
	}
	d.bias = d.fuse(0x1fa)
	copy(d.MAC[:], d.rom[romMAC:])
	return !d.failed && d.MAC[0]&1 == 0 && d.MAC != [6]byte{}
}

const (
	romMAC      = 22
	romCCK      = 90  // power, for each of three groups of channels
	romHT       = 96  // of 40 MHz
	romHT20     = 105 // more than that, four bits
	romOFDM     = 108
	romMaximum  = 114 // for 20 MHz
	romOptions  = 121
	fullPower   = 0x3f
	groupsTotal = 3
)

func (d *Driver) link(page, next uint32) bool {
	d.write32(pageLinks, 1<<30|page<<8|next)
	return d.await(pageLinks, 4, 3<<30, 0)
}

// setQueues divides the memory for frames. All that is sent uses the queue of
// the first endpoint.
func (d *Driver) setQueues() bool {
	for i := uint32(0); i < 255; i++ {
		next := i + 1
		if i == lastPage {
			next = 0xff
		}
		if !d.link(i, next) {
			return false
		}
	}
	if !d.link(255, lastPage+1) {
		return false
	}
	const high = 12
	d.write8(pagesNormal, 0)
	d.write32(pages, 1<<31|(lastPage-high)<<16|high)
	for _, r := range [...]uint16{boundaryBeac, boundaryMgmt, boundaryLoop, fifoBoundary, sendDMA + 1} {
		d.write8(r, lastPage+1)
	}
	d.change(dmaControl, 2, 0xfff0, 0xfff0)
	d.write16(fifoBoundary+2, receiveMax-1)
	d.write8(pageSize, 0x11)
	return true
}

const (
	takeOwn       = 1 << 1
	takeMulticast = 1 << 2
	takeBroadcast = 1 << 3
	onlyData      = 1 << 6 // of the network
	onlyBeacons   = 1 << 7
	takeManaged   = 1 << 13
	usualFilter   = takeOwn | takeMulticast | takeBroadcast | takeManaged | 1<<14 | 1<<28 // with signal
)

func (d *Driver) setMAC() {
	d.write8(statusSize, 4)
	d.write32(interrupts, 0xffffffff)
	d.write32(interruptMask, 0xffffffff)
	d.SetMAC(d.MAC)
	d.change(mediaStatus, 1, 3, 0)
	d.write32(receiveFilter, usualFilter)
	d.write32(multicast, 0xffffffff)
	d.write32(multicast+4, 0xffffffff)
	d.write16(takeManage, 0xffff)
	d.write16(takeControl, 0)
	d.write16(takeData, 0)
	d.change(replyRates, 4, 0xfffff, 0xffff1)
	d.write16(retries, 0x3030)

	for _, r := range [...]uint16{0x428, 0x63a, 0x514, 0x516, 0x63c, 0x63e} {
		d.write16(r, 0x100a) // time between frames
	}
	// How the standard shares the air: bounds of the random wait, its fixed
	// part in us, and the time to send in 32 us.
	d.write8(slot, 20)
	d.write32(accessBest, 0xa446)
	d.write32(accessBack, 0xa496)
	d.write32(accessVideo, 94<<16|0x4332)
	d.write32(accessVoice, 47<<16|0x3232)
	d.write8(admission, 1)
	d.bus.Random(d.block[:4])
	d.write32(randomSeed, get32(d.block[:]))

	d.write32(fallbackData, 0)
	d.write32(fallbackData+4, 0x10080404)
	d.write32(fallbackReply, 0x04030201)
	d.write32(fallbackReply+4, 0x08070605)
	d.change(sendQueue, 1, 0, 0x80)
	d.write8(answerTimeout, 0x40)

	d.change(sendDMA, 4, 0xf0, 6<<4)
	d.change(dmaControl, 1, 0, 4) // several frames in one transfer
	d.write8(receiveBatch, 32)    // times 128 bytes, and at most one frame more
	d.write8(batchTimeout, 4)
	d.change(sendCheck, 4, 0, 0x200)

	d.write16(beaconControl, 0x1010)
	d.write16(beaconGuard, 0x6404)
	d.write8(beaconEarly, 5)
	d.write8(beaconDMA, 2)
	d.write16(beaconConfig, 0x660f)
	d.write32(aggregateMax, 0x99997631)
	d.write8(aggregateTime, 0x16)
	d.write16(aggregateNum, 0x0708)
	d.write8(beaconErrors, 0xff)
}

// SetMAC has the adapter use another address than its own.
func (d *Driver) SetMAC(address [6]byte) bool {
	for i, b := range address {
		d.write8(macAddress+uint16(i), uint32(b))
		if d.failed {
			return false
		}
	}
	d.MAC = address
	return true
}

// resetProcessor stops the firmware, which has to help with that.
func (d *Driver) resetProcessor() {
	d.write8(mailboxFull+3, 0x20)
	for range 100 {
		if d.read16(sysEnable)&0x400 == 0 {
			return
		}
		d.bus.Wait(50)
	}
	d.change(sysEnable, 2, 0x400, 0)
}

func (d *Driver) loadFirmware() bool {
	const (
		header    = 32
		firstByte = 0x1000
		page      = 4096
	)
	if d.read8(download)&0x80 != 0 {
		d.write8(download, 0)
		d.resetProcessor()
	}
	d.change(sysEnable, 2, 0, 0x400)
	d.change(download, 1, 0, 1)
	d.change(download, 4, 1<<19, 0)
	d.change(download, 1, 0, 4) // clears the result of the checksum
	d.bus.Wait(50)
	image := firmware[header:]
	for n := uint32(0); len(image) > 0; n++ {
		d.change(download, 4, 7<<16, n<<16)
		part := image[:min(page, len(image))]
		image = image[len(part):]
		for at := uint16(firstByte); len(part) > 0; {
			size := len(d.block)
			if len(part) < size {
				size = min(4, len(part))
				if size < 4 {
					size = 1
				}
			}
			copy(d.block[:size], part)
			if !d.bus.Write(at, d.block[:size]) {
				return false
			}
			at += uint16(size)
			part = part[size:]
		}
	}
	if !d.await(download, 4, 4, 4) {
		return false
	}
	d.change(download, 1, 1, 0)
	d.write8(download+1, 0)
	d.change(download, 4, 0x40, 2)
	v := d.read16(sysEnable)
	d.write16(sysEnable, v&^0x400)
	d.write16(sysEnable, v|0x400)
	return d.await(download, 4, 0x40, 0x40)
}

// tell gives the firmware a command.
func (d *Driver) tell(id byte, message []byte) bool {
	full := uint32(1) << d.box
	for try := 0; d.read8(mailboxFull)&full != 0; try++ {
		if try == 100 || d.failed {
			return false
		}
		d.bus.Wait(10)
	}
	first := uint32(id)
	if len(message) > 3 {
		// The first two bytes go into another register.
		first |= 0x80
		d.write16(mailboxMore+2*uint16(d.box), uint32(message[0])|uint32(message[1])<<8)
		message = message[2:]
	}
	for i, b := range message {
		first |= uint32(b) << uint(8+8*i)
	}
	d.write32(mailbox+4*uint16(d.box), first)
	d.box = (d.box + 1) & 3
	return true
}

func (d *Driver) light(on bool) {
	v := uint32(8)
	if on {
		v = 0
	}
	d.change(led, 1, 0x8f, v)
}
