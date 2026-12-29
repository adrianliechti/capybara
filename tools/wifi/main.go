//go:build libusb

// This tool runs the Wi-Fi driver on this computer, with an adapter at one of
// its USB ports and nothing else. It needs libusb:
//
//	go run -tags libusb ./tools/wifi scan
//
// To join a network, it reads the password from the terminal without showing
// it, then asks for an address with DHCP:
//
//	go run -tags libusb ./tools/wifi join NAME
package main

/*
#cgo pkg-config: libusb-1.0
#include <libusb.h>
*/
import "C"

import (
	"crypto/rand"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/wifi"
	"github.com/adrianliechti/capybara/internal/wifi/rtl8188"
)

type bus struct{ handle *C.libusb_device_handle }

func (b *bus) control(kind C.uint8_t, register uint16, data []byte) bool {
	return C.libusb_control_transfer(b.handle, kind, 5, C.uint16_t(register), 0,
		(*C.uchar)(unsafe.Pointer(&data[0])), C.uint16_t(len(data)), 1000) == C.int(len(data))
}

func (b *bus) Read(r uint16, data []byte) bool  { return b.control(0xc0, r, data) }
func (b *bus) Write(r uint16, data []byte) bool { return b.control(0x40, r, data) }

func (b *bus) bulk(endpoint C.uchar, data []byte, ms C.uint) (int, C.int) {
	var n C.int
	var p *C.uchar
	if len(data) > 0 {
		p = (*C.uchar)(unsafe.Pointer(&data[0]))
	}
	err := C.libusb_bulk_transfer(b.handle, endpoint, p, C.int(len(data)), &n, ms)
	return int(n), err
}

func (b *bus) Send(data []byte) bool {
	n, err := b.bulk(2, data, 1000)
	if err != 0 || n != len(data) {
		return false
	}
	if n%512 == 0 {
		_, err = b.bulk(2, nil, 1000)
	}
	return err == 0
}

func (b *bus) Receive(data []byte) int {
	n, err := b.bulk(0x81, data, 5)
	if err != 0 && err != C.LIBUSB_ERROR_TIMEOUT {
		return -1
	}
	return n
}

func (b *bus) Wait(us uint32)  { time.Sleep(time.Duration(us) * time.Microsecond) }
func (b *bus) Random(d []byte) { rand.Read(d) }

func open() *bus {
	if e := C.libusb_init(nil); e != 0 {
		fail("init: ", C.GoString(C.libusb_error_name(e)))
	}
	var list **C.libusb_device
	n := C.libusb_get_device_list(nil, &list)
	if n < 0 {
		fail("list: ", C.GoString(C.libusb_error_name(C.int(n))))
	}
	defer C.libusb_free_device_list(list, 1)
	for _, d := range unsafe.Slice(list, int(n)) {
		var about C.struct_libusb_device_descriptor
		if C.libusb_get_device_descriptor(d, &about) != 0 || !rtl8188.Supported(uint16(about.idVendor), uint16(about.idProduct)) {
			continue
		}
		b := &bus{}
		if e := C.libusb_open(d, &b.handle); e != 0 {
			fail("open: ", C.GoString(C.libusb_error_name(e)))
		}
		if e := C.libusb_claim_interface(b.handle, 0); e != 0 {
			fail("claim: ", C.GoString(C.libusb_error_name(e)))
		}
		return b
	}
	fail("no adapter found")
	return nil
}

func fail(a ...any) {
	fmt.Fprintln(os.Stderr, a...)
	os.Exit(1)
}

var began = time.Now()

func now() uint32 { return uint32(time.Since(began).Milliseconds()) }

func main() {
	var name string
	switch {
	case len(os.Args) == 2 && os.Args[1] == "scan":
	case len(os.Args) >= 3 && os.Args[1] == "join":
		name = strings.Join(os.Args[2:], " ")
		if name == "" || len(name) > wifi.MaxName {
			fail("a network name must have 1 to 32 bytes")
		}
	default:
		fail("usage: wifi scan | join NAME")
	}
	b := open()
	defer C.libusb_exit(nil)
	defer C.libusb_close(b.handle)
	defer C.libusb_release_interface(b.handle, 0)
	d := new(rtl8188.Driver)
	start := time.Now()
	if !d.Start(b) {
		fail("start: ", d.Failure)
	}
	defer d.Stop()
	fmt.Printf("started in %v\n", time.Since(start).Round(time.Millisecond))
	s := new(wifi.Station)
	s.Init(d, d.MAC)
	frames, replies := 0, 0
	turn := func() []byte {
		s.Tick(now())
		f, signal := d.Receive()
		if f == nil {
			return nil
		}
		frames++
		if len(f) >= 10 && f[0] == 0x50 && [6]byte(f[4:]) == d.MAC {
			replies++
		}
		if os.Getenv("TRACE") != "" && len(f) >= 26 && [6]byte(f[4:]) == d.MAC && f[0] != 0x50 && f[0]&0x0c == 0 {
			fmt.Printf("%6d ms  received %02x from %x: %x\n", now(), f[0], f[10:16], f[24:min(len(f), 30)])
		}
		return s.Receive(f, signal, now())
	}
	if name == "" {
		s.Scan(now())
		for s.State == wifi.Scanning {
			turn()
		}
		list := s.Networks[:s.Count]
		sort.Slice(list, func(i, j int) bool { return list[i].Signal > list[j].Signal })
		for i := range list {
			n := &list[i]
			fmt.Printf("%4d dBm  channel %2d  security %d  %q\n", n.Signal, n.Channel, n.Security, n.Name())
		}
		fmt.Printf("%d networks, %d frames, %d replies to this adapter, %d lost transfers\n", len(list), frames, replies, d.Lost)
	} else {
		join(s, turn, []byte(name))
	}
}
