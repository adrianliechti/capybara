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
WINGMAN_AGENT ?= ../wingman-agent
BWRAP_PACKAGE := bubblewrap_0.12.0-1~deb13u1_arm64.deb
BWRAP_SHA256 := d1ac1d0d81c815fc15842b9f04fdf414830ed14a0a602bf6344740f90bb36c00
BWRAP_DEB ?= build/$(BWRAP_PACKAGE)

KERNEL_DIR := kernel
KERNEL := $(filter-out %_test.go %_$(OTHER_ARCH).go,$(wildcard kernel/*.go))
ASM := kernel/boot_$(ARCH).s kernel/user_$(ARCH).s kernel/vdso_$(ARCH).s
TEXT_ADDR := 0x40080000
include kernel/go.mk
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
MEMORY := 4096
MACHINE += -machine q35 -nodefaults
else
MACHINE += -machine microvm,pic=on,pit=on,rtc=on,isa-serial=on,acpi=on -nodefaults
endif
endif
ifeq ($(PLATFORM),pc)
QEMUFLAGS := $(MACHINE) -m $(MEMORY) -smp $(CPUS) -display none \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-drive if=pflash,unit=0,format=raw,readonly=on,file=$(EFI_CODE) \
	-drive if=none,id=efi,format=raw,readonly=on,file=fat:$(BUILD)/efi -device qemu-xhci -device usb-storage,drive=efi,bootindex=0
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
QEMUFLAGS += -device e1000e,netdev=net0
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

# Keep the physical boards independent of the QEMU architecture and guests.
.PHONY: pi5 pi5-usb run-pi5 test-pi5
# With multiple goals under -j, serialize sub-makes that write to the
# same board directory. Standalone tests still build only what they need.
test-pi5: | $(filter pi5,$(MAKECMDGOALS))
run-pi5: | $(filter test-pi5,$(MAKECMDGOALS))

pi5 pi5-usb:
	$(MAKE) -f kernel/pi/Makefile BOARD=$@ image

# QEMU has no Pi 5. This is the same shell with its USB driver on virt.
# PI5_QEMU names a QEMU with a raspi5b machine, which runs the Pi 5 image.
run-pi5:
	$(MAKE) -f kernel/pi/Makefile BOARD=$(if $(PI5_QEMU),pi5,xhci) run

test-pi5:
	$(MAKE) -f kernel/pi/Makefile BOARD=pi5 test

$(LIB)/vm.a: $(VM) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/vm -o $@ $(VM)

$(LIB)/guest.a: internal/guest/config.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/guest -o $@ $<

$(BUILD)/kernel.elf: $(LIB)/vm.a $(LIB)/netstack.a $(LIB)/guest.a

$(BUILD)/boot.rom: kernel/amd64/reset.S cmd/bootrom/main.go $(BUILD)/kernel.elf
	$(AMD64_CC) -c $< -o $(BUILD)/reset.o
	go run ./cmd/bootrom $(BUILD)/reset.o $(BUILD)/kernel.elf $@

$(BUILD)/efi/EFI/BOOT/BOOTX64.EFI: kernel/amd64/efi.c cmd/efiimage/main.go $(BUILD)/kernel.elf $(BUILD)/nettool.elf
	mkdir -p $(@D)
	$(AMD64_CC) -c -Os -ffreestanding -fno-stack-protector -mno-red-zone -mno-sse -fpic -fvisibility=hidden \
		-Wall -Wno-parentheses -Wno-microsoft -fshort-wchar -o $(BUILD)/efi.o $<
	go run ./cmd/efiimage $(BUILD)/efi.o $(BUILD)/kernel.elf $(BUILD)/nettool.elf $@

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

$(BUILD)/nettool.elf: guest/nettool.go guest/manager.go $(BUILD)/nettool/roots.pem $(FS) go.mod Makefile $(TOOLCHAIN)
	cp guest/nettool.go guest/manager.go $(BUILD)/nettool/
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $@ $(BUILD)/nettool/nettool.go $(BUILD)/nettool/manager.go
	@test $$(wc -c < $@) -le 16773120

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
GUEST_SOURCES := "$(GUEST_DIR)/main.go"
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

.PHONY: guest guest-debian guest-wingman roomette debian wingman hello agent launcher distro
launcher: | $(BUILD)
	mkdir -p "$(GUEST_DIR)"
	cp guest/main.go "$(GUEST_DIR)/"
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

agent: | $(BUILD)
	$(TARGET) go -C "$(WINGMAN_AGENT)" build -mod=readonly -trimpath -ldflags="-s -w" \
		-o "$(BUILD_ABS)/wingman" ./cmd/wingman

# Mola's minimal Debian root omits the CLI's sandbox launcher. Cache the
# ARM64 package and check it against the signed trixie package index.
build/$(BWRAP_PACKAGE): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		"https://deb.debian.org/debian/pool/main/b/bubblewrap/$(BWRAP_PACKAGE)"
	mv "$@.tmp" "$@"

# Keep the regular Debian boot independent of the CLI checkout. Link the
# larger VMM above the virtual MMIO region so its load segments fit.
guest-wingman: distro agent $(BWRAP_DEB)
	cp "$(BWRAP_DEB)" "$(GUEST_DIR)/bubblewrap.deb"
	@cd "$(GUEST_DIR)" && printf '%s  bubblewrap.deb\n' "$(BWRAP_SHA256)" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	cp guest/wingman.go $(BUILD)/wingman "$(GUEST_DIR)/"
	$(ROOMETTE_GO) -ldflags="-s -w -T 0x10011000" \
		-o "$(BUILD_ABS)/wingman.elf" $(GUEST_SOURCES) "$(GUEST_DIR)/debian.go" "$(GUEST_DIR)/wingman.go"
	@test $$(wc -c < $(BUILD)/wingman.elf) -le 301989888 || { echo "Guest image exceeds 288 MiB"; exit 1; }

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
debian wingman: BOOT_MODE=$(BOOT_DEBIAN)
roomette: guest
debian: guest-debian
wingman: guest-wingman
roomette debian wingman: all $(DISK)
	$(QEMU) $(QEMUFLAGS) $(call guest_flags,$@,$(BOOT_MODE)) $(DRIVE)

.PHONY: test test-roomette test-debian test-wingman test-storage test-management
TEST_ENV := TEST_ARCH=$(ARCH) TEST_DISK=$(DISK_DEVICE) TEST_CPUS=$(CPUS) QEMU="$(QEMU)" DISK_TOOL="$(BUILD_ABS)/disk" NETWORK="$(NETWORK)"
test: all $(BUILD)/disk
	$(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)" go test -count=1 -tags=integration ./...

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
		go test -tags=integration -run ^TestStorage$$ -count=1 -v ./test

test-management: guest-debian all $(BUILD)/disk
	$(TEST_ENV) TEST_IMAGE="$(BUILD_ABS)/debian.elf" QEMUFLAGS="$(QEMUFLAGS)" \
		go test -tags=integration -run ^TestManagement$$ -count=1 -v ./test

test-wingman: guest-wingman all $(BUILD)/disk
	$(call test_guest,wingman,$(BOOT_DEBIAN))

# Several guests at once, and a program that attacks the kernel.
# The PC's own drivers and boot path, and what depends on them.
.PHONY: test-pc
test-pc:
	$(MAKE) PLATFORM=pc test test-storage test-management

.PHONY: test-processes
test-processes: guest all $(BUILD)/disk
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $(BUILD)/probe.elf test/process/probe.go test/process/$(ARCH).go
	$(TEST_ENV) TEST_GUEST=probe QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,probe,$(BOOT_BUSYBOX))" \
		go test -tags=integration -run '^(TestHostileProcess|TestHostileVolumes|TestParallelProcesses|TestProcessOnSeveralCPUs)$$' -count=1 -v ./test
	$(TEST_ENV) TEST_GUEST=roomette QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,roomette,$(BOOT_BUSYBOX))" \
		go test -tags=integration -run '^(TestTwoGuests|TestGuestCycles|TestGuestOnSeveralCPUs)$$' -count=1 -v ./test

# Same Linux programs and image contents in both modes. Keep these
# binaries out of the interactive BusyBox, Debian and Wingman images.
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
