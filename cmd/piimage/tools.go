package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/adrianliechti/capybara/internal/bootimage"
	"github.com/adrianliechti/capybara/internal/hostboot"
	"github.com/adrianliechti/capybara/internal/vm"
)

// tools is optional. Keep the boot filesystem layout and the inactive slot
// unchanged, even for a full card with both bundled guests.
func tools(launcher, dir, output string) error {
	header := make([]byte, hostboot.Header)
	copy(header, hostboot.Magic)
	var body bytes.Buffer
	var machine uint64 // of the launcher, and so of all
	for i, name := range hostboot.Names {
		path := filepath.Join(dir, name)
		if i == 0 {
			path = launcher
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if i == 0 && len(data) >= 20 {
			machine = uint64(binary.LittleEndian.Uint16(data[18:]))
		}
		var elf vm.Image
		if r := elf.CheckMachine(data, machine); r != vm.ImageOK || len(elf.Interpreter) != 0 {
			return fmt.Errorf("%s must be a static ELF for the same CPU as the launcher (check %s, interpreter %q)", path, r.String(), elf.Interpreter)
		}
		binary.LittleEndian.PutUint32(header[len(hostboot.Magic)+4*i:], uint32(len(data)))
		body.Write(data)
	}
	crc := crc32.NewIEEE()
	crc.Write(header[:len(header)-4])
	crc.Write(body.Bytes())
	binary.LittleEndian.PutUint32(header[len(header)-4:], crc.Sum32())
	cmd := exec.Command("lz4", "-l", "-10", "-c")
	cmd.Stdin, cmd.Stderr = bytes.NewReader(body.Bytes()), os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("compressing boot tools: %w", err)
	}
	packed := append(header, data...)
	if len(packed)+body.Len() > elfLimit {
		return errors.New("tools exceed boot memory")
	}
	// Exercise the actual boot decoder and compare every byte before writing.
	arena := make([]byte, len(packed)+body.Len())
	_, n := hostboot.Unpack(arena, copy(arena, packed))
	if n != body.Len() || !bytes.Equal(arena[:n], body.Bytes()) {
		return errors.New("tools failed boot decompression check")
	}
	return bootimage.Save(output, packed)
}
