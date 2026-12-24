.DEFAULT_GOAL := all
# microvm and virt are QEMU's own machines. PLATFORM=pc is an x86 PC.
PLATFORM ?= qemu
ARCH ?= $(if $(filter pc,$(PLATFORM)),amd64,arm64)
ifeq ($(ARCH),arm64)
BUILD := build
OTHER_ARCH := amd64
else ifeq ($(ARCH),amd64)
BUILD := build/amd64
OTHER_ARCH := arm64
else
$(error ARCH must be arm64 or amd64)
endif
DISK ?= data.img
# Size of a new disk in MiB. Its file only takes the space that is used.
DISK_SIZE ?= 65536
comma := ,
NETWORK ?= on
# RAM of the virtual machine in MiB.
MEMORY ?= $(if $(filter arm64,$(ARCH)),1024,2048)
MMU ?= software
CPUS ?= $(if $(filter arm64,$(ARCH)),4,2)
CA_BUNDLE ?= $(firstword $(wildcard /etc/ssl/certs/ca-certificates.crt /opt/homebrew/etc/ca-certificates/cert.pem /usr/local/etc/ca-certificates/cert.pem /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem))
ROOMETTE ?= ../roomette
MOLA ?= ../mola

KERNEL_DIR := kernel
KERNEL := $(filter-out %_test.go %_$(OTHER_ARCH).go,$(wildcard kernel/*.go))
ASM := kernel/boot_$(ARCH).s kernel/user_$(ARCH).s kernel/vdso_$(ARCH).s
TEXT_ADDR := 0x40080000
KERNEL += $(addprefix kernel/pi/,font.go xhci.go xhci_device.go)
ifeq ($(ARCH),arm64)
# The same kernel runs on a Raspberry Pi. cmd/piimage fills the page before it.
KERNEL += kernel/pi/rp1.go kernel/pi/pcie.go
ASM += kernel/pi_arm64.s
TEXT_ADDR := 0x40081000
endif
# The build date is where a machine without a clock starts, and no time server
# may set an earlier one.
KERNEL_LDFLAGS = -X main.built=$${SOURCE_DATE_EPOCH:-$$(date +%s)} -X main.version=$(VERSION)
# What an update shows: the date of the commit and its name, and a mark if
# somebody has changed files since.
VERSION ?= $(or $(shell git log -1 --format=%cs-%h --abbrev=9 2>/dev/null)$(if $(shell git status --porcelain --untracked-files=no 2>/dev/null),-changed),unknown)
include kernel/go.mk
UPDATE := $(filter-out %_test.go,$(wildcard internal/update/*.go))
# What the tools for images need.
IMAGE := $(filter-out %_test.go,$(wildcard internal/bootimage/*.go)) $(UPDATE) internal/recovery/recovery.go
VM := internal/vm/regions.go internal/vm/elf.go internal/vm/cpu.go internal/vm/shadow.go internal/vm/frames.go

ifeq ($(ARCH),arm64)
QEMU ?= qemu-system-aarch64
BOOT := $(BUILD)/kernel.elf
BOOTFLAGS := -m $(MEMORY) -kernel $(BOOT)
ifeq ($(shell uname -sm),Darwin arm64)
ACCEL ?= hvf
else
ACCEL ?= tcg
endif
ifeq ($(ACCEL),hvf)
MACHINE := -accel hvf -machine virt,gic-version=3 -cpu host -device loader,addr=0x41fff00c,data=3,data-len=4
else ifeq ($(ACCEL),tcg)
MACHINE := -accel tcg -machine virt,gic-version=2 -cpu cortex-a72
else
$(error ACCEL must be hvf or tcg)
endif
else
QEMU ?= qemu-system-x86_64
AMD64_CC ?= clang -target x86_64-unknown-none-elf
BOOT := $(BUILD)/boot.rom
BOOTFLAGS := -m $(MEMORY) -bios $(BOOT) -device loader,file=$(BUILD)/kernel.elf
ACCEL ?= tcg
ifeq ($(ACCEL),tcg)
MACHINE := -accel tcg -cpu max
else ifeq ($(ACCEL),kvm)
MACHINE := -accel kvm -cpu host
else
$(error AMD64 supports ACCEL=tcg or ACCEL=kvm on an x86-64 KVM host)
endif
ifeq ($(PLATFORM),pc)
# A PC that boots through UEFI, with an NVMe drive and an Intel 82574L.
EFI_CODE ?= $(firstword $(wildcard /opt/homebrew/share/qemu/edk2-x86_64-code.fd /usr/local/share/qemu/edk2-x86_64-code.fd /usr/share/OVMF/OVMF_CODE_4M.fd /usr/share/OVMF/OVMF_CODE.fd /usr/share/edk2/x64/OVMF_CODE.4m.fd))
BOOT := $(BUILD)/efi/EFI/BOOT/BOOTX64.EFI
# The firmware starts from a disk that the kernel does not know, so that it
# leaves the tests alone.
EFI_STICK := -drive if=none,id=efi,format=raw,readonly=on,file=fat:$(BUILD)/efi -device virtio-blk-pci,drive=efi,bootindex=0
MEMORY := 4096
MACHINE += -machine q35 -nodefaults
else
MACHINE += -machine microvm,pic=on,pit=on,rtc=on,isa-serial=on,acpi=on -nodefaults
endif
endif
ifeq ($(PLATFORM),pc)
QEMUFLAGS := $(MACHINE) -m $(MEMORY) -smp $(CPUS) -display none \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-drive if=pflash,unit=0,format=raw,readonly=on,file=$(EFI_CODE) $(EFI_STICK)
else
QEMUFLAGS := $(MACHINE) $(BOOTFLAGS) -display none \
	-device loader,addr=0x41fff014,data=$(MEMORY),data-len=4 \
	-smp $(CPUS) -device loader,addr=0x41fff018,data=$(CPUS),data-len=4 \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-global virtio-mmio.force-legacy=false -device virtio-rng-device
endif
ifeq ($(NETWORK),on)
NETTOOL := $(BUILD)/nettool.elf
# Ports of this computer's loopback interface that lead to Capybara.
API_PORT ?=
FORWARD ?=
HOSTFWD := $(if $(API_PORT),$(comma)hostfwd=tcp:127.0.0.1:$(API_PORT)-:8443)$(foreach p,$(FORWARD),$(comma)hostfwd=tcp:127.0.0.1:$(p)-:$(p))
QEMUFLAGS += -netdev user,id=net0,net=10.0.2.0/24,host=10.0.2.2,dns=10.0.2.3,ipv6=off$(HOSTFWD)
ifeq ($(PLATFORM),pc)
NIC ?= e1000e
QEMUFLAGS += -device $(NIC),netdev=net0
else
QEMUFLAGS += -device virtio-net-device,netdev=net0 \
	-device loader,file=$(NETTOOL),addr=0x41000000,force-raw=on \
	-device loader,addr=0x41fff008,data=$$(wc -c < $(NETTOOL) | tr -d ' '),data-len=4
endif
else ifeq ($(NETWORK),off)
QEMUFLAGS += -nic none
else
$(error NETWORK must be on or off)
endif
DISK_DEVICE := $(if $(filter pc,$(PLATFORM)),nvme$(comma)serial=capybara,virtio-blk-device)
DRIVE := -drive if=none,id=d0,format=raw,file="$(DISK)" -device $(DISK_DEVICE),drive=d0

.PHONY: all run clean
.DELETE_ON_ERROR:
all: $(BOOT) $(NETTOOL) check-size

# The kernel, with its zeroed data, ends where its page tables begin. See
# kernel/mmu.go.
.PHONY: check-size
check-size: $(BUILD)/kernel.elf
	@go tool nm $< | awk '$$3 == "runtime.end" && $$1 > "40200000" { print "the kernel is too large, it ends at " $$1; exit 1 }'

run: all $(DISK)
	$(QEMU) $(QEMUFLAGS) $(DRIVE)

clean:
	rm -rf build

# Cards for a Raspberry Pi 4 or 5: one without a guest, one with Roomette's
# BusyBox and one with Debian. The firmware of a Pi 4 has to be on the card.
# It may be distributed for use on a Raspberry Pi, with its licence.
PI := build/pi
PI_FIRMWARE := $(PI)/firmware-1.20260915
PI_FIRMWARE_URL := https://raw.githubusercontent.com/raspberrypi/firmware/1.20260915/boot
.PHONY: pi pi-base pi-roomette pi-debian
pi: pi-base pi-roomette pi-debian
ifneq ($(ARCH),arm64)
pi-base pi-roomette pi-debian:
	@echo "A Raspberry Pi needs ARCH=arm64"; exit 1
else
pi-roomette: guest
pi-debian: guest-debian
pi-base: PI_GUEST :=
pi-roomette: PI_GUEST = roomette $(BUILD)/roomette.elf
pi-debian: PI_GUEST = debian $(BUILD)/debian.elf
pi-base pi-roomette pi-debian: all $(PI)/piimage $(addprefix $(PI_FIRMWARE)/,start4.elf fixup4.dat broadcom.txt)
	$(PI)/piimage card "$(VERSION)" $(BUILD)/kernel.elf $(BUILD)/nettool.elf $(PI_FIRMWARE) $(PI)/capybara-$(@:pi-%=%).img $(PI_GUEST)
	@echo "SD card image: $(PI)/capybara-$(@:pi-%=%).img"

# The boards as far as QEMU has them. Only a modified one has a Pi 5, see
# docs/raspberry-pi.md. The firmware is not part of this.
PI5_QEMU ?=
PI_IMAGE ?= base
PI_CARD = $(PI)/capybara-$(PI_IMAGE)
PI_NIC := -nic user,id=net0,net=10.0.2.0/24,host=10.0.2.2,dns=10.0.2.3,ipv6=off$(HOSTFWD)
PI_BOARD_FLAGS = -smp 4 -display none -chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none $(PI_NIC)
PI_FLAGS = $(PI_BOARD_FLAGS) -kernel $(PI_CARD)/kernel8.img
run-pi4 test-pi4 test-doom-pi4: PI_QEMU := qemu-system-aarch64
run-pi4 test-pi4 test-doom-pi4: PI_MACHINE := -M raspi4b
run-pi5 test-pi5 test-doom-pi5: PI_QEMU = $(or $(PI5_QEMU),$(error set PI5_QEMU to a QEMU with a raspi5b machine))
# The firmware of a real board leaves the link to RP1 down.
run-pi5 test-pi5 test-doom-pi5: PI_MACHINE := -M raspi5b,pcie2-preinit=off -m 4G
# PI_DISK=nvme has the tests of the storage use a drive on the PCIe connector,
# and PI_DISK=usb a USB disk.
PI_DISK ?=
PI_TESTS ?= TestBoard.*|TestCRUD|TestDirectories|TestLongFileAfterPowerLoss|TestNetwork|TestTime|TestStorage|TestManagement|TestWeb|TestCrash|TestHang|TestGuestAddresses|TestTemperature|TestPowerButton|TestUpdate.*
.PHONY: run-pi4 run-pi5 test-pi4 test-pi5
run-pi4 run-pi5: pi-$(PI_IMAGE) $(BUILD)/disk
	@test -f $(PI_CARD)-run.img || { cp $(PI_CARD).img $(PI_CARD)-run.img && $(BUILD)/disk grow $(PI_CARD)-run.img 8192; }
	$(PI_QEMU) $(PI_MACHINE) $(PI_FLAGS) -drive if=sd,format=raw,file=$(PI_CARD)-run.img

test-pi4 test-pi5: pi $(BUILD)/disk
	TEST_ARCH=arm64 TEST_CPUS=4 TEST_TIMEOUT=$(or $(TEST_TIMEOUT),4m) TEST_BOARD=$(@:test-%=%) TEST_DISK=$(PI_DISK) TEST_CARDS="$(CURDIR)/$(PI)" TEST_IMAGE="$(BUILD_ABS)/debian.elf" NETWORK=on \
		TEST_UPDATE="$(CURDIR)/$(PI_CARD)" TEST_KERNEL="$(BUILD_ABS)/kernel.elf" \
		QEMU="$(PI_QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" QEMUFLAGS="$(PI_MACHINE) $(PI_FLAGS)" \
		go test -tags=integration -run '^($(PI_TESTS))$$' -count=1 -timeout=40m -v ./test

$(PI)/piimage: $(filter-out %_test.go,$(wildcard cmd/piimage/*.go)) $(IMAGE) $(FS) internal/block/block.go go.mod $(TOOLCHAIN)
	mkdir -p $(PI)
	go build -trimpath -o $@ ./cmd/piimage

$(PI_FIRMWARE)/start4.elf: SHA256 := 560ead37044d849325755d3684ac1f74654b3ce6450604a42df6dd832cda9ede
$(PI_FIRMWARE)/fixup4.dat: SHA256 := d181d5055daebac22513d6904fa9ce21d1e99b852cc391af095ade6f0b45c400
$(PI_FIRMWARE)/broadcom.txt: SHA256 := c7283ff51f863d93a275c66e3b4cb08021a5dd4d8c1e7acc47d872fbe52d3d6b
$(PI_FIRMWARE)/%:
	mkdir -p $(@D)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" "$(PI_FIRMWARE_URL)/$(if $(filter broadcom.txt,$*),LICENCE.broadcom,$*)"
	@printf '%s  %s\n' "$(SHA256)" "$@.tmp" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	mv "$@.tmp" "$@"
endif

# An earlier shell for the Pi 5 only, with files in RAM. Its tests cover the
# USB and Ethernet drivers on QEMU's own machines.
.PHONY: pi5-shell pi5-usb run-pi5-shell test-pi5-shell
pi5-shell pi5-usb:
	$(MAKE) -f kernel/pi/Makefile BOARD=$(@:-shell=) image

run-pi5-shell:
	$(MAKE) -f kernel/pi/Makefile BOARD=$(if $(PI5_QEMU),pi5,xhci) run

test-pi5-shell:
	$(MAKE) -f kernel/pi/Makefile BOARD=pi5 test

$(LIB)/vm.a: $(VM) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/vm -o $@ $(VM)

GUEST := $(filter-out %_test.go,$(wildcard internal/guest/*.go))
$(LIB)/guest.a: $(GUEST) $(LIB)/netstack.a
	$(COMPILE) -p $(MODULE)/internal/guest -o $@ $(GUEST)

$(BUILD)/kernel.elf: $(LIB)/vm.a $(LIB)/netstack.a $(LIB)/guest.a $(LIB)/usb.a $(LIB)/sata.a $(LIB)/recovery.a $(LIB)/facts.a $(LIB)/terminal.a $(LIB)/display.a

$(LIB)/display.a: internal/display/display.go internal/display/surface.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/display -o $@ $(filter %.go,$^)

USB := $(filter-out %_test.go,$(wildcard internal/usb/*.go))
$(LIB)/usb.a: $(USB) $(LIB)/block.a
	$(COMPILE) -p $(MODULE)/internal/usb -o $@ $(USB)

$(LIB)/sata.a: internal/sata/sata.go $(LIB)/block.a
	$(COMPILE) -p $(MODULE)/internal/sata -o $@ $<

$(LIB)/terminal.a: internal/terminal/terminal.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/terminal -o $@ $<

$(BUILD)/kernel.elf: $(LIB)/update.a $(BUILD)/.version
$(LIB)/update.a: $(UPDATE) $(LIB)/fs.a $(LIB)/recovery.a
	$(COMPILE) -p $(MODULE)/internal/update -o $@ $(UPDATE)

$(BUILD)/.version: force | $(BUILD)
	@echo "$(VERSION)" | cmp -s - $@ || echo "$(VERSION)" > $@

$(LIB)/recovery.a: internal/recovery/recovery.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/recovery -o $@ $<

$(LIB)/facts.a: internal/facts/facts.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/facts -o $@ $<

ifeq ($(ARCH),arm64)
$(BUILD)/kernel.elf: $(LIB)/piboot.a $(LIB)/sdhci.a $(LIB)/health.a

$(LIB)/health.a: internal/health/health.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/health -o $@ $<

$(LIB)/sdhci.a: internal/sdhci/sdhci.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/sdhci -o $@ $<

PIBOOT := $(filter-out %_test.go,$(wildcard internal/piboot/*.go))
$(LIB)/piboot.a: $(PIBOOT) $(LIB)/fs.a
	$(COMPILE) -p $(MODULE)/internal/piboot -o $@ $(PIBOOT)
endif

$(BUILD)/boot.rom: kernel/amd64/reset.S cmd/bootrom/main.go $(BUILD)/kernel.elf
	$(AMD64_CC) -c $< -o $(BUILD)/reset.o
	go run ./cmd/bootrom $(BUILD)/reset.o $(BUILD)/kernel.elf $@

EFI_CC = $(AMD64_CC) -c -Os -ffreestanding -fno-stack-protector -mno-red-zone -mno-sse -fpic -fvisibility=hidden \
	-Wall -Wno-parentheses -Wno-microsoft -fshort-wchar
$(BUILD)/efi/EFI/BOOT/BOOTX64.EFI: kernel/amd64/efi.c kernel/amd64/efi.h cmd/efiimage/main.go $(BUILD)/kernel.elf $(BUILD)/nettool.elf
	mkdir -p $(@D)
	$(EFI_CC) -o $(BUILD)/efi.o $<
	go run ./cmd/efiimage $(BUILD)/efi.o $(BUILD)/kernel.elf $(BUILD)/nettool.elf $@

# The drive of a PC that starts by itself and takes updates.
.PHONY: pc
pc: $(BUILD)/capybara-pc.img
$(BUILD)/capybara-pc.img: kernel/amd64/choose.c kernel/amd64/efi.h $(IMAGE) $(BUILD)/efi/EFI/BOOT/BOOTX64.EFI
	$(EFI_CC) -o $(BUILD)/choose.o $<
	go run ./cmd/efiimage disk "$(VERSION)" $(BUILD)/choose.o $(BUILD)/efi/EFI/BOOT/BOOTX64.EFI $@

$(BUILD)/disk: cmd/disk/main.go internal/block/block.go $(FS) go.mod Makefile $(TOOLCHAIN)
	go build -trimpath -o $@ ./cmd/disk

# Only public CA certificates enter the image. Use the build machine's
# PEM bundle and Go's x509 verifier inside the guest.
$(BUILD)/nettool/roots.pem: force | $(BUILD)
	@test -f "$(CA_BUNDLE)" || { echo "Set CA_BUNDLE to a PEM root certificate bundle"; exit 1; }
	mkdir -p $(BUILD)/nettool
	awk '/^-----BEGIN CERTIFICATE-----/{p=1} p{print} /^-----END CERTIFICATE-----/{p=0}' "$(CA_BUNDLE)" > $@.tmp
	@grep -q '^-----END CERTIFICATE-----' $@.tmp || { echo "No certificates in CA_BUNDLE"; exit 1; }
	@cmp -s $@.tmp $@ && rm $@.tmp || mv $@.tmp $@

PASSWORD := $(filter-out %_test.go,$(wildcard internal/password/*.go))

# The pages of the web interface. Go embeds what npm builds.
PAGES := internal/web/dist/index.html.gz
WEB := $(filter-out %_test.go,$(wildcard internal/web/*.go)) $(PAGES)
.PHONY: web dev-web
web: $(PAGES)
web/node_modules/.package-lock.json: web/package.json web/package-lock.json
	npm --prefix web ci --no-fund --no-audit --loglevel=error
	@touch $@
$(PAGES): web/node_modules/.package-lock.json web/index.html web/tsconfig.json web/vite.config.ts $(wildcard web/src/* web/public/*)
	npm --prefix web run --silent build -- --logLevel warn

# Shows changes of the pages at once, with invented guests or, with CAPYBARA, on a machine.
dev-web: web
	@$(if $(CAPYBARA),,WEB_DEMO=127.0.0.1:9443 go test -run TestDemo -timeout 0 -v ./internal/web & trap "kill $$!" EXIT;) npm --prefix web run --silent dev

$(BUILD)/nettool.elf: guest/nettool.go guest/manager.go guest/update.go $(WEB) $(PASSWORD) $(GUEST) $(BUILD)/nettool/roots.pem $(FS) go.mod Makefile $(TOOLCHAIN)
	cp guest/nettool.go guest/manager.go guest/update.go $(BUILD)/nettool/
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $@.tmp $(addprefix $(BUILD)/nettool/,nettool.go manager.go update.go)
	# Keep one PEM bundle for nettool and native apps. The ELF loader
	# ignores bytes after the executable. See rootCertificates in kernel/info.go.
	cat $(BUILD)/nettool/roots.pem >>$@.tmp
	printf 'CABUNDLE%08d' $$(wc -c < $(BUILD)/nettool/roots.pem) >>$@.tmp
	@test $$(wc -c < $@.tmp) -le 16773120
	mv $@.tmp $@

# An existing disk never depends on build timestamps.
$(DISK): | $(BUILD)/disk
	$(BUILD)/disk create "$@" $(DISK_SIZE)

# Named source files use the sibling checkout's module and Go's build
# cache. The kernel and the host disk utility have no external modules.
BUILD_ABS := $(abspath $(BUILD))
ifeq ($(MMU),shadow)
QEMUFLAGS += -device loader,addr=0x41fff010,data=1,data-len=4
# Roomette then finds Capybara's shadow MMU and runs matching programs with it.
else ifneq ($(MMU),software)
$(error MMU must be software or shadow)
endif
ROOMETTE_GO := $(TARGET) go -C "$(ROOMETTE)" build -mod=readonly -trimpath
BUILD_GUEST := $(ROOMETTE_GO) -ldflags="-s -w"

GUEST_DIR := $(BUILD_ABS)/.guest
GUEST_SOURCES := "$(GUEST_DIR)/main.go" "$(GUEST_DIR)/ports.go"
# Roomette ships ARM64 BusyBox. Use Debian's static AMD64 binary for
# the x86 shell. The hash comes from trixie's signed package index.
ifeq ($(ARCH),amd64)
BUSYBOX_PACKAGE := busybox-static_1.37.0-6+b9_amd64.deb
BUSYBOX_SHA256 := 598a3fd92bdafc34cd81196b2952ad36e910e47a4ecf162f8ce5e8e262598e53
BUSYBOX_DEB ?= $(BUILD)/$(BUSYBOX_PACKAGE)
GUEST_SOURCES += "$(GUEST_DIR)/busybox_amd64.go"
$(BUILD)/$(BUSYBOX_PACKAGE): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		"https://deb.debian.org/debian/pool/main/b/busybox/$(BUSYBOX_PACKAGE)"
	mv "$@.tmp" "$@"

launcher: $(BUSYBOX_DEB)
endif

.PHONY: guest guest-debian roomette debian hello launcher distro
launcher: | $(BUILD)
	mkdir -p "$(GUEST_DIR)"
	cp guest/main.go guest/ports.go "$(GUEST_DIR)/"
ifeq ($(ARCH),amd64)
	@printf '%s  %s\n' "$(BUSYBOX_SHA256)" "$(BUSYBOX_DEB)" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	ar p "$(BUSYBOX_DEB)" data.tar.xz | tar -xJOf - ./usr/bin/busybox > "$(GUEST_DIR)/busybox"
	cp guest/busybox_amd64.go "$(GUEST_DIR)/"
endif

guest: launcher
	$(BUILD_GUEST) -o "$(BUILD_ABS)/roomette.elf" $(GUEST_SOURCES)

distro: launcher
	cp guest/debian.go "$(MOLA)/shell/assets/debian.erofs.zst" "$(GUEST_DIR)/"

guest-debian: distro
	$(BUILD_GUEST) -o "$(BUILD_ABS)/debian.elf" $(GUEST_SOURCES) "$(GUEST_DIR)/debian.go"

hello: | $(BUILD)
	$(ROOMETTE_GO) -ldflags="-s -w" -o "$(BUILD_ABS)/hello.elf" ./examples/hello

# Pass the executable as bytes, its size and a boot mode. Capybara loads
# its segments, schedules its threads and services its system calls.
guest_flags = -device loader,file=$(BUILD)/$(1).elf,addr=0x42000000,force-raw=on \
	-device loader,addr=0x41fff000,data=$$(wc -c < $(BUILD)/$(1).elf | tr -d ' '),data-len=4 \
	-device loader,addr=0x41fff004,data=$(2),data-len=4

# Match bootBusyBox and bootDebian in kernel/memory.go.
BOOT_BUSYBOX := 1
BOOT_DEBIAN := 2
roomette: BOOT_MODE=$(BOOT_BUSYBOX)
debian: BOOT_MODE=$(BOOT_DEBIAN)
roomette: guest
debian: guest-debian
roomette debian: all $(DISK)
	$(QEMU) $(QEMUFLAGS) $(call guest_flags,$@,$(BOOT_MODE)) $(DRIVE)

# A local display on QEMU's virt and microvm machines. A board gets its
# framebuffer from firmware and its input from USB.
QEMU_DISPLAY ?= $(if $(filter Darwin,$(shell uname -s)),cocoa,gtk)
VIRTIO_DISPLAY := -device virtio-gpu-device,xres=640,yres=480 -device virtio-keyboard-device -device virtio-mouse-device
# Playback is optional. Do not ask QEMU for a capture stream.
QEMU_AUDIO ?= $(firstword $(filter coreaudio pipewire pa alsa sdl,$(shell $(QEMU) -audiodev help 2>/dev/null)))
VIRTIO_SOUND = $(if $(filter-out none,$(QEMU_AUDIO)),$(findstring virtio-sound-device,$(shell $(QEMU) -device help 2>/dev/null)))
DISPLAY_AUDIO = $(if $(VIRTIO_SOUND),-audiodev $(QEMU_AUDIO)$(comma)id=effects -device virtio-sound-device$(comma)streams=1$(comma)audiodev=effects)
.PHONY: run-display
run-display: all $(DISK)
	$(QEMU) $(subst -display none,-display $(QEMU_DISPLAY),$(QEMUFLAGS)) $(VIRTIO_DISPLAY) $(DISPLAY_AUDIO) $(DRIVE)

# Linux Doom as a native application. Work on a copy, with the original
# engine, IWAD and persistent game disks outside version control.
DOOM_SRC ?= $(if $(wildcard .doom/linuxdoom-1.10),.doom,../doom)
IWAD ?= .doom/doom1.wad
DOOM_PORT ?= 8182
DOOM_CC ?= $(or $(realpath .doom/ziglang/zig),zig) cc -target $(if $(filter arm64,$(ARCH)),aarch64,x86_64)-linux-musl
DOOM_DISPLAY ?= local
DOOM_NAME = $(basename $(notdir $(lastword $(IWAD))))
ifeq ($(DOOM_DISPLAY),web)
DOOM_DIR := $(BUILD)/.doom-web
DOOM_ELF := $(BUILD)/doom-web.elf
DOOM_VM := guest/doom/web.vm
DOOM_DISK ?= .doom/$(ARCH)/$(DOOM_NAME).img
DOOM_TAGS := doom,doomweb
DOOM_TEST := TestDoom
else ifeq ($(DOOM_DISPLAY),local)
DOOM_DIR := $(BUILD)/.doom
DOOM_ELF := $(BUILD)/doom.elf
DOOM_VM := guest/doom/doom.vm
DOOM_DISK ?= .doom/$(ARCH)/$(DOOM_NAME)-local.img
DOOM_TAGS := doom
DOOM_TEST := TestDoomLocal
DOOM_DEVICES := $(VIRTIO_DISPLAY)
DOOM_SOUND = $(VIRTIO_SOUND)
else
$(error DOOM_DISPLAY must be local or web)
endif
DOOM_IMAGE = sh guest/doom/image.sh $(BUILD)/disk $(DOOM_ELF) "$(IWAD)"

.PHONY: doom-elf doom-image doom doom-web test-doom test-doom-web
doom-elf: | $(BUILD)
	@test -f "$(DOOM_SRC)/linuxdoom-1.10/d_main.c" || { echo 'Set DOOM_SRC to the id-Software/DOOM checkout. See docs/doom.md'; exit 1; }
	mkdir -p $(DOOM_DIR)
	cp "$(DOOM_SRC)"/linuxdoom-1.10/*.[ch] $(DOOM_DIR)/
	cd $(DOOM_DIR) && rm i_main.c i_net.c i_sound.c i_video.c
	patch -s -f -F 0 -d $(DOOM_DIR) -p1 < guest/doom/linuxdoom.patch
	cp guest/doom/*.[ch] guest/doom/*.go $(DOOM_DIR)/
ifeq ($(DOOM_DISPLAY),web)
	mkdir -p $(DOOM_DIR)/web
	cp guest/doom/web/* web/public/icon.svg $(DOOM_DIR)/web/
endif
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=1 CC="$(DOOM_CC)" \
		CGO_CFLAGS="-O2 -fcommon -fsigned-char -fwrapv -fno-strict-aliasing" \
		go build -tags $(DOOM_TAGS),netgo,osusergo -trimpath -ldflags="-s -w -linkmode=external -extldflags=-static" \
		-o $(DOOM_ELF) ./$(DOOM_DIR)

doom-image: doom-elf $(BUILD)/disk
	$(DOOM_IMAGE) "$(DOOM_DISK)" $(DOOM_VM)

doom-web test-doom-web:
	$(MAKE) DOOM_DISPLAY=web $(@:-web=)

ifeq ($(DOOM_DISPLAY)-$(NETWORK),web-off)
doom test-doom:
	@echo 'The browser display needs NETWORK=on'; exit 1
else
doom: doom-image
ifeq ($(DOOM_DISPLAY),web)
	@echo "Open http://127.0.0.1:$(DOOM_PORT)/ after Capybara starts doom."
	$(MAKE) run DISK="$(DOOM_DISK)" HOSTFWD="$(HOSTFWD)$(comma)hostfwd=tcp:127.0.0.1:$(DOOM_PORT)-:8182"
else
	$(MAKE) run-display DISK="$(DOOM_DISK)"
endif

test-doom: all doom-elf $(BUILD)/disk
	@set -e; tmp=$$(mktemp -d "$(BUILD_ABS)/test-doom.XXXXXX"); trap 'rm -rf "$$tmp"' EXIT; \
		$(DOOM_IMAGE) "$$tmp/doom.img" $(DOOM_VM); \
		$(TEST_ENV) TEST_DOOM="$$tmp/doom.img" TEST_IWAD="$(DOOM_NAME)" TEST_DOOM_SOUND="$(DOOM_SOUND)" QEMUFLAGS="$(QEMUFLAGS) $(DOOM_DEVICES)" \
		go test -tags=integration -run '^$(DOOM_TEST)$$' -count=1 -v ./test
endif

# One self-contained card boots on both boards. Tests use a fresh copy.
DOOM_CARD = $(PI)/capybara-$(DOOM_NAME).img
.PHONY: pi-doom test-doom-pi4 test-doom-pi5
ifeq ($(ARCH)-$(DOOM_DISPLAY)-$(NETWORK),arm64-local-on)
pi-doom: pi-base doom-elf $(BUILD)/disk
	$(DOOM_IMAGE) "$(DOOM_CARD)" $(DOOM_VM) $(PI)/capybara-base.img
	@echo "DOOM SD card image: $(DOOM_CARD)"

test-doom-pi4 test-doom-pi5: pi-base doom-elf $(BUILD)/disk
	@set -e; tmp=$$(mktemp -d "$(BUILD_ABS)/test-doom.XXXXXX"); trap 'rm -rf "$$tmp"' EXIT; \
		$(DOOM_IMAGE) "$$tmp/doom.img" $(DOOM_VM) $(PI)/capybara-base.img; \
		TEST_ARCH=arm64 TEST_CPUS=4 TEST_BOARD=$(@:test-doom-%=%) TEST_TIMEOUT=4m NETWORK=on TEST_IWAD="$(DOOM_NAME)" \
		QEMU="$(PI_QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" TEST_DOOM="$$tmp/doom.img" QEMUFLAGS="$(PI_MACHINE) $(PI_BOARD_FLAGS)" \
		go test -tags=integration -run '^TestDoomLocal$$' -count=1 -v ./test
else
pi-doom test-doom-pi4 test-doom-pi5:
	@echo 'The DOOM SD card uses ARCH=arm64 DOOM_DISPLAY=local NETWORK=on'; exit 1
endif

.PHONY: test test-roomette test-debian test-storage test-management test-addresses
TEST_ENV := TEST_ARCH=$(ARCH) TEST_DISK=$(DISK_DEVICE) TEST_CPUS=$(CPUS) QEMU="$(QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" NETWORK="$(NETWORK)"
test: all $(BUILD)/disk
	$(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)" go test -count=1 -tags=integration ./...

# A static Go application, without Roomette or an embedded Linux kernel.
NATIVE_GO ?= go
.PHONY: test-native
test-native: all $(BUILD)/disk
	$(TARGET) $(NATIVE_GO) build -trimpath -o $(BUILD)/native.elf test/native/main.go
	$(TEST_ENV) TEST_NATIVE="$(BUILD_ABS)/native.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestNative$$' -count=1 -v ./test

# Optional. Install the matching rust-std component with rustup target add.
RUSTC ?= rustc
RUST_TARGET := $(if $(filter arm64,$(ARCH)),aarch64,x86_64)-unknown-linux-musl
.PHONY: test-rust
test-rust: all $(BUILD)/disk
	$(RUSTC) --target $(RUST_TARGET) -C linker=rust-lld -C relocation-model=static -O -o $(BUILD)/rust.elf test/native/main.rs
	$(TEST_ENV) TEST_RUST="$(BUILD_ABS)/rust.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestRust$$' -count=1 -v ./test

# Supply a locally built static executable. The official musl archives
# still require a dynamic loader and a shared C++ runtime.
.PHONY: test-bun
test-bun: all $(BUILD)/disk
	@test -f "$(BUN_ELF)" || { echo 'Set BUN_ELF to a static Linux Bun executable'; exit 1; }
	$(TEST_ENV) TEST_BUN="$(abspath $(BUN_ELF))" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestBun$$' -count=1 -v ./test

test_guest = $(TEST_ENV) TEST_GUEST=$(1) TEST_MMU=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,$(1),$(2))" \
	go test -tags=integration -run ^TestGuest$$ -count=1 -v ./test

test-roomette: guest hello all $(BUILD)/disk
	$(call test_guest,hello,$(BOOT_BUSYBOX))
	$(call test_guest,roomette,$(BOOT_BUSYBOX))

test-debian: guest-debian all $(BUILD)/disk
	$(call test_guest,debian,$(BOOT_DEBIAN))

# The guest is on the disk. The boot loader supplies only the kernel.
test-storage: guest-debian all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/debian.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^(TestStorage|TestClones|TestPCWhole)$$' -count=1 -v ./test

test-management: guest-debian all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/debian.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^(TestManagement|TestWeb|TestNewPassword)$$' -count=1 -v ./test

# Guests with addresses of their own in QEMU's network.
test-addresses: guest all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/roomette.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run ^TestGuestAddresses$$ -count=1 -v ./test

# The PC's own drivers and boot path, and what depends on them.
.PHONY: test-pc
test-pc:
	$(MAKE) PLATFORM=pc test test-storage test-management test-addresses

# Updates of a PC that starts from its own drive. The boards of test-pi4 and
# test-pi5 have the same tests.
.PHONY: test-updates
test-updates: all pc $(BUILD)/disk
	$(TEST_ENV) TEST_UPDATE="$(BUILD_ABS)/capybara-pc" TEST_KERNEL="$(BUILD_ABS)/kernel.elf" QEMUFLAGS="$(subst $(EFI_STICK),,$(QEMUFLAGS))" \
		go test -tags=integration -run '$(or $(UPDATE_TESTS),^TestUpdate)' -count=1 -timeout=60m -v ./test

# Several guests at once, and a program that attacks the kernel.
.PHONY: test-processes
test-processes: guest all $(BUILD)/disk
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $(BUILD)/probe.elf test/process/probe.go test/process/$(ARCH).go
	$(TEST_ENV) TEST_GUEST=probe QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,probe,$(BOOT_BUSYBOX))" \
		go test -tags=integration -run '^(TestHostileProcess|TestHostileVolumes|TestCloneInUse|TestHostileNetwork|TestSlowDisk|TestParallelProcesses|TestProcessOnSeveralCPUs|TestTimeInProcess|TestRestart)$$' -count=1 -v ./test
	$(TEST_ENV) TEST_GUEST=roomette QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,roomette,$(BOOT_BUSYBOX))" \
		go test -tags=integration -run '^(TestTwoGuests|TestGuestCycles|TestGuestOnSeveralCPUs|TestTimeInGuest|TestCloneOnFullDisk|TestRestart)$$' -count=1 -v ./test

# Same Linux programs and image contents in both modes. Keep these
# binaries out of the interactive BusyBox and Debian images.
MMU_DIR := $(BUILD)/.mmu
$(MMU_DIR)/probe-%: test/mmu/probe.go Makefile $(TOOLCHAIN)
	mkdir -p $(MMU_DIR)
	GOOS=linux GOARCH=$* CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $@ $<

.PHONY: test-mmu test-mmu-mode
test-mmu:
	$(MAKE) NETWORK=off MMU=software test-mmu-mode
	$(MAKE) NETWORK=off MMU=shadow test-mmu-mode

# Roomette's own guest for code that changes while programs change sides.
.PHONY: newcode
newcode: | $(BUILD)
	mkdir -p $(MMU_DIR)
	$(ROOMETTE_GO) -o "$(BUILD_ABS)/.mmu/newcode" ./testdata/newcode

test-mmu-mode: all newcode $(MMU_DIR)/probe-arm64 $(MMU_DIR)/probe-amd64
	cp test/mmu/boot.go $(MMU_DIR)/
	$(BUILD_GUEST) -o "$(BUILD_ABS)/.mmu/$(MMU).elf" "$(BUILD_ABS)/.mmu/boot.go"
	$(TEST_ENV) TEST_MMU=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,.mmu/$(MMU),$(BOOT_BUSYBOX))" \
		go test -tags=integration -run TestGuestMMU -count=1 -v ./test

# Time the paths between a Linux program, Roomette and Capybara, and count
# the accesses to QEMU's devices. Select MMU=software or MMU=shadow.
BENCH_DIR := $(BUILD)/.bench/$(MMU)
.PHONY: bench
bench: all
	mkdir -p $(BENCH_DIR)
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $(BENCH_DIR)/probe test/bench/probe.go
	cp test/bench/boot.go $(BENCH_DIR)/
	$(BUILD_GUEST) -o "$(BUILD_ABS)/.bench/$(MMU).elf" "$(BUILD_ABS)/.bench/$(MMU)/boot.go"
	$(TEST_ENV) TEST_BENCH=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,.bench/$(MMU),$(BOOT_BUSYBOX))" \
		go test -tags=integration -run TestGuestBench -count=1 -v ./test
