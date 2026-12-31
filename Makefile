.DEFAULT_GOAL := all
# microvm and virt are QEMU's own machines. PLATFORM=pc is one that starts
# through UEFI and has its devices on PCI: a PC, or with ARCH=arm64 a server.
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
# Never reuse a diagnostic image for an ordinary boot, even on a
# filesystem where two consecutive builds have the same timestamp.
PC_MLX5 ?= off
ifeq ($(PLATFORM)-$(PC_MLX5),pc-on)
BUILD := $(BUILD)/mlx5
else ifeq ($(PLATFORM)-$(PC_MLX5),pc-check)
BUILD := $(BUILD)/mlx5-check
else ifeq ($(PLATFORM)-$(PC_MLX5),pc-info)
BUILD := $(BUILD)/mlx5-info
else ifneq ($(PC_MLX5),off)
$(error PC_MLX5 must be off, or on/check/info with PLATFORM=pc)
endif
DISK ?= data.img
# Size of a new disk in MiB. Its file only takes the space that is used.
DISK_SIZE ?= 65536
comma := ,
space := $(subst ,, )
LINUX_RUN := $(filter run-linux test-linux,$(MAKECMDGOALS))
NETWORK ?= $(if $(LINUX_RUN),off,on)
WINDOWS_PORT ?= 15901
WINDOWS_RUN := $(filter run-windows test-windows,$(MAKECMDGOALS))
ifneq ($(WINDOWS_RUN),)
MEMORY ?= 7168
endif
ifneq ($(LINUX_RUN),)
# The console and single vCPU can share one CPU. The AMD64 kernel
# starts at the 1 GiB mark and needs some space above that.
MEMORY ?= $(if $(filter arm64,$(ARCH)),1024,1280)
CPUS ?= 1
endif
# RAM of the virtual machine in MiB. Leave space for Capybara and Roomette
# beside a 1 GiB container, including an unpacked image in memory.
MEMORY ?= 2048
CPUS ?= $(if $(filter arm64,$(ARCH)),4,2)
CA_BUNDLE ?= $(firstword $(wildcard /etc/ssl/certs/ca-certificates.crt /opt/homebrew/etc/ca-certificates/cert.pem /usr/local/etc/ca-certificates/cert.pem /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem))
ROOMETTE ?= ../roomette
MOLA ?= ../mola
# Optional. Without this checkout there is no guest for containers.
TIMMY ?= ../timmy
WITH_TIMMY := $(wildcard $(TIMMY)/go.mod)
# Each machine has two images: base with the shell alone, and default with these
# guests too. The number has a bit for each, see bootGuests in kernel/memory.go.
GUEST_NAMES := mola$(if $(WITH_TIMMY),$(comma)timmy)
GUEST_BITS := $(if $(WITH_TIMMY),3,1)

# Optional directory with static tools for the same CPU, which make host-tools
# builds. The default images of a Pi and of a PC then start Zsh, and share the
# launcher's place in the image with it.
HOST_TOOLS ?=
override HOST_TOOLS := $(strip $(HOST_TOOLS))
$(foreach old,PI_TOOLS PC_TOOLS,$(if $(strip $($(old))),$(error $(old) is HOST_TOOLS now)))
BOOT_GUESTS := $(BUILD)/$(if $(HOST_TOOLS),programs.bin,guests.elf)
TELL_TOOLS := $(if $(HOST_TOOLS),echo "With Zsh and the host tools from $(HOST_TOOLS)",\
	echo "Without Zsh and the yellow console. For these: make host-tools$(comma) then add HOST_TOOLS=$(BUILD)/host-tools/bin")

# Optional Raspberry Pi drivers. Keep the USB-C power port and unrecognised
# USB devices untouched unless the image is explicitly built for them.
PI_USB_C ?= off
PI_WIFI ?= off

KERNEL_DIR := kernel
KERNEL := $(filter-out %_test.go %_$(OTHER_ARCH).go,$(wildcard kernel/*.go))
ifeq ($(ARCH)-$(PI_USB_C),arm64-on)
KERNEL := $(filter-out kernel/dwc2_disabled.go,$(KERNEL))
else ifeq ($(PI_USB_C),off)
KERNEL := $(filter-out kernel/dwc2_arm64.go,$(KERNEL))
else
$(error PI_USB_C must be off, or on with ARCH=arm64)
endif
KERNEL := $(filter-out kernel/mlx5_%.go,$(KERNEL))
ifeq ($(PC_MLX5),off)
KERNEL += kernel/mlx5_disabled.go
else ifeq ($(PC_MLX5),on)
KERNEL += kernel/mlx5_pci.go kernel/mlx5_network.go
else ifeq ($(PC_MLX5),info)
KERNEL += kernel/mlx5_pci.go kernel/mlx5_info.go
else
KERNEL += kernel/mlx5_pci.go kernel/mlx5_check.go
endif
ifeq ($(ARCH)-$(PI_WIFI),arm64-on)
KERNEL := $(filter-out kernel/wifi_disabled.go,$(KERNEL))
KERNEL_PACKAGES += math/bits unicode/utf8
else ifeq ($(PI_WIFI),off)
KERNEL := $(filter-out kernel/wifi_arm64.go,$(KERNEL))
else
$(error PI_WIFI must be off, or on with ARCH=arm64)
endif
ASM := kernel/boot_$(ARCH).s kernel/user_$(ARCH).s kernel/vdso_$(ARCH).s kernel/hyp_$(ARCH).s
TEXT_ADDR := 0x40020000
KERNEL += $(addprefix kernel/pi/,font.go xhci.go xhci_device.go)
ifeq ($(ARCH),arm64)
# The same kernel runs on a Raspberry Pi. cmd/piimage fills the page before it.
KERNEL += kernel/pi/rp1.go kernel/pi/pcie.go
ASM += kernel/pi_arm64.s
TEXT_ADDR := 0x40021000
endif
# The build date is where a machine without a clock starts, and no time server
# may set an earlier one.
KERNEL_LDFLAGS = -X main.built=$${SOURCE_DATE_EPOCH:-$$(date +%s)} -X main.version=$(VERSION)
# What an update shows: the date of the commit and its name, and a mark if
# somebody has changed files since.
VERSION ?= $(or $(shell git log -1 --format=%cs-%h --abbrev=9 2>/dev/null)$(if $(shell git status --porcelain --untracked-files=no 2>/dev/null),-changed),unknown)
include kernel/go.mk
LAYOUT := internal/bootlayout/layout.go
KERNEL_LIMIT := $(shell awk '$$1 == "const" && $$2 == "KernelLimit" {print $$4}' $(LAYOUT))
AS += -D KERNEL_LIMIT=$(KERNEL_LIMIT)
$(BUILD)/boot_$(ARCH).o: $(LAYOUT)
$(LIB)/bootlayout.a: $(LAYOUT) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/bootlayout -o $@ $<
$(BUILD)/kernel.elf: $(LIB)/bootlayout.a
UPDATE := $(filter-out %_test.go,$(wildcard internal/update/*.go))
# What the tools for images need.
RECOVERY := $(filter-out %_test.go,$(wildcard internal/recovery/*.go))
IMAGE := $(filter-out %_test.go,$(wildcard internal/bootimage/*.go)) $(LAYOUT) $(UPDATE) $(RECOVERY)
VM := internal/vm/regions.go internal/vm/elf.go internal/vm/cpu.go internal/vm/shadow.go internal/vm/frames.go internal/vm/x86.go

HOST := $(shell uname -sm)
ifeq ($(ARCH),arm64)
QEMU ?= qemu-system-aarch64
BOOT := $(BUILD)/kernel.elf
BOOTFLAGS := -m $(MEMORY) -kernel $(BOOT)
# Only the VM targets need nested virtualization. Ordinary virt and Pi
# boots continue to work on machines that cannot expose EL2.
EL2 ?= $(if $(filter test-kvm,$(MAKECMDGOALS))$(WINDOWS_RUN)$(LINUX_RUN),on,off)
TEST_HYPERVISOR := $(EL2)
# The kernel is started with a GICv3, which KVM cannot offer on a host that has
# a GICv2, such as a Raspberry Pi 4 or 5.
HOST_KVM = $(shell test -r /dev/kvm -a -w /dev/kvm && ! grep -qwE 'GICv2|GIC-[0-9]' /proc/interrupts && echo +kvm)
ifeq ($(HOST),Darwin arm64)
ACCEL ?= hvf
else ifeq ($(HOST)$(HOST_KVM),Linux aarch64+kvm)
ACCEL ?= kvm
else
ACCEL ?= tcg
endif
ifneq ($(filter hvf kvm,$(ACCEL)),)
MACHINE := -accel $(ACCEL) -machine virt,gic-version=3$(if $(filter on,$(EL2)),$(comma)virtualization=on) -cpu host -device loader,addr=0x41fff00c,data=3,data-len=4
else ifeq ($(ACCEL),tcg)
ifneq ($(filter on,$(EL2))$(filter pc,$(PLATFORM)),)
MACHINE := -accel tcg -machine virt,gic-version=3$(if $(filter on,$(EL2)),$(comma)virtualization=on) -cpu cortex-a76 -device loader,addr=0x41fff00c,data=3,data-len=4
else
MACHINE := -accel tcg -machine virt,gic-version=2 -cpu cortex-a72
endif
else
$(error ARM64 supports ACCEL=tcg, ACCEL=hvf on Apple silicon or ACCEL=kvm on ARM64 Linux)
endif
ifeq ($(PLATFORM),pc)
EFI_CODE ?= $(firstword $(wildcard /opt/homebrew/share/qemu/edk2-aarch64-code.fd /usr/local/share/qemu/edk2-aarch64-code.fd /usr/share/AAVMF/AAVMF_CODE.fd /usr/share/edk2/aarch64/QEMU_EFI-pflash.raw))
BOOT := $(BUILD)/efi/EFI/BOOT/BOOTAA64.EFI
MEMORY := 4096
MACHINE += -nodefaults
endif
else
QEMU ?= qemu-system-x86_64
AMD64_CC ?= clang -target x86_64-unknown-none-elf
SVM ?= on
TEST_HYPERVISOR := $(SVM)
BOOT := $(BUILD)/boot.rom
BOOTFLAGS := -m $(MEMORY) -bios $(BOOT) -device loader,file=$(BUILD)/kernel.elf
ifeq ($(HOST)$(shell test -r /dev/kvm -a -w /dev/kvm && echo +kvm),Linux x86_64+kvm)
ACCEL ?= $(if $(filter qemu,$(PLATFORM))$(LINUX_RUN)$(filter test-kvm,$(MAKECMDGOALS)),kvm,tcg)
else
ACCEL ?= tcg
endif
ifeq ($(ACCEL),tcg)
MACHINE := -accel tcg -cpu max$(if $(filter off,$(SVM)),$(comma)svm=off)
else ifeq ($(ACCEL),kvm)
MACHINE := -accel kvm -cpu host
else
$(error AMD64 supports ACCEL=tcg or ACCEL=kvm on an x86-64 KVM host)
endif
ifeq ($(PLATFORM),pc)
# A PC that boots through UEFI, with an NVMe drive and an Intel 82574L.
EFI_CODE ?= $(firstword $(wildcard /opt/homebrew/share/qemu/edk2-x86_64-code.fd /usr/local/share/qemu/edk2-x86_64-code.fd /usr/share/OVMF/OVMF_CODE_4M.fd /usr/share/OVMF/OVMF_CODE.fd /usr/share/edk2/x64/OVMF_CODE.4m.fd))
BOOT := $(BUILD)/efi/EFI/BOOT/BOOTX64.EFI
MEMORY := 4096
MACHINE += -machine q35 -nodefaults
else
MACHINE += -machine microvm,pic=on,pit=on,rtc=on,isa-serial=on,acpi=on -nodefaults
endif
endif
# Direct execution pays where the CPU is a real one. The UEFI loader always
# turns it on.
MMU ?= $(if $(filter qemu-hvf qemu-kvm pc-%,$(PLATFORM)-$(ACCEL)),shadow,software)
ifeq ($(PLATFORM)-$(MMU),pc-software)
$(error PLATFORM=pc supports MMU=shadow only)
endif
ifeq ($(PLATFORM),pc)
# The firmware starts from a disk that the kernel does not know, so that it
# leaves the tests alone.
EFI_STICK := -drive if=none,id=efi,format=raw,readonly=on,file=fat:$(BUILD)/efi -device virtio-blk-pci,drive=efi,bootindex=0
QEMUFLAGS := $(MACHINE) -m $(MEMORY) -smp $(CPUS) -display none \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-drive if=pflash,unit=0,format=raw,readonly=on,file=$(EFI_CODE) $(EFI_STICK) \
	$(if $(filter arm64,$(ARCH)),-device virtio-rng-pci)
else
# The loader writes the boot information at the end of the first
# 32 MiB above 0x40000000. Only virt starts its RAM at that address.
BOOT_RAM := $(if $(filter arm64,$(ARCH)),32,1056)
ifeq ($(shell test "$(MEMORY)" -ge $(BOOT_RAM) 2>/dev/null && echo yes),)
$(error The $(ARCH) QEMU loader needs MEMORY of at least $(BOOT_RAM) MiB)
endif
QEMUFLAGS := $(MACHINE) $(BOOTFLAGS) -display none \
	-device loader,addr=0x41fff014,data=$(MEMORY),data-len=4 \
	-smp $(CPUS) -device loader,addr=0x41fff018,data=$(CPUS),data-len=4 \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-global virtio-mmio.force-legacy=false -device virtio-rng-device
endif
ifeq ($(NETWORK),on)
NETTOOL := $(BUILD)/nettool.elf
# Ports of this computer's loopback interface that lead to Capybara.
SSH_PORT ?=
FORWARD ?=
UDP_FORWARD ?=
hostfwd = $(comma)hostfwd=$(1):127.0.0.1:$(2)-:$(3)
HOSTFWD := $(subst $(space),,\
    $(if $(WINDOWS_RUN),$(call hostfwd,tcp,$(WINDOWS_PORT),5901))\
    $(if $(SSH_PORT),$(call hostfwd,tcp,$(SSH_PORT),22))\
    $(foreach p,$(FORWARD),$(call hostfwd,tcp,$(p),$(p)))\
    $(foreach p,$(UDP_FORWARD),$(call hostfwd,udp,$(p),$(p))))
QEMUFLAGS += -netdev user,id=net0,net=10.0.2.0/24,host=10.0.2.2,dns=10.0.2.3,ipv6=off$(HOSTFWD)
ifeq ($(PLATFORM),pc)
NIC ?= $(if $(filter arm64,$(ARCH)),virtio-net-pci,e1000e)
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

.PHONY: all run run-base clean
.DELETE_ON_ERROR:
all: $(BOOT) $(NETTOOL) check-size

# The kernel, with its zeroed data, ends where its page tables begin. See
# kernel/mmu.go.
.PHONY: check-size
check-size: $(BUILD)/kernel.elf
	@end=$$(go tool nm $< | awk '$$3 == "runtime.end" { print "0x" $$1 }'); \
	test -n "$$end" || { echo "missing runtime.end in $<"; exit 1; }; \
	test "$$((end))" -le "$$(($(KERNEL_LIMIT)))" || { echo "kernel ends at $$end, page tables start at $(KERNEL_LIMIT)"; exit 1; }

run: all guests $(DISK)
	$(QEMU) $(DEFAULT_FLAGS) $(DRIVE)

run-base: all $(DISK)
	$(QEMU) $(QEMUFLAGS) $(DRIVE)

clean:
ifneq ($(wildcard build/vm/windows.img build/vm/windows-net.img),)
	@echo "Keeping Windows installations under build/vm/"
	find build -mindepth 1 ! -path build/vm ! -path build/vm/windows.img ! -path build/vm/windows-net.img -delete
else
	rm -rf build
endif

# Cards for a Raspberry Pi 4 or 5. The firmware of a Pi 4 has to be on the card.
# It may be distributed for use on a Raspberry Pi, with its licence.
PI := build/pi
PI_FIRMWARE := $(PI)/firmware-1.20260915
PI_FIRMWARE_URL := https://raw.githubusercontent.com/raspberrypi/firmware/1.20260915/boot
.PHONY: pi pi-base pi-default
pi: pi-base pi-default
ifneq ($(ARCH),arm64)
pi-base pi-default:
	@echo "A Raspberry Pi needs ARCH=arm64"; exit 1
else
pi-base: PI_GUESTS :=
pi-default: $(BOOT_GUESTS)
pi-default: PI_GUESTS := $(GUEST_NAMES) $(BOOT_GUESTS) $(if $(HOST_TOOLS),$(wildcard $(HOST_TOOLS)/NOTICE.txt))
pi-base pi-default: all $(BUILD)/piimage $(addprefix $(PI_FIRMWARE)/,start4.elf fixup4.dat broadcom.txt)
	$(BUILD)/piimage card "$(VERSION)" $(BUILD)/kernel.elf $(BUILD)/nettool.elf $(PI_FIRMWARE) $(PI)/capybara-$(@:pi-%=%).img $(PI_GUESTS)
	@echo "SD card image: $(PI)/capybara-$(@:pi-%=%).img"
	@$(if $(filter pi-default,$@),$(TELL_TOOLS),:)

# The boards as far as QEMU has them. Only a modified one has a Pi 5, see
# docs/raspberry-pi.md. The firmware is not part of this.
PI5_QEMU ?=
PI_IMAGE ?= default
PI_CARD = $(PI)/capybara-$(PI_IMAGE)
PI_NIC := -nic user,id=net0,net=10.0.2.0/24,host=10.0.2.2,dns=10.0.2.3,ipv6=off$(HOSTFWD)
PI_FLAGS = -smp 4 -display none -chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none $(PI_NIC) -kernel $(PI_CARD)/kernel8.img
run-pi4 test-pi4 bench-media-pi4 bench-net-pi4: PI_QEMU := qemu-system-aarch64
run-pi4 test-pi4 bench-media-pi4 bench-net-pi4: PI_MACHINE := -M raspi4b
run-pi5 test-pi5 bench-net-pi5: PI_QEMU = $(or $(PI5_QEMU),$(error set PI5_QEMU to a QEMU with a raspi5b machine))
# The firmware of a real board leaves the link to RP1 down.
run-pi5 test-pi5 bench-net-pi5: PI_MACHINE := -M raspi5b,pcie2-preinit=off -m 4G
# PI_DISK=nvme has the tests of the storage use a drive on the PCIe connector,
# and PI_DISK=usb a USB disk.
PI_DISK ?=
PI_TESTS ?= TestBoard.*|TestCRUD|TestDirectories|TestLongFileAfterPowerLoss|TestNetwork|TestTime|TestStorage|TestManagement|TestVolumeTransfers|TestComposeRemote|TestTimmyLogin|TestSSH.*|TestCrash|TestHang|TestGuestAddresses|TestTemperature|TestPowerButton|TestUpdate.*
ifneq ($(HOST_TOOLS),)
PI_TESTS := $(PI_TESTS)|TestHostShellUSB$(if $(PI_PREVIOUS),|TestHostShellUpdate)
endif
.PHONY: run-pi4 run-pi5 test-pi4 test-pi5
run-pi4 run-pi5: pi-$(PI_IMAGE) $(BUILD)/disk
	@test -f $(PI_CARD)-run.img || { cp $(PI_CARD).img $(PI_CARD)-run.img && $(BUILD)/disk grow $(PI_CARD)-run.img 8192; }
	$(PI_QEMU) $(PI_MACHINE) $(PI_FLAGS) -drive if=sd,format=raw,file=$(PI_CARD)-run.img

test-pi4 test-pi5: PI_IMAGE := base
test-pi4 test-pi5: pi guest-mola $(BUILD)/disk $(BUILD)/busybox-native
	TEST_PI_USB_C=$(PI_USB_C) TEST_PI_WIFI=$(PI_WIFI) TEST_ARCH=arm64 TEST_CPUS=4 TEST_TIMEOUT=$(or $(TEST_TIMEOUT),6m) TEST_BOARD=$(@:test-%=%) TEST_DISK=$(PI_DISK) TEST_CARDS="$(CURDIR)/$(PI)" TEST_IMAGE="$(BUILD_ABS)/mola.elf" TEST_BUSYBOX="$(BUILD_ABS)/busybox-native" NETWORK=on \
		TEST_UPDATE="$(CURDIR)/$(PI_CARD)" TEST_KERNEL="$(BUILD_ABS)/kernel.elf" \
		TEST_HOST_SHELL=$(if $(HOST_TOOLS),1) TEST_HOST_PREVIOUS="$(PI_PREVIOUS)" TEST_HOST_UPDATE="$(if $(PI_PREVIOUS),$(CURDIR)/$(PI)/capybara-default.update)" \
		QEMU="$(PI_QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" QEMUFLAGS="$(PI_MACHINE) $(PI_FLAGS)" \
		go test -tags=integration -run '^($(PI_TESTS))$$' -count=1 -timeout=$(if $(TEST_LONG),120m,75m) -v ./test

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

ifneq ($(PC_MLX5),off)
MLX5 := $(filter-out %_test.go,$(wildcard internal/mlx5/*.go))
$(BUILD)/kernel.elf: $(LIB)/mlx5.a
$(LIB)/mlx5.a: $(MLX5) $(LIB)/buffer.a $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/mlx5 -o $@ $(MLX5)
endif

$(LIB)/vm.a: $(VM) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/vm -o $@ $(VM)

GUEST := $(filter-out %_test.go,$(wildcard internal/guest/*.go))
$(LIB)/guest.a: $(GUEST) $(LIB)/netstack.a
	$(COMPILE) -p $(MODULE)/internal/guest -o $@ $(GUEST)

$(LIB)/hostboot.a: internal/hostboot/bundle.go $(LIB)/checksum.a
	$(COMPILE) -p $(MODULE)/internal/hostboot -o $@ $<

$(BUILD)/kernel.elf: $(LIB)/hostboot.a $(LIB)/vm.a $(LIB)/netstack.a $(LIB)/guest.a $(LIB)/usb.a $(LIB)/sata.a $(LIB)/recovery.a $(LIB)/facts.a $(LIB)/terminal.a $(LIB)/input.a
ifeq ($(ARCH)-$(PI_WIFI),arm64-on)
$(BUILD)/kernel.elf: $(LIB)/wifi.a $(LIB)/wifi/rtl8188.a
endif

WIFI := $(filter-out %_test.go,$(wildcard internal/wifi/*.go))
$(LIB)/wifi.a: $(WIFI) $(STDLIB) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/wifi -o $@ $(WIFI)

RTL8188 := $(filter-out %_test.go,$(wildcard internal/wifi/rtl8188/*.go))
$(LIB)/wifi/rtl8188.a: $(RTL8188) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	mkdir -p $(@D)
	$(COMPILE) -p $(MODULE)/internal/wifi/rtl8188 -o $@ $(RTL8188)

USB := $(filter-out %_test.go,$(wildcard internal/usb/*.go))
$(LIB)/usb.a: $(USB) $(LIB)/block.a
	$(COMPILE) -p $(MODULE)/internal/usb -o $@ $(USB)

$(LIB)/sata.a: internal/sata/sata.go $(LIB)/block.a
	$(COMPILE) -p $(MODULE)/internal/sata -o $@ $<

TERMINAL := $(filter-out %_test.go,$(wildcard internal/terminal/*.go))
$(LIB)/terminal.a: $(TERMINAL) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/terminal -o $@ $(TERMINAL)
INPUT := $(filter-out %_test.go,$(wildcard internal/input/*.go))
$(LIB)/input.a: $(INPUT) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/input -o $@ $(INPUT)

$(BUILD)/kernel.elf: $(LIB)/update.a $(BUILD)/.version
$(LIB)/update.a: $(UPDATE) $(LIB)/fs.a $(LIB)/recovery.a
	$(COMPILE) -p $(MODULE)/internal/update -o $@ $(UPDATE)

$(BUILD)/.version: force | $(BUILD)
	@echo "$(VERSION) $(PI_USB_C) $(PI_WIFI)" | cmp -s - $@ || echo "$(VERSION) $(PI_USB_C) $(PI_WIFI)" > $@

$(LIB)/recovery.a: $(RECOVERY) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/recovery -o $@ $(RECOVERY)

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

BUILD_EFI = mkdir -p $(@D); $(EFI_CC) -o $(BUILD)/efi.o kernel/efi/efi.c; \
	go run ./cmd/efiimage $(BUILD)/efi.o $(BUILD)/kernel.elf $(BUILD)/nettool.elf $@
EFI_CPU = $(if $(filter arm64,$(ARCH)),$(ARM64_CC) -mgeneral-regs-only -mcmodel=tiny -mstrict-align -fno-jump-tables,$(AMD64_CC) -mno-red-zone -mno-sse)
ARM64_CC ?= clang -target aarch64-unknown-none-elf
EFI_CC = $(EFI_CPU) -c -Os -ffreestanding -fno-stack-protector -fpic -fvisibility=hidden \
	-Wall -Wno-parentheses -Wno-microsoft -fshort-wchar
EFI_NAME := $(if $(filter arm64,$(ARCH)),BOOTAA64,BOOTX64).EFI
EFI_BASE := $(BUILD)/efi/EFI/BOOT/$(EFI_NAME)
EFI_DEFAULT := $(BUILD)/efi-default/EFI/BOOT/$(EFI_NAME)
EFI_SOURCES := $(wildcard kernel/efi/efi.? kernel/efi/start_*.h)
$(EFI_BASE) $(EFI_DEFAULT): $(EFI_SOURCES) cmd/efiimage/main.go $(IMAGE) $(BUILD)/kernel.elf $(BUILD)/nettool.elf
$(EFI_BASE):
	$(BUILD_EFI)
# Always, since HOST_TOOLS may be another than for the image that is there.
$(EFI_DEFAULT): guests $(BOOT_GUESTS)
	$(BUILD_EFI) $(GUEST_NAMES) $(BOOT_GUESTS)
	@$(TELL_TOOLS)

# The drive of a PC that starts by itself and takes updates.
.PHONY: pc pc-base pc-default
pc: pc-base pc-default
ifeq ($(ARCH),arm64)
pc-base pc-default:
	@echo "Only an x86-64 PC has an image of a disk. For ARM64, build $(EFI_DEFAULT)"; exit 1
else
pc-base pc-default: pc-%: $(BUILD)/capybara-pc-%.img
endif
$(BUILD)/capybara-pc-base.img: $(EFI_BASE)
$(BUILD)/capybara-pc-default.img: $(EFI_DEFAULT)
$(BUILD)/capybara-pc-base.img $(BUILD)/capybara-pc-default.img: kernel/efi/choose.c kernel/efi/efi.h $(IMAGE)
	$(EFI_CC) -o $(BUILD)/choose.o kernel/efi/choose.c
	go run ./cmd/efiimage disk "$(VERSION)" $(BUILD)/choose.o $(filter %.EFI,$^) $@

$(BUILD)/disk: $(filter-out %_test.go,$(wildcard cmd/disk/*.go)) $(BLOCK) $(FS) $(CHECKSUM) $(VM) go.mod Makefile $(TOOLCHAIN)
	go build -trimpath -o $@ ./cmd/disk

# Only public CA certificates enter the image. Use the build machine's
# PEM bundle and Go's x509 verifier inside the guest.
$(BUILD)/nettool/roots.pem: force | $(BUILD)
	@test -f "$(CA_BUNDLE)" || { echo "Set CA_BUNDLE to a PEM root certificate bundle"; exit 1; }
	mkdir -p $(BUILD)/nettool
	awk '/^-----BEGIN CERTIFICATE-----/{p=1} p{print} /^-----END CERTIFICATE-----/{p=0}' "$(CA_BUNDLE)" > $@.tmp
	@grep -q '^-----END CERTIFICATE-----' $@.tmp || { echo "No certificates in CA_BUNDLE"; exit 1; }
	@cmp -s $@.tmp $@ && rm $@.tmp || mv $@.tmp $@

NETTOOL_SOURCES := $(addprefix $(BUILD)/nettool/,nettool.go manager.go ssh.go web.go mole.go cloud.go update.go)
PASSWORD := $(filter-out %_test.go,$(wildcard internal/password/*.go)) $(WIFI)

MANAGEMENT := internal/hostboot/bundle.go $(RECOVERY) $(filter-out %_test.go,$(wildcard internal/status/*.go internal/files/*.go internal/console/*.go internal/sshd/*.go internal/web/*.go internal/mole/*.go internal/cloud/*.go internal/shell/*.go)) $(wildcard internal/web/ui/*)

$(BUILD)/nettool.elf: guest/nettool.go guest/manager.go guest/ssh.go guest/web.go guest/mole.go guest/cloud.go guest/update.go $(MANAGEMENT) $(PASSWORD) $(GUEST) $(BUILD)/nettool/roots.pem $(FS) $(CHECKSUM) go.mod go.sum Makefile $(TOOLCHAIN)
	cp guest/nettool.go guest/manager.go guest/ssh.go guest/web.go guest/mole.go guest/cloud.go guest/update.go $(BUILD)/nettool/
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $@.tmp $(NETTOOL_SOURCES)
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
SHADOW_FLAG := -device loader,addr=0x41fff010,data=1,data-len=4
ifeq ($(MMU),shadow)
ifneq ($(PLATFORM),pc)
QEMUFLAGS += $(SHADOW_FLAG)
endif
# Roomette then finds Capybara's shadow MMU and runs matching programs with it.
else ifneq ($(MMU),software)
$(error MMU must be software or shadow)
endif
ROOMETTE_GO := $(TARGET) go -C "$(ROOMETTE)" build -mod=readonly -trimpath
BUILD_GUEST := $(ROOMETTE_GO) -ldflags="-s -w"

GUEST_DIR := $(BUILD_ABS)/.guest
GUEST_SOURCES := "$(GUEST_DIR)/main.go" "$(GUEST_DIR)/ports.go"

# The launcher and the kernel share internal/guest for parsing commands and
# settings. Timmy supplies the registry client and uses the same Roomette as Mola.
GUEST_MODULES := $(CURDIR) $(abspath $(ROOMETTE)) $(if $(WITH_TIMMY),$(abspath $(TIMMY)))

.PHONY: guests guest-mola guest-timmy hello launcher vet-guests

launcher: | $(BUILD)
	mkdir -p "$(GUEST_DIR)"
	cp guest/main.go guest/ports.go guest/mola.go "$(GUEST_DIR)/"
	cp "$(MOLA)/shell/assets/debian-$(ARCH).erofs.zst" "$(GUEST_DIR)/debian.erofs.zst"
	$(if $(WITH_TIMMY),cp guest/timmy.go guest/login.go guest/share.go guest/compose.go guest/services.go guest/exec.go "$(TIMMY)/cli/exec.sh" "$(GUEST_DIR)/")
	$(if $(WITH_TIMMY),cp "$(TIMMY)/cli/assets/guest-$(ARCH).erofs.zst" "$(GUEST_DIR)/guest.erofs.zst")
	printf 'go %s\nuse (\n' "$$(awk '$$1 == "go" { print $$2 }' "$(if $(WITH_TIMMY),$(TIMMY),$(ROOMETTE))/go.mod")" >"$(GUEST_DIR)/go.work"
	printf '\t"%s"\n' $(foreach dir,$(GUEST_MODULES),"$(dir)") >>"$(GUEST_DIR)/go.work"
	echo ')' >>"$(GUEST_DIR)/go.work"

guest-mola guests vet-guests: GUEST_SOURCES += "$(GUEST_DIR)/mola.go"
ifneq ($(WITH_TIMMY),)
guest-timmy guests vet-guests: GUEST_SOURCES += "$(GUEST_DIR)/timmy.go" "$(GUEST_DIR)/login.go" "$(GUEST_DIR)/share.go" "$(GUEST_DIR)/compose.go" "$(GUEST_DIR)/services.go" "$(GUEST_DIR)/exec.go"
endif
# The bundled guests and their BSS can exceed the low 128 MiB ELF window.
# Link in the user range above the devices, with room for both ELF headers.
guest-mola $(if $(WITH_TIMMY),guest-timmy) guests: launcher
	GOWORK="$(GUEST_DIR)/go.work" $(TARGET) go build -trimpath -ldflags="-s -w -T 0x10001000" \
		-o "$(BUILD_ABS)/$(@:guest-%=%).elf" $(GUEST_SOURCES)

# The launcher and management binaries are built from named files.
# Their build constraints exclude them from go vet ./...
vet-guests: launcher $(BUILD)/nettool.elf
	GOWORK="$(GUEST_DIR)/go.work" $(TARGET) go vet $(GUEST_SOURCES)
	$(TARGET) go vet $(NETTOOL_SOURCES)

hello: | $(BUILD)
	$(ROOMETTE_GO) -ldflags="-s -w" -o "$(BUILD_ABS)/hello.elf" ./examples/hello

# Pass the executable as bytes, its size and the guests that it has. Capybara
# loads its segments, schedules its threads and services its system calls. The
# firmware of a PC loads one file with everything.
guests_flags = $(call program_flags,$(BUILD)/$(1).elf,$(2))
program_flags = -device loader,file=$(1),addr=0x42000000,force-raw=on \
	-device loader,addr=0x41fff000,data=$$(wc -c < $(1) | tr -d ' '),data-len=4 \
	-device loader,addr=0x41fff030,data=$(2),data-len=4
ifeq ($(PLATFORM),pc)
run test-timmy test-compose test-ssh test-postgres test-nginx: $(EFI_DEFAULT)
DEFAULT_FLAGS = $(subst fat:$(BUILD)/efi,fat:$(BUILD)/efi-default,$(QEMUFLAGS))
else
DEFAULT_FLAGS = $(QEMUFLAGS) $(call guests_flags,guests,$(GUEST_BITS))
endif

# In tests, one guest starts in place of the shell: 1 is Mola and 2 is Timmy.
BOOT_MOLA := 1
guest_flags = $(call guests_flags,$(1),$(if $(filter guests,$(1)),$(GUEST_BITS),$(2))) -device loader,addr=0x41fff004,data=$(2),data-len=4

.PHONY: test test-mola test-timmy test-storage test-management test-addresses
TEST_ENV := TEST_ARCH=$(ARCH) TEST_DISK=$(DISK_DEVICE) TEST_CPUS=$(CPUS) QEMU="$(QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" NETWORK="$(NETWORK)"
test: all $(BUILD)/disk
	$(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)" go test -count=1 -tags=integration ./...

$(BUILD)/guests.elf: guests
$(BUILD)/programs.bin: guests $(BUILD)/piimage
	$(BUILD)/piimage tools $(BUILD)/guests.elf "$(HOST_TOOLS)" $@
$(BUILD)/piimage: $(filter-out %_test.go,$(wildcard cmd/piimage/*.go)) internal/hostboot/bundle.go $(VM) $(IMAGE) $(FS) $(CHECKSUM) $(BLOCK) go.mod $(TOOLCHAIN) | $(BUILD)
	go build -trimpath -o $@ ./cmd/piimage

.PHONY: host-tools test-host-shell
host-tools: $(BUILD)/disk
	HOST_ARCH=$(if $(filter amd64,$(ARCH)),x86_64,aarch64) DISK_TOOL="$(BUILD_ABS)/disk" bash tools/host-shell/build.sh

ifeq ($(HOST_TOOLS),)
test-host-shell:
	@echo "Set HOST_TOOLS to the directory with the static host tools"; exit 1
else ifneq ($(filter pc-amd64 pc-arm64 qemu-arm64,$(PLATFORM)-$(ARCH)),)
test-host-shell: HOST_SHELL_FLAGS = $(if $(filter pc,$(PLATFORM)),$(DEFAULT_FLAGS),$(QEMUFLAGS) $(call program_flags,$(BOOT_GUESTS),$(GUEST_BITS)))
test-host-shell: all $(BUILD)/disk $(if $(filter pc,$(PLATFORM)),$(EFI_DEFAULT),$(BOOT_GUESTS))
	$(TEST_ENV) TEST_HOST_SHELL=1 QEMUFLAGS="$(HOST_SHELL_FLAGS)" \
		go test -count=1 -timeout 4m -tags=integration -v -run '^TestHostShell$$' ./test
else
test-host-shell:
	@echo "The host tools require ARCH=arm64 or PLATFORM=pc"; exit 1
endif

# The same verified workload over a memory device and an xHCI USB disk.
MEDIA_RUNS ?= 1
.PHONY: bench-media bench-media-ram bench-media-pc bench-media-pi4
bench-media: bench-media-ram
	$(MAKE) PLATFORM=pc bench-media-pc

bench-media-ram:
	$(SIMD_ENV) MEDIA_RAM_RUNS=$(MEDIA_RUNS) go test -run '^TestMediaThroughput$$' -count=1 -v ./internal/media

bench-media-pc: all $(BUILD)/disk
	$(TEST_ENV) TEST_MEDIA_BENCH=1 QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -count=$(MEDIA_RUNS) -v -run '^TestBoardExternalFiles$$' ./test

bench-media-pi4: PI_IMAGE := base
bench-media-pi4: pi-base $(BUILD)/disk
	TEST_ARCH=arm64 TEST_CPUS=4 TEST_BOARD=pi4 TEST_CARDS="$(CURDIR)/$(PI)" NETWORK=on TEST_MEDIA_BENCH=1 \
		QEMU="$(PI_QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" QEMUFLAGS="$(PI_MACHINE) $(PI_FLAGS)" \
		go test -tags=integration -count=$(MEDIA_RUNS) -v -run '^TestBoardExternalFiles$$' ./test

# Independent formatters and checkers run on temporary files in the
# container. The normal Go tests use compact copies of formatter images.
.PHONY: test-media test-media-apfs test-media-apfs-native
test-media-apfs:
	sh test/media/check-apfs.sh

test-media-apfs-native:
	sh test/media/check-apfs.sh --native

MEDIA_ARCH := $(shell go env GOHOSTARCH)
test-media:
	mkdir -p build
	CGO_ENABLED=0 GOOS=linux GOARCH=$(MEDIA_ARCH) go test -c -o build/media.test ./internal/media
	docker build --platform linux/$(MEDIA_ARCH) -t capybara-media-test:local test/media
	docker run --rm --platform linux/$(MEDIA_ARCH) --network none --read-only --tmpfs /tmp:size=768m \
		--mount type=bind,src="$(CURDIR)/build/media.test",dst=/media.test,readonly capybara-media-test:local

# A static Go application, without Roomette or an embedded Linux kernel.
NATIVE_GO ?= go
.PHONY: test-native native-test-program
native-test-program: all
	$(TARGET) $(NATIVE_GO) build -trimpath -o $(BUILD)/native.elf test/native/main.go

test-native: native-test-program $(BUILD)/disk
	$(TEST_ENV) TEST_NATIVE="$(BUILD_ABS)/native.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestNative(Console|Grow|ReadCache|Writeback)?$$' -count=1 -v ./test

# What a desktop needs from the kernel. The program also runs on Linux.
.PHONY: test-desktop-abi
test-desktop-abi: all $(BUILD)/disk
	$(TARGET) $(NATIVE_GO) build -trimpath -o $(BUILD)/desktop-abi.elf ./test/desktop
	$(TEST_ENV) TEST_DESKTOP="$(BUILD_ABS)/desktop-abi.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDesktop(ABI|Display)$$' -count=1 -v ./test

# A desktop with a terminal and the Scout browser. All of them are ordinary
# Linux programs, in modules of their own, see desktop/. The same volume
# serves a card for a Pi and QEMU.
DESKTOP := $(BUILD)/desktop
DESKTOP_MIB ?= 256
DESKTOP_PROGRAMS := $(DESKTOP)/compositor $(DESKTOP)/terminal $(DESKTOP)/scout
DESKTOP_APPLETS := sh ash cat chmod clear cp cut date dd df dirname du echo env expr false \
	find grep head hexdump kill less ln ls mkdir more mv nc printenv ps pwd rm rmdir sed \
	seq sleep sort stat stty tail tar tee test top touch tr true uname uniq vi wc wget which xargs yes
.PHONY: FORCE
$(DESKTOP)/compositor: DESKTOP_MAIN := cmd/desktop
$(DESKTOP)/terminal: DESKTOP_MAIN := apps/terminal
$(DESKTOP)/scout: DESKTOP_MAIN := apps/scout
$(DESKTOP_PROGRAMS): FORCE
	@mkdir -p $(@D)
	cd desktop/$(DESKTOP_MAIN) && $(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o "$(BUILD_ABS)/desktop/$(@F)" .

.PHONY: desktop desktop-disk run-desktop
desktop: $(DESKTOP)/files.img
$(DESKTOP)/files.img: $(DESKTOP_PROGRAMS) $(NATIVE_BUSYBOX) $(BUILD)/disk $(wildcard desktop/files/*)
	rm -rf $(DESKTOP)/root "$@"
	mkdir -p $(DESKTOP)/root/bin $(DESKTOP)/root/usr/share/applications $(DESKTOP)/root/home
	cp $(DESKTOP)/terminal $(DESKTOP)/scout $(DESKTOP)/root/bin/
	cp $(NATIVE_BUSYBOX) $(DESKTOP)/root/bin/busybox
	for name in $(DESKTOP_APPLETS); do ln -s busybox $(DESKTOP)/root/bin/$$name; done
	cp desktop/files/*.desktop $(DESKTOP)/root/usr/share/applications/
	$(BUILD)/disk --native create "$@" $(DESKTOP_MIB) $(DESKTOP)/root

# A disk or card starts the desktop by itself. Making it again discards what
# was in it.
DESKTOP_DISK_MIB ?= 2048
define desktop_volumes
	$(BUILD)/disk import-image "$(1)" desktop $(DESKTOP)/compositor
	$(BUILD)/disk import "$(1)" desktop-files $(DESKTOP)/files.img
	$(BUILD)/disk put "$(1)" desktop/files/desktop.vm desktop.vm
endef
desktop-disk: $(DESKTOP)/files.img
	rm -f $(DESKTOP)/disk.img
	$(BUILD)/disk create $(DESKTOP)/disk.img $(DESKTOP_DISK_MIB)
	$(call desktop_volumes,$(DESKTOP)/disk.img)

# Somebody uses the whole desktop, see also test-desktop-abi.
.PHONY: test-desktop
test-desktop: all $(DESKTOP)/files.img
	cd desktop && go vet ./... && go test ./...
	cd desktop/apps/scout && go vet . && go test .
	$(TEST_ENV) TEST_DESKTOP_FILES="$(BUILD_ABS)/desktop" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDesktop$$' -count=1 -v ./test

# The GPU of QEMU needs a window with OpenGL or, for egl-headless, a GPU of this
# computer. Under Xvfb, sdl,gl=on does it without either.
GPU_DISPLAY ?= egl-headless
.PHONY: test-desktop-gpu
test-desktop-gpu: all $(BUILD)/disk
	cd desktop && $(TARGET) $(NATIVE_GO) test -c -trimpath -o "$(BUILD_ABS)/desktop-gpu.elf" ./render
	$(TEST_ENV) TEST_DESKTOP_GPU="$(BUILD_ABS)/desktop-gpu.elf" TEST_DISPLAY="$(GPU_DISPLAY)" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDesktopGPU$$' -count=1 -v ./test

# DESKTOP_WINDOW takes what QEMU calls a display, such as gtk, cocoa or vnc=:1.
# Otherwise QEMU chooses. DESKTOP_GPU=on needs a window with OpenGL.
DESKTOP_GPU ?=
DESKTOP_WINDOW ?= $(if $(DESKTOP_GPU),gtk$(comma)gl=on)
DESKTOP_SCREEN ?= 1440x900
DESKTOP_FLAGS = $(subst -display none,$(DESKTOP_WINDOW:%=-display %),$(QEMUFLAGS)) $(if $(filter pc,$(PLATFORM)),\
	-device VGA$(comma)xres=$(DESKTOP_SIZE_X)$(comma)yres=$(DESKTOP_SIZE_Y) -device qemu-xhci -device usb-kbd -device usb-tablet,\
	-device virtio-gpu$(if $(DESKTOP_GPU),-gl)-device$(comma)xres=$(DESKTOP_SIZE_X)$(comma)yres=$(DESKTOP_SIZE_Y) -device virtio-keyboard-device -device virtio-tablet-device)
DESKTOP_SIZE_X = $(firstword $(subst x, ,$(DESKTOP_SCREEN)))
DESKTOP_SIZE_Y = $(lastword $(subst x, ,$(DESKTOP_SCREEN)))
run-desktop: all
	@test -f $(DESKTOP)/disk.img || $(MAKE) desktop-disk
	$(QEMU) $(DESKTOP_FLAGS) $(subst "$(DISK)","$(DESKTOP)/disk.img",$(DRIVE))

.PHONY: desktop-card
desktop-card: pi-base $(DESKTOP)/files.img
	cp $(PI)/capybara-base.img $(PI)/capybara-desktop.img
	$(BUILD)/disk grow $(PI)/capybara-desktop.img $(DESKTOP_DISK_MIB)
	$(call desktop_volumes,$(PI)/capybara-desktop.img)
	@echo "SD card image: $(PI)/capybara-desktop.img"

# The same for a PC, on a USB stick or its own drive.
.PHONY: desktop-pc
ifeq ($(PLATFORM)-$(ARCH),pc-amd64)
desktop-pc: pc-base $(DESKTOP)/files.img
	cp $(BUILD)/capybara-pc-base.img $(BUILD)/capybara-pc-desktop.img
	$(BUILD)/disk grow $(BUILD)/capybara-pc-desktop.img $(DESKTOP_DISK_MIB)
	$(call desktop_volumes,$(BUILD)/capybara-pc-desktop.img)
	@echo "Image of a drive or USB stick: $(BUILD)/capybara-pc-desktop.img"
else
desktop-pc:
	$(MAKE) PLATFORM=pc ARCH=amd64 $@
endif

SCALE_RUNS ?= 1
.PHONY: test-scale bench-scale
test-scale: all $(BUILD)/disk
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o $(BUILD)/scale.elf test/native/scale.go
	$(TEST_ENV) TEST_SCALE="$(BUILD_ABS)/scale.elf" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestNativeScale$$' -count=$(SCALE_RUNS) -v ./test

bench-scale: all $(BUILD)/disk
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w$(if $(SCALE_CALL), -X main.singleCall=$(SCALE_CALL))" -o $(BUILD)/scalebench.elf test/bench/scale.go
	$(TEST_ENV) TEST_SCALEBENCH="$(BUILD_ABS)/scalebench.elf" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestScaleThroughput$$' -count=$(SCALE_RUNS) -v ./test

.PHONY: bench-memory
bench-memory: all $(BUILD)/disk
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o $(BUILD)/memorybench.elf test/bench/memory.go
	$(TEST_ENV) TEST_MEMORYBENCH="$(BUILD_ABS)/memorybench.elf" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestMemoryThroughput$$' -count=$(SCALE_RUNS) -v ./test

.PHONY: bench-futex
bench-futex: all $(BUILD)/disk
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o $(BUILD)/futexbench.elf test/bench/futex.go
	$(TEST_ENV) TEST_FUTEXBENCH="$(BUILD_ABS)/futexbench.elf" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestFutexThroughput$$' -count=$(SCALE_RUNS) -v ./test

# A real SQLite client. Each measurement also checks crash recovery.
SQLITE_ELF ?= $(BUILD)/sqlite
$(BUILD)/sqlite: test/bench/sqlite/main.c test/bench/sqlite/Dockerfile
	docker buildx build --platform linux/$(ARCH) --output type=local,dest=$(BUILD) test/bench/sqlite

.PHONY: test-sqlite bench-sqlite
test-sqlite bench-sqlite: all $(BUILD)/disk $(SQLITE_ELF)
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	$(TEST_ENV) TEST_SQLITE="$(abspath $(SQLITE_ELF))" TEST_WRITEBACK="$(WRITEBACK)" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestSQLite$$' -count=$(SCALE_RUNS) -timeout=30m -v ./test

.PHONY: bench-rewrite
bench-rewrite: all $(BUILD)/disk
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o $(BUILD)/rewritebench.elf test/bench/rewrite.go
	$(TEST_ENV) TEST_REWRITEBENCH="$(BUILD_ABS)/rewritebench.elf" TEST_WRITEBACK="$(WRITEBACK)" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestRewriteThroughput$$' -count=$(SCALE_RUNS) -v ./test

.PHONY: bench-stdlib
bench-stdlib: all $(BUILD)/disk
	@test "$(SCALE_RUNS)" -gt 0 || { echo "SCALE_RUNS must be positive"; exit 1; }
	mkdir -p $(BUILD)/go-bench
	$(TARGET) $(NATIVE_GO) test -c -trimpath -ldflags="-s -w" -o $(BUILD)/go-bench/ runtime sync net
	$(TEST_ENV) TEST_GO_BENCH="$(BUILD_ABS)/go-bench" QEMUFLAGS="$(QEMUFLAGS)" TEST_TIMEOUT=3m \
		go test -tags=integration -run '^TestStandardBenchmarks$$' -count=$(SCALE_RUNS) -timeout=35m -v ./test

PIPE_RUNS ?= 1
.PHONY: bench-pipe
bench-pipe: all $(BUILD)/disk
	@test "$(PIPE_RUNS)" -gt 0 || { echo "PIPE_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o $(BUILD)/pipebench.elf test/bench/pipe.go
	$(TEST_ENV) TEST_PIPEBENCH="$(BUILD_ABS)/pipebench.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestPipeThroughput$$' -count=$(PIPE_RUNS) -v ./test

# Take the host's loopback path through QEMU, or connect two NICs directly.
NET_MIB ?= 64
NET_RUNS ?= 1
NET_STREAMS ?= 4
NET_PINGS ?= 0
NET_RATE ?= 0
NET_DELAY_US ?= 350
NET_QUEUE ?= 64
.PHONY: bench-net bench-net-pair bench-net-pi4 bench-net-pi5
bench-net bench-net-pair: NET_ENV = $(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)"
bench-net-pi4 bench-net-pi5: PI_IMAGE := base
bench-net-pi4 bench-net-pi5: pi-base
bench-net-pi4 bench-net-pi5: NET_ENV = TEST_ARCH=arm64 TEST_CPUS=4 TEST_BOARD=$(@:bench-net-%=%) \
	TEST_CARDS="$(CURDIR)/$(PI)" NETWORK=on QEMU="$(PI_QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" QEMUFLAGS="$(PI_MACHINE) $(PI_FLAGS)"
bench-net bench-net-pair bench-net-pi4 bench-net-pi5: all $(BUILD)/disk
	@test "$(NETWORK)" = on || { echo "Network benchmarks require NETWORK=on"; exit 1; }
	@test "$(NET_RUNS)" -gt 0 || { echo "NET_RUNS must be positive"; exit 1; }
	$(TARGET) $(NATIVE_GO) build -trimpath -ldflags="-s -w" -o $(BUILD)/netbench.elf ./test/netbench
	$(NET_ENV) TEST_NETBENCH="$(BUILD_ABS)/netbench.elf" TEST_NET_MIB=$(NET_MIB) NET_STREAMS=$(NET_STREAMS) NET_PINGS=$(NET_PINGS) \
		NET_DELAY_US=$(NET_DELAY_US) NET_QUEUE=$(NET_QUEUE) \
		TEST_NET_PAIR=$(if $(filter bench-net-pair,$@),on,off) TEST_NET_RATE=$(NET_RATE) TEST_TIMEOUT=5m TEST_LONG=1 \
		go test -tags=integration -run '^TestNetworkThroughput$$' -count=$(NET_RUNS) -timeout=30m -v ./test

$(BUILD)/kvm.elf: test/kvm/Dockerfile test/kvm/main.c test/kvm/guest.S test/kvm/amd64.c
	docker buildx build --platform linux/$(ARCH) --output type=local,dest=$(BUILD) test/kvm
	touch "$@"

.PHONY: test-kvm
test-kvm: all $(BUILD)/disk $(BUILD)/kvm.elf
	$(TEST_ENV) TEST_KVM="$(BUILD_ABS)/kvm.elf" TEST_HYPERVISOR="$(TEST_HYPERVISOR)" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestKVM$$' -count=1 -v ./test

# One VirtIO console. The native VMM contains the boot payload.
LINUX_ELF := $(BUILD)/linux/linux.elf
LINUX_DISK := $(BUILD)/linux/demo.img
LINUX_TEST_COUNT ?= 1
$(LINUX_ELF): $(filter-out tools/linux/linux.vm,$(wildcard tools/linux/*))
	docker buildx build --platform linux/$(ARCH) --target vm --output type=local,dest=$(@D) tools/linux
	touch $@

$(LINUX_DISK): $(LINUX_ELF) $(BUILD)/disk tools/linux/linux.vm
	$(BUILD)/disk create "$@.tmp" 64
	$(BUILD)/disk import-image "$@.tmp" program "$(LINUX_ELF)"
	$(BUILD)/disk put "$@.tmp" tools/linux/linux.vm linux.vm
	mv "$@.tmp" "$@"

.PHONY: linux-demo run-linux test-linux
linux-demo: $(LINUX_DISK)
run-linux: all $(LINUX_DISK)
	@echo 'Outer $(ARCH) CPU uses QEMU $(ACCEL)$(if $(filter tcg,$(ACCEL)), (software emulation),). Guest CPU runs through Capybara /dev/kvm.'
	@echo 'At the Capybara prompt type "attach linux". Exit the guest shell to shut it down.'
	$(QEMU) $(QEMUFLAGS) -snapshot -drive if=none,id=d0,format=raw,file="$(LINUX_DISK)" -device $(DISK_DEVICE),drive=d0

test-linux: all $(BUILD)/disk $(LINUX_ELF)
	@echo 'Testing Linux on $(ARCH) with outer QEMU $(ACCEL), $(CPUS) CPU(s) and $(MEMORY) MiB'
	$(TEST_ENV) TEST_LINUX="$(BUILD_ABS)/linux/linux.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestLinuxGuest$$' -count=$(LINUX_TEST_COUNT) -v ./test

# Bochs can expose Intel VMX on a development machine without an Intel CPU.
ifeq ($(origin BOCHS),undefined)
BOCHS := build/amd64/bochs-host/bochs
$(BOCHS): test/kvm/bochs/build.sh
	sh $< $@
test-vmx: $(BOCHS)
endif
.PHONY: test-vmx
test-vmx:
	$(MAKE) ARCH=amd64 build/amd64/disk build/amd64/kvm.elf build/amd64/linux/linux.elf
	$(MAKE) -f test/kvm/bochs/Makefile ARCH=amd64 build/amd64/bochs/boot.rom
	python3 test/kvm/bochs/run.py "$(BOCHS)"

# A native VMM runs in Capybara. The outer QEMU exposes EL2 through HVF.
# Keep the persistent machine out of the build tree. Tests get a separate
# installer disk and write only to a temporary outer QEMU snapshot.
WINDOWS_STORAGE ?= nvme
WINDOWS_BOOT ?= auto
WINDOWS_TEST_DISK = build/vm/setup-$(WINDOWS_STORAGE)$(if $(VIRTIO_ISO),-net).img
WINDOWS_DISK ?= $(if $(filter test-windows,$(MAKECMDGOALS)),$(WINDOWS_TEST_DISK),windows.img)
WINDOWS_SOURCE ?= $(firstword $(wildcard build/vm/windows-net.img build/vm/windows.img))
QEMU_SOURCE := build/vm/release/qemu-10.1.5.tar.xz
$(QEMU_SOURCE):
	mkdir -p $(@D)
	curl -fL --retry 3 --proto '=https' -o "$@.tmp" "https://download.qemu.org/$(@F)"
	mv "$@.tmp" "$@"

.PHONY: windows-vmm windows-demo run-windows test-windows view-windows test-windows-viewer
windows-vmm: $(QEMU_SOURCE)
	docker buildx build --platform linux/arm64 --build-context release=build/vm/release \
		--output type=local,dest=build/vm/vmm tools/windows

windows-demo: $(BUILD)/disk
	@test "$(ARCH)" = arm64 || { echo 'windows-demo requires ARCH=arm64'; exit 1; }
	@test -f "$(WINDOWS_ISO)" || { echo 'Set WINDOWS_ISO to the Windows 11 ARM64 ISO'; exit 1; }
	@test ! -e "$(WINDOWS_DISK)" || { echo 'Disk exists. Use run-windows or a fresh WINDOWS_DISK.'; exit 1; }
	$(MAKE) windows-vmm
	sh tools/windows/image.sh "$(WINDOWS_DISK)" "$(WINDOWS_ISO)" "$(VIRTIO_ISO)" "$(WINDOWS_STORAGE)"

.PHONY: windows-upgrade
windows-upgrade: $(BUILD)/disk
	@test "$(ARCH)" = arm64 || { echo 'windows-upgrade requires ARCH=arm64'; exit 1; }
	@test -f "$(WINDOWS_SOURCE)" || { echo 'Set WINDOWS_SOURCE to a shut down Windows disk'; exit 1; }
	@test ! -e "$(WINDOWS_DISK)" || { echo 'Choose a fresh WINDOWS_DISK.'; exit 1; }
	$(MAKE) windows-vmm
	sh tools/windows/image.sh "$(WINDOWS_DISK)" "" "$(VIRTIO_ISO)" "" "$(WINDOWS_SOURCE)"

# The guest VNC server uses RFB None on loopback. macOS Screen Sharing
# can prompt for a password even when the server offers no such option.
WINDOWS_VIEWER ?= on
VIEWER_BIN := build/vm/windows-viewer
VIEWER_CC := clang -fobjc-arc -Wall -Wextra -O2 -framework Cocoa
$(VIEWER_BIN): tools/windows/viewer.m
	@mkdir -p $(@D)
	$(VIEWER_CC) -o $@.tmp $<
	mv $@.tmp $@

build/vm/viewer-test: tools/windows/viewer_test.m tools/windows/viewer.m
	@mkdir -p $(@D)
	$(VIEWER_CC) -o $@ $<

test-windows-viewer: build/vm/viewer-test
	$<
	python3 -B tools/windows/run_test.py

view-windows: $(VIEWER_BIN)
	python3 tools/windows/run.py --port $(WINDOWS_PORT) --viewer $(VIEWER_BIN)

ifeq ($(WINDOWS_VIEWER)/$(ACCEL),on/hvf)
run-windows: $(VIEWER_BIN)
run-windows: VIEWER_FLAGS := --viewer $(VIEWER_BIN)
endif
run-windows test-windows: all $(BUILD)/disk
	@test "$(ARCH)/$(ACCEL)/$(EL2)/$(NETWORK)" = arm64/hvf/on/on || \
		{ echo 'The Windows demo requires ARM64 HVF with EL2=on and NETWORK=on'; exit 1; }
	@if ! test -f "$(WINDOWS_DISK)"; then \
		if test "$@" = run-windows && test -z "$(WINDOWS_ISO)" && test -f "$(WINDOWS_SOURCE)"; then \
			$(MAKE) windows-upgrade WINDOWS_DISK="$(WINDOWS_DISK)"; \
		else \
			$(MAKE) windows-demo WINDOWS_DISK="$(WINDOWS_DISK)"; \
		fi; \
	fi
	python3 tools/windows/run.py --port $(WINDOWS_PORT) --machine "$(WINDOWS_DISK)" --boot $(WINDOWS_BOOT) \
		$(if $(filter test-windows,$@),--test build/vm/setup.png,$(VIEWER_FLAGS)) -- \
		$(QEMU) $(QEMUFLAGS) $(if $(filter test-windows,$@),-snapshot) \
		-drive if=none,id=d0,format=raw,file="$(WINDOWS_DISK)" -device virtio-blk-device,drive=d0

# Optional. Install the matching rust-std component with rustup target add.
RUSTC ?= rustc
RUST_TARGET := $(if $(filter arm64,$(ARCH)),aarch64,x86_64)-unknown-linux-musl
RUST_BUILD = $(RUSTC) --target $(RUST_TARGET) -C linker=rust-lld -O
.PHONY: test-rust
test-rust: native-test-program $(BUILD)/disk
	$(RUST_BUILD) -o $(BUILD)/rust.elf test/native/main.rs
	$(TEST_ENV) TEST_RUST="$(BUILD_ABS)/rust.elf" TEST_NATIVE="$(BUILD_ABS)/native.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestRust$$' -count=1 -v ./test

$(BUILD)/rust-dynamic/main: test/native/rust.Dockerfile test/native/main.rs
	docker buildx build --platform linux/$(ARCH) -f $< --output type=local,dest="$(@D)" test/native
	touch "$@"

.PHONY: test-rust-dynamic
test-rust-dynamic: native-test-program $(BUILD)/disk $(BUILD)/rust-dynamic/main
	$(TEST_ENV) TEST_RUST="$(BUILD_ABS)/rust-dynamic/main" TEST_RUST_ROOT="$(BUILD_ABS)/rust-dynamic/root" \
		TEST_NATIVE="$(BUILD_ABS)/native.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestRust$$' -count=1 -v ./test

# A static BusyBox: Debian's for AMD64, whose hash comes from trixie's signed
# package index, and a musl build for ARM64. BUSYBOX_ELF can supply either
# binary locally.
NATIVE_BUSYBOX := $(or $(BUSYBOX_ELF),$(BUILD)/busybox-native)
ifeq ($(ARCH),amd64)
BUSYBOX_PACKAGE := busybox-static_1.37.0-6+b9_amd64.deb
BUSYBOX_SHA256 := 598a3fd92bdafc34cd81196b2952ad36e910e47a4ecf162f8ce5e8e262598e53
BUSYBOX_DEB ?= $(BUILD)/$(BUSYBOX_PACKAGE)
$(BUILD)/$(BUSYBOX_PACKAGE): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		"https://deb.debian.org/debian/pool/main/b/busybox/$(BUSYBOX_PACKAGE)"
	mv "$@.tmp" "$@"

$(BUILD)/busybox-native: $(BUSYBOX_DEB) Makefile | $(BUILD)
	@printf '%s  %s\n' "$(BUSYBOX_SHA256)" "$(BUSYBOX_DEB)" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	ar p "$(BUSYBOX_DEB)" data.tar.xz | tar -xJOf - ./usr/bin/busybox > "$@.tmp"
	chmod 755 "$@.tmp" && mv "$@.tmp" "$@"
endif
ifeq ($(ARCH),arm64)
BUSYBOX_APK := busybox-static-1.38.0-r13.apk
$(BUILD)/$(BUSYBOX_APK): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		https://dl-cdn.alpinelinux.org/alpine/v3.25/main/aarch64/$(BUSYBOX_APK)
	mv "$@.tmp" "$@"

$(BUILD)/busybox-native: $(BUILD)/$(BUSYBOX_APK) Makefile | $(BUILD)
	@printf '%s  %s\n' 7b67f19e3bda637873475a1e7073c6f5e380ec34e12065865c58b9e308afdbcb "$<" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	tar -xzOf "$<" bin/busybox.static > "$@.tmp"
	chmod 755 "$@.tmp" && mv "$@.tmp" "$@"
endif

.PHONY: test-busybox
test-busybox: all $(BUILD)/disk $(NATIVE_BUSYBOX)
	$(TEST_ENV) TEST_BUSYBOX="$(abspath $(NATIVE_BUSYBOX))" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestBusyBox$$' -count=1 -v ./test

# Supplying a prebuilt fixture directory skips the container build.
LIBC ?= musl
ifndef DYNAMIC_DIR
DYNAMIC_DIR := $(BUILD)/dynamic-$(LIBC)
$(DYNAMIC_DIR)/pie: $(wildcard test/native/dynamic/*)
	@case "$(LIBC)" in musl|glibc) ;; *) echo "Use LIBC=musl or glibc"; exit 1 ;; esac
	docker buildx build --platform linux/$(ARCH) --build-arg LIBC=$(LIBC) \
		--output type=local,dest="$(DYNAMIC_DIR)" test/native/dynamic
	touch "$@"
endif
# A pure Go PIE still uses an interpreter. Use the same path with either
# fixture so the tests do not depend on the build host's default libc.
GO_PIE_FLAGS := -buildmode=pie -ldflags="-I /lib/loader.so"
.PHONY: test-dynamic
test-dynamic: all $(BUILD)/disk $(DYNAMIC_DIR)/pie
	$(TARGET) $(NATIVE_GO) build -trimpath $(GO_PIE_FLAGS) -o "$(BUILD)/native-pie.elf" test/native/main.go
	$(TEST_ENV) TEST_DYNAMIC="$(abspath $(DYNAMIC_DIR))" TEST_GO_PIE="$(BUILD_ABS)/native-pie.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDynamic$$' -count=1 -v ./test

# Build each demo beside its destination. The final link installs only a
# finished disk and never replaces an existing one, even on concurrent runs.
demo_start = set -e; tmp=$$(mktemp -d "$@.XXXXXXXX"); trap 'rm -rf "$$tmp"' EXIT; \
	$(BUILD)/disk check-image "$(2)" $(ARCH); \
	$(BUILD)/disk create "$$tmp/disk" $(1); \
	$(BUILD)/disk import-image "$$tmp/disk" program "$(2)"
demo_finish = $(BUILD)/disk import "$$tmp/disk" $(2) "$(3)"; \
	$(BUILD)/disk put "$$tmp/disk" test/native/$(1)/$(1).vm $(1).vm; \
	ln "$$tmp/disk" "$@"

# The pinned +static distribution includes its C extensions. Keep Python
# and its standard library out of the regular kernel and guest builds.
CPYTHON := $(BUILD)/cpython
DUCKDB_ELF ?= build/duckdb/duckdb-$(ARCH)-static
ifeq ($(WITH_DUCKDB),1)
PYTHON_LIBRARY := $(CPYTHON)/duckdb.img
PYTHON_DISK ?= $(BUILD)/python-duckdb-demo.img
else
PYTHON_LIBRARY := $(CPYTHON)/library.img
PYTHON_DISK ?= $(BUILD)/python-demo.img
endif
$(CPYTHON)/library.img: test/native/python/pack.py $(BUILD)/disk
	python3 $< $(ARCH) $(CPYTHON)
	rm -f "$@.tmp"
	$(BUILD)/disk create "$@.tmp" 64
	set -e; for dir in install install/lib install/lib/python3.15 install/lib/python3.15/lib-dynload; do \
		$(BUILD)/disk --native mkdir "$@.tmp" "$$dir"; done
	$(BUILD)/disk --native put "$@.tmp" $(CPYTHON)/python315.zip install/lib/python315.zip
	$(BUILD)/disk --native put "$@.tmp" $(CPYTHON)/os.py install/lib/python3.15/os.py
	@if test -f $(CPYTHON)/dumb; then set -e; \
		$(BUILD)/disk --native mkdir "$@.tmp" install/terminfo; \
		$(BUILD)/disk --native mkdir "$@.tmp" install/terminfo/d; \
		$(BUILD)/disk --native put "$@.tmp" $(CPYTHON)/dumb install/terminfo/d/dumb; fi
	mv "$@.tmp" "$@"

# The static interpreter can launch the CLI even though it cannot load
# the DuckDB Python extension. Keep the plain interpreter image unchanged.
$(CPYTHON)/duckdb.img: $(CPYTHON)/library.img $(DUCKDB_ELF) test/native/python/query.py
	$(BUILD)/disk check-image "$(DUCKDB_ELF)" $(ARCH)
	cp "$<" "$@.tmp"
	$(BUILD)/disk grow "$@.tmp" 144
	$(BUILD)/disk --native mkdir "$@.tmp" bin
	$(BUILD)/disk --native put "$@.tmp" "$(DUCKDB_ELF)" bin/duckdb
	$(BUILD)/disk --native put "$@.tmp" test/native/python/query.py query.py
	$(BUILD)/disk --native check "$@.tmp"
	mv "$@.tmp" "$@"

.PHONY: python-demo test-python test-python-stdlib
python-demo: $(PYTHON_DISK)
	@echo "Run make ARCH=$(ARCH) run-base DISK=$(PYTHON_DISK), then attach python"

$(PYTHON_DISK): | $(PYTHON_LIBRARY)
	$(call demo_start,256,$(CPYTHON)/python.elf); \
		$(call demo_finish,python,library,$(PYTHON_LIBRARY))

test-python: all $(PYTHON_LIBRARY)
	$(TEST_ENV) TEST_PYTHON="$(abspath $(CPYTHON))" QEMUFLAGS="$(QEMUFLAGS)" \
		TEST_PYTHON_DUCKDB="$(filter 1,$(WITH_DUCKDB))" \
		TEST_LONG=1 TEST_TIMEOUT="$${TEST_TIMEOUT:-4m}" \
		go test -tags=integration -run '^TestPython$$' -count=1 -v ./test

# The GNU interpreter loads its own extension modules and the DuckDB wheel.
DYNAMIC_PYTHON := $(BUILD)/python-dynamic
$(DYNAMIC_PYTHON)/library.img: test/native/python/dynamic.py test/native/python/pack.py test/native/python/Dockerfile $(BUILD)/disk
	mkdir -p "$(@D)"
	set -e; tmp=$$(mktemp -d "$(@D)/stage.XXXXXXXX"); trap 'rm -rf "$$tmp"' EXIT; \
		docker buildx build --platform linux/$(ARCH) --output type=local,dest="$$tmp/root" test/native/python; \
		python3 -B test/native/python/dynamic.py $(ARCH) "$(@D)" "$$tmp"; \
		$(BUILD)/disk --native create "$$tmp/files" 176 "$$tmp/root"; \
		mv "$$tmp/python.elf" "$(@D)/python.elf"; mv "$$tmp/files" "$@"

.PHONY: python-dynamic-demo test-python-dynamic
python-dynamic-demo: $(BUILD)/python-dynamic-demo.img
	@echo "Run make ARCH=$(ARCH) run-base DISK=$<, then attach python"

$(BUILD)/python-dynamic-demo.img: | $(DYNAMIC_PYTHON)/library.img
	$(call demo_start,256,$(DYNAMIC_PYTHON)/python.elf); \
		$(call demo_finish,python,library,$(DYNAMIC_PYTHON)/library.img)

test-python-dynamic: all $(DYNAMIC_PYTHON)/library.img
	$(TEST_ENV) TEST_PYTHON="$(abspath $(DYNAMIC_PYTHON))" TEST_PYTHON_DYNAMIC=1 \
		TEST_LONG=1 TEST_TIMEOUT="$${TEST_TIMEOUT:-4m}" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestPython$$' -count=1 -v ./test

.PHONY: test-python-dynamic-stdlib
test-python-stdlib: PYTHON_RUNTIME := $(CPYTHON)
test-python-dynamic-stdlib: PYTHON_RUNTIME := $(DYNAMIC_PYTHON)
test-python-dynamic-stdlib: PYTHON_TESTS := $(abspath $(CPYTHON))
test-python-dynamic-stdlib: $(DYNAMIC_PYTHON)/library.img
test-python-stdlib test-python-dynamic-stdlib: all $(CPYTHON)/library.img $(NATIVE_BUSYBOX)
	$(TEST_ENV) TEST_PYTHON_STDLIB="$(abspath $(PYTHON_RUNTIME))" TEST_PYTHON_TESTS="$(PYTHON_TESTS)" \
		TEST_APPLETS="$(abspath $(NATIVE_BUSYBOX))" TEST_LONG=1 TEST_TIMEOUT="$${TEST_TIMEOUT:-13m}" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestPythonStdlib$$' -count=1 -timeout=15m -v ./test

# Use the published musl CLI and install its dependencies on the private disk.
DYNAMIC_DUCKDB := $(BUILD)/duckdb-dynamic
$(DYNAMIC_DUCKDB)/duckdb: test/native/duckdb/Dockerfile
	docker buildx build --platform linux/$(ARCH) --target cli-musl \
		--output type=local,dest="$(DYNAMIC_DUCKDB)" test/native/duckdb
	touch "$@"

.PHONY: duckdb-dynamic-demo test-duckdb-dynamic
duckdb-dynamic-demo: $(BUILD)/duckdb-dynamic-demo.img
	@echo "Run make ARCH=$(ARCH) run-base DISK=$<, then attach duckdb"

$(BUILD)/duckdb-dynamic-demo.img: | $(DYNAMIC_DUCKDB)/duckdb $(BUILD)/disk
	$(call demo_start,256,$(DYNAMIC_DUCKDB)/duckdb); \
		$(BUILD)/disk --native create "$$tmp/database" 128 "$(DYNAMIC_DUCKDB)/root"; \
		$(call demo_finish,duckdb,database,$$tmp/database)

test-duckdb-dynamic: all $(BUILD)/disk $(DYNAMIC_DUCKDB)/duckdb
	$(TEST_ENV) TEST_DUCKDB="$(abspath $(DYNAMIC_DUCKDB))/duckdb" TEST_DUCKDB_ROOT="$(abspath $(DYNAMIC_DUCKDB))/root" \
		TEST_LONG=1 TEST_TIMEOUT="$${TEST_TIMEOUT:-4m}" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDuckDB$$' -count=1 -v ./test

# Optional statically linked CLI and SQL logic test runner. Supply the
# executables from test/native/duckdb/Dockerfile or a matching local build.
DUCKDB_TEST_ELF ?= build/duckdb/unittest-$(ARCH)-static
DUCKDB_DISK ?= $(BUILD)/duckdb-demo.img
.PHONY: duckdb-demo test-duckdb test-duckdb-upstream
duckdb-demo: $(DUCKDB_DISK)
	@echo "Run make ARCH=$(ARCH) run-base DISK=$(DUCKDB_DISK), then attach duckdb"

$(DUCKDB_DISK): | $(BUILD)/disk
	@test -f "$(DUCKDB_ELF)" || { echo 'Set DUCKDB_ELF to the static DuckDB CLI'; exit 1; }
	$(call demo_start,256,$(DUCKDB_ELF)); \
		$(BUILD)/disk create "$$tmp/database" 128; \
		$(call demo_finish,duckdb,database,$$tmp/database)

test-duckdb: all $(BUILD)/disk
	@test -f "$(DUCKDB_ELF)" || { echo 'Set DUCKDB_ELF to the static DuckDB CLI'; exit 1; }
	$(TEST_ENV) TEST_DUCKDB="$(abspath $(DUCKDB_ELF))" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDuckDB$$' -count=1 -v ./test

test-duckdb-upstream: all $(BUILD)/disk
	@test -f "$(DUCKDB_TEST_ELF)" && test -d "$(DUCKDB_SRC)/test/sql" || \
		{ echo 'Set DUCKDB_TEST_ELF and DUCKDB_SRC to the static unittest runner and matching source tree'; exit 1; }
	$(TEST_ENV) TEST_DUCKDB_UNIT="$(abspath $(DUCKDB_TEST_ELF))" TEST_DUCKDB_SRC="$(abspath $(DUCKDB_SRC))" \
		TEST_LONG=1 TEST_TIMEOUT="$${TEST_TIMEOUT:-6m}" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestDuckDBUpstream$$' -count=1 -v ./test

# Supply a locally built static executable. The official musl archives
# still require a dynamic loader and a shared C++ runtime.
BUN_ELF ?= build/bun/bun-$(ARCH)-static
BUN_DISK ?= $(BUILD)/bun-demo.img
.PHONY: bun-demo test-bun
bun-demo: $(BUN_DISK)
	@echo "Run make ARCH=$(ARCH) run-base DISK=$(BUN_DISK) FORWARD=8080, then log bun"

$(BUN_DISK): | $(BUILD)/disk
	@test -f "$(BUN_ELF)" || { echo 'Set BUN_ELF to a static Linux Bun executable'; exit 1; }
	$(call demo_start,512,$(BUN_ELF)); \
		$(BUILD)/disk create "$$tmp/scripts" 64; \
		$(BUILD)/disk --native put "$$tmp/scripts" test/native/bun/server.ts server.ts; \
		$(call demo_finish,bun,scripts,$$tmp/scripts)

test-bun: all $(BUILD)/disk
	@test -f "$(BUN_ELF)" || { echo 'Set BUN_ELF to a static Linux Bun executable'; exit 1; }
	$(TEST_ENV) TEST_BUN="$(abspath $(BUN_ELF))" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestBun$$' -count=1 -v ./test

# Run upstream test programs in user mode. No third-party sources are
# vendored here. The Go tests use their own timezone data on the guest.
.PHONY: test-go-stdlib test-go-dynamic-stdlib test-rust-stdlib test-bun-upstream
GO_SUITE = $(BUILD)/$(@:test-%=%)
test-go-dynamic-stdlib: GO_TEST_FLAGS := $(GO_PIE_FLAGS)
test-go-dynamic-stdlib: GO_LOADER := $(abspath $(DYNAMIC_DIR))/root/lib/loader.so
test-go-dynamic-stdlib: $(DYNAMIC_DIR)/pie
test-go-stdlib test-go-dynamic-stdlib: all $(BUILD)/disk
	mkdir -p $(GO_SUITE)
	$(TARGET) $(NATIVE_GO) test -c -trimpath $(GO_TEST_FLAGS) -tags=timetzdata -o $(GO_SUITE)/ os os/exec os/signal syscall net time runtime
	$(TEST_ENV) TEST_GO_STDLIB="$(abspath $(GO_SUITE))" TEST_GO_LOADER="$(GO_LOADER)" TEST_GOROOT="$$($(NATIVE_GO) env GOROOT)" \
		TEST_APPLETS="$(abspath $(BUSYBOX_ELF))" QEMUFLAGS="$(QEMUFLAGS)" \
		TEST_TIMEOUT="$${TEST_TIMEOUT:-$(if $(TEST_LONG),30m,90s)}" \
		go test -tags=integration -run '^TestGoStdlib$$' -count=1 -timeout=35m -v ./test

# Build unmodified rust-src integration tests with their test-only dependencies.
CARGO ?= cargo
RUST_TESTS ?= $(shell $(RUSTC) --print sysroot)/lib/rustlib/src/rust/library/std/tests
RUST_SUITE = $(BUILD)/rust-stdlib
RUST_CASES = sync/barrier sync/once sync/mpsc thread_local/dynamic_tests env env_modify create_dir_all_bare process_spawning
test-rust-stdlib: all $(BUILD)/disk
	@test -f "$(RUST_TESTS)/pipe_subprocess.rs" || { echo 'Install rust-src or set RUST_TESTS to library/std/tests'; exit 1; }
	mkdir -p $(RUST_SUITE)/tests/common
	cp test/native/rust-stdlib/Cargo.toml test/native/rust-stdlib/Cargo.lock "$(RUST_TESTS)/pipe_subprocess.rs" $(RUST_SUITE)/
	cp "$(RUST_TESTS)/common/mod.rs" $(RUST_SUITE)/tests/common/
	set -e; for name in $(RUST_CASES); do cp "$(RUST_TESTS)/$$name.rs" $(RUST_SUITE)/tests/; done
	RUSTFLAGS="$(RUSTFLAGS) -C linker=rust-lld -C relocation-model=static" \
		$(CARGO) test --manifest-path $(RUST_SUITE)/Cargo.toml --locked --release --no-run \
		--target $(RUST_TARGET) --message-format=json-render-diagnostics >$(RUST_SUITE)/artifacts.jsonl
	$(TEST_ENV) TEST_RUST_STDLIB="$(BUILD_ABS)/rust-stdlib/artifacts.jsonl" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestRustStdlib$$' -count=1 -v ./test

DYNAMIC_RUST_SUITE := $(BUILD)/rust-dynamic-stdlib
$(DYNAMIC_RUST_SUITE)/artifacts.jsonl: test/native/rust.Dockerfile test/native/rust-stdlib/Cargo.toml test/native/rust-stdlib/Cargo.lock Makefile
	docker buildx build --platform linux/$(ARCH) -f $< --target stdlib --build-arg TESTS="$(RUST_CASES)" \
		--output type=local,dest="$(@D)" test/native
	touch "$@"

.PHONY: test-rust-dynamic-stdlib
test-rust-dynamic-stdlib: all $(BUILD)/disk $(DYNAMIC_RUST_SUITE)/artifacts.jsonl
	$(TEST_ENV) TEST_RUST_STDLIB="$(abspath $(DYNAMIC_RUST_SUITE))/artifacts.jsonl" TEST_RUST_ROOT="$(abspath $(DYNAMIC_RUST_SUITE))/root" \
		QEMUFLAGS="$(QEMUFLAGS)" go test -tags=integration -run '^TestRustStdlib$$' -count=1 -v ./test

test-bun-upstream: all $(BUILD)/disk
	@test -f "$(BUN_ELF)" && test -d "$(BUN_SRC)/test/js" || { echo 'Set BUN_ELF and BUN_SRC to the static executable and matching source tree'; exit 1; }
	$(TEST_ENV) TEST_BUN="$(abspath $(BUN_ELF))" TEST_BUN_SRC="$(abspath $(BUN_SRC))" \
		TEST_APPLETS="$(abspath $(BUSYBOX_ELF))" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^TestBunUpstream$$' -count=1 -v ./test

test_guest = $(TEST_ENV) TEST_GUEST=$(1) TEST_MMU=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,$(2),$(BOOT_MOLA))" \
	go test -tags=integration -run ^TestGuest$$ -count=1 -v ./test

test-mola: guests hello all $(BUILD)/disk
	$(call test_guest,hello,hello)
	$(call test_guest,mola,guests)

# Containers from a registry that the test runs, with a static BusyBox.
test-timmy: guests all $(BUILD)/disk $(NATIVE_BUSYBOX)
	$(TEST_ENV) TEST_GUEST=timmy TEST_MMU=$(MMU) TEST_BUSYBOX="$(abspath $(NATIVE_BUSYBOX))" QEMUFLAGS="$(DEFAULT_FLAGS)" \
		go test -tags=integration -run ^TestTimmy -count=1 -v ./test

.PHONY: test-web
test-web: all $(BUILD)/disk
	$(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)" go test -tags=integration -run '^TestWeb$$' -count=1 -v ./test

# With HOST_TOOLS it tests the image that has Mola, Timmy and Zsh.
.PHONY: test-mole
test-mole: all $(BUILD)/disk $(if $(HOST_TOOLS),$(BOOT_GUESTS))
	$(TEST_ENV) $(if $(HOST_TOOLS),TEST_HOST_SHELL=1) QEMUFLAGS="$(QEMUFLAGS)$(if $(HOST_TOOLS), $(call program_flags,$(BOOT_GUESTS),$(GUEST_BITS)))" \
		go test -tags=integration -run '^TestMole$$' -count=1 -timeout 5m -v ./test

.PHONY: test-ssh
test-ssh: guests all $(BUILD)/disk $(NATIVE_BUSYBOX)
	$(TEST_ENV) TEST_GUEST=timmy TEST_MMU=$(MMU) TEST_BUSYBOX="$(abspath $(NATIVE_BUSYBOX))" QEMUFLAGS="$(DEFAULT_FLAGS)" \
		go test -tags=integration -run '^TestSSH' -count=1 -v ./test

.PHONY: test-compose
COMPOSE_ENV = $(TEST_ENV) TEST_GUEST=timmy TEST_BUSYBOX="$(abspath $(NATIVE_BUSYBOX))"
test-compose: guests all $(BUILD)/disk $(NATIVE_BUSYBOX)
	GOWORK="$(GUEST_DIR)/go.work" go test guest/compose.go guest/compose_test.go
	$(COMPOSE_ENV) TEST_MMU=$(MMU) QEMUFLAGS="$(DEFAULT_FLAGS)" \
		go test -tags=integration -run ^TestCompose -count=1 -v ./test
ifeq ($(PLATFORM)-$(MMU),qemu-software)
	# Start two independent guests in one launcher with the shadow MMU enabled.
	$(COMPOSE_ENV) TEST_MMU=shadow QEMUFLAGS="$(DEFAULT_FLAGS) $(SHADOW_FLAG)" \
		go test -tags=integration -run '^TestComposeRemote$$' -count=1 -v ./test
endif

# The official PostgreSQL image, its own server and client, and a named
# volume that survives a reboot. Requires access to the registry.
POSTGRES_IMAGE ?= postgres:19
.PHONY: test-postgres
test-postgres: guests all $(BUILD)/disk
	$(TEST_ENV) TEST_POSTGRES="$(POSTGRES_IMAGE)" TEST_LONG=1 TEST_TIMEOUT=15m QEMUFLAGS="$(DEFAULT_FLAGS)" \
		go test -tags=integration -run '^Test(Compose)?Postgres$$' -count=1 -timeout=32m -v ./test

NGINX_IMAGE ?= nginx:alpine
.PHONY: test-nginx
test-nginx: guests all $(BUILD)/disk
	$(TEST_ENV) TEST_NGINX="$(NGINX_IMAGE)" TEST_LONG=1 TEST_TIMEOUT=12m QEMUFLAGS="$(DEFAULT_FLAGS)" \
		go test -tags=integration -run '^TestComposeNginx$$' -count=1 -timeout=15m -v ./test

# The guest is on the disk. The boot loader supplies only the kernel.
test-storage: guest-mola all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/mola.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^(TestStorage|TestClones|TestPCWhole)$$' -count=1 -v ./test

test-management: guest-mola all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/mola.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run '^(TestManagement|TestVolumeTransfers|TestNewPassword|TestSettingsMove)$$' -count=1 -v ./test

# Guests with addresses of their own in QEMU's network.
test-addresses: guest-mola all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/mola.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run ^TestGuestAddresses$$ -count=1 -v ./test

# No physical card is needed. In particular, an incremental switch out
# of check mode must leave the packet generator out of the normal image.
.PHONY: test-mlx5 test-mlx5-mode
test-mlx5:
	go test -race ./internal/mlx5 ./internal/netstack
	@set -e; for mode in off on info check info off check on; do \
		$(MAKE) -s PLATFORM=pc ARCH=$(ARCH) PC_MLX5=$$mode test-mlx5-mode; \
	done

test-mlx5-mode: all
	@go tool nm $(BUILD)/kernel.elf | awk -v mode=$(PC_MLX5) '\
		/ runtime.end$$/ { kernel=1 } \
		/ main.startConnectX$$/ { driver=1 } \
		/internal\/mlx5.*\.Check$$/ { check=1 } \
		/internal\/mlx5.*\.OpenQueues$$/ { queues=1 } \
		/internal\/mlx5.*\.LinkMbps$$/ { speed=1 } \
		END { if (!kernel || driver+0 != (mode!="off") || check+0 != (mode=="check") || \
			queues+0 != (mode=="on" || mode=="check") || speed+0 != (mode!="off")) \
			{ print "unexpected ConnectX symbols for " mode; exit 1 } }'

# The PC's own drivers and boot path, and what depends on them.
.PHONY: test-pc
test-pc:
	$(MAKE) PLATFORM=pc test test-timmy test-compose test-ssh test-storage test-management test-addresses

# The same for a server with an ARM64 CPU.
.PHONY: test-server
test-server:
	$(MAKE) PLATFORM=pc ARCH=arm64 test test-timmy test-compose test-ssh test-storage test-management test-addresses

# Updates of a PC that starts from its own drive. The boards of test-pi4 and
# test-pi5 have the same tests.
.PHONY: test-updates
test-updates: all pc-base $(if $(TEST_LONG),pc-default) $(BUILD)/disk
	$(TEST_ENV) TEST_UPDATE="$(BUILD_ABS)/capybara-pc-base" TEST_KERNEL="$(BUILD_ABS)/kernel.elf" QEMUFLAGS="$(subst $(EFI_STICK),,$(QEMUFLAGS))" \
		go test -tags=integration -run '$(or $(UPDATE_TESTS),^TestUpdate)' -count=1 -timeout=$(if $(TEST_LONG),100m,60m) -v ./test

# Several guests at once, and a program that attacks the kernel.
.PHONY: test-processes
test-processes: guests all $(BUILD)/disk
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $(BUILD)/probe.elf test/process/probe.go test/process/$(ARCH).go
	$(TEST_ENV) TEST_GUEST=probe QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,probe,$(BOOT_MOLA))" \
		go test -tags=integration -run '^(TestHostileProcess|TestHostileVolumes|TestCloneInUse|TestHostileNetwork|TestSlowDisk|TestGuestNetworkSlots|TestProcessSlots|TestParallelProcesses|TestProcessOnSeveralCPUs|TestTimeInProcess|TestRestart)$$' -count=1 -v ./test
	$(TEST_ENV) TEST_GUEST=mola QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,guests,$(BOOT_MOLA))" \
		go test -tags=integration -run '^(TestTwoGuests|TestGuestCycles|TestGuestOnSeveralCPUs|TestTimeInGuest|TestCloneOnFullDisk|TestRestart)$$' -count=1 -v ./test

# Same Linux programs and image contents in both modes. Keep these
# binaries out of the guests.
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
	$(TEST_ENV) TEST_MMU=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,.mmu/$(MMU),$(BOOT_MOLA))" \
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
	$(TEST_ENV) TEST_BENCH=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,.bench/$(MMU),$(BOOT_MOLA))" \
		go test -tags=integration -run TestGuestBench -count=1 -v ./test
