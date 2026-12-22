ARCH ?= arm64
ifeq ($(ARCH),arm64)
BUILD := build
OTHER_ARCH := amd64
else ifeq ($(ARCH),amd64)
BUILD := build/amd64
OTHER_ARCH := arm64
else
$(error ARCH must be arm64 or amd64)
endif
MODULE := $(shell awk '$$1 == "module" { print $$2; exit }' go.mod)
LIB := $(BUILD)/$(MODULE)/internal
DISK ?= data.img
NETWORK ?= on
MMU ?= software
CA_BUNDLE ?= $(firstword $(wildcard /etc/ssl/certs/ca-certificates.crt /opt/homebrew/etc/ca-certificates/cert.pem /usr/local/etc/ca-certificates/cert.pem /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem))
ROOMETTE ?= ../roomette
MOLA ?= ../mola
WINGMAN_AGENT ?= ../wingman-agent
BWRAP_PACKAGE := bubblewrap_0.12.0-1~deb13u1_arm64.deb
BWRAP_SHA256 := d1ac1d0d81c815fc15842b9f04fdf414830ed14a0a602bf6344740f90bb36c00
BWRAP_DEB ?= build/$(BWRAP_PACKAGE)

# Use Go's ELF toolchain with our own runtime and entry point.
TARGET := GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0
KGO := $(TARGET) go tool
# Use module-relative source locations in the kernel's PC/line tables.
TRIMPATH := -trimpath "$(CURDIR)=>$(MODULE)"
AS := $(KGO) asm $(TRIMPATH) -I "$(shell go env GOROOT)/pkg/include"
COMPILE := $(KGO) compile $(TRIMPATH) -dwarf=false -wb=false -pack -I $(BUILD)
KERNEL := $(filter-out %_test.go %_$(OTHER_ARCH).go,$(wildcard kernel/*.go))
ASM := kernel/boot_$(ARCH).s kernel/user_$(ARCH).s
FS := internal/fs/fs.go internal/fs/layout.go
VM := internal/vm/regions.go internal/vm/elf.go internal/vm/cpu.go internal/vm/shadow.go
NET := $(filter-out %_test.go,$(wildcard internal/netstack/*.go))

ifeq ($(ARCH),arm64)
QEMU ?= qemu-system-aarch64
BOOT := $(BUILD)/kernel.elf
BOOTFLAGS := -m 1G -kernel $(BOOT)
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
BOOTFLAGS := -m 2G -bios $(BOOT) -device loader,file=$(BUILD)/kernel.elf
ACCEL ?= tcg
ifeq ($(ACCEL),tcg)
MACHINE := -accel tcg -cpu max
else ifeq ($(ACCEL),kvm)
MACHINE := -accel kvm -cpu host
else
$(error AMD64 supports ACCEL=tcg or ACCEL=kvm on an x86-64 KVM host)
endif
MACHINE += -machine microvm,pic=on,pit=on,rtc=on,isa-serial=on,acpi=on -nodefaults
endif
QEMUFLAGS := $(MACHINE) $(BOOTFLAGS) -display none \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-global virtio-mmio.force-legacy=false -device virtio-rng-device
ifeq ($(NETWORK),on)
NETTOOL := $(BUILD)/nettool.elf
QEMUFLAGS += -netdev user,id=net0,net=10.0.2.0/24,host=10.0.2.2,dns=10.0.2.3,ipv6=off \
	-device virtio-net-device,netdev=net0 \
	-device loader,file=$(NETTOOL),addr=0x41000000,force-raw=on \
	-device loader,addr=0x41fff008,data=$$(wc -c < $(NETTOOL) | tr -d ' '),data-len=4
else ifeq ($(NETWORK),off)
QEMUFLAGS += -nic none
else
$(error NETWORK must be on or off)
endif
DRIVE := -drive if=none,id=d0,format=raw,file="$(DISK)" -device virtio-blk-device,drive=d0

.PHONY: all run clean
.DELETE_ON_ERROR:
all: $(BOOT) $(NETTOOL)

run: all $(DISK)
	$(QEMU) $(QEMUFLAGS) $(DRIVE)

clean:
	rm -rf build

$(BUILD) $(LIB):
	mkdir -p $@

# Avoid reusing incompatible archives after a Go toolchain change.
TOOLCHAIN := $(BUILD)/.toolchain
.PHONY: force
force:
$(TOOLCHAIN): force | $(BUILD)
	@go version | cmp -s - $@ || go version > $@

$(BUILD)/runtime.a: kernel/runtime/runtime.go kernel/runtime/$(ARCH).s Makefile $(TOOLCHAIN)
	$(COMPILE) -p runtime -+ -o $@ $<
	$(AS) -p runtime -o $(BUILD)/runtime.o kernel/runtime/$(ARCH).s
	$(KGO) pack r $@ $(BUILD)/runtime.o

$(LIB)/block.a: internal/block/block.go Makefile $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/block -o $@ $<

$(LIB)/fs.a: $(FS) $(LIB)/block.a
	$(COMPILE) -p $(MODULE)/internal/fs -o $@ $(FS)

$(LIB)/shell.a: internal/shell/shell.go $(LIB)/fs.a
	$(COMPILE) -p $(MODULE)/internal/shell -o $@ $<

$(LIB)/vm.a: $(VM) Makefile $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/vm -o $@ $(VM)

$(LIB)/netstack.a: $(NET) Makefile $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/netstack -o $@ $(NET)

$(BUILD)/kernel.elf: $(KERNEL) $(ASM) $(LIB)/vm.a $(BUILD)/runtime.a $(LIB)/shell.a $(LIB)/netstack.a
	$(AS) -p main -gensymabis -o $(BUILD)/symabis $(ASM)
	$(COMPILE) -p main -symabis $(BUILD)/symabis -o $(BUILD)/main.a $(KERNEL)
	$(AS) -p main -o $(BUILD)/boot.o kernel/boot_$(ARCH).s
	$(AS) -p main -o $(BUILD)/user.o kernel/user_$(ARCH).s
	$(KGO) pack r $(BUILD)/main.a $(BUILD)/boot.o $(BUILD)/user.o
	$(KGO) link -w -d -L $(BUILD) -E _start -T 0x40080000 -R 0x1000 -o $@ $(BUILD)/main.a

$(BUILD)/boot.rom: kernel/amd64/reset.S cmd/bootrom/main.go $(BUILD)/kernel.elf
	$(AMD64_CC) -c $< -o $(BUILD)/reset.o
	go run ./cmd/bootrom $(BUILD)/reset.o $(BUILD)/kernel.elf $@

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

$(BUILD)/nettool.elf: guest/nettool.go $(BUILD)/nettool/roots.pem $(FS) go.mod Makefile $(TOOLCHAIN)
	cp guest/nettool.go $(BUILD)/nettool/
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $@ $(BUILD)/nettool/nettool.go
	@test $$(wc -c < $@) -le 16773120

# An existing disk never depends on build timestamps.
$(DISK): | $(BUILD)/disk
	$(BUILD)/disk create "$@"

# Named source files use the sibling checkout's module and Go's build
# cache. The kernel and the host disk utility have no external modules.
OUT := $(abspath $(BUILD))
ifeq ($(MMU),shadow)
QEMUFLAGS += -device loader,addr=0x41fff010,data=1,data-len=4
OVERLAY := $(BUILD)/.overlay/overlay.json
ROOMETTE_FLAGS := -tags=capybara_mmu -overlay="$(OUT)/.overlay/overlay.json"
$(OVERLAY): force | $(BUILD)
	go run ./cmd/roomoverlay "$(ROOMETTE)" "$(BUILD)/.overlay"
else ifneq ($(MMU),software)
$(error MMU must be software or shadow)
endif
USERGO = $(TARGET) go -C "$(ROOMETTE)" build -mod=readonly -trimpath $(ROOMETTE_FLAGS) -ldflags="-s -w"

# Roomette ships ARM64 BusyBox. Use Debian's static AMD64 binary for
# the x86 shell. The hash comes from trixie's signed package index.
LAUNCH := $(BUILD)/.guest
SOURCE := "$(OUT)/.guest/main.go"
ifeq ($(ARCH),amd64)
BUSYBOX_PACKAGE := busybox-static_1.37.0-6+b9_amd64.deb
BUSYBOX_SHA256 := 598a3fd92bdafc34cd81196b2952ad36e910e47a4ecf162f8ce5e8e262598e53
BUSYBOX_DEB ?= $(BUILD)/$(BUSYBOX_PACKAGE)
SOURCE += "$(OUT)/.guest/busybox_amd64.go"
$(BUILD)/$(BUSYBOX_PACKAGE): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		"https://deb.debian.org/debian/pool/main/b/busybox/$(BUSYBOX_PACKAGE)"
	mv "$@.tmp" "$@"

launcher: $(BUSYBOX_DEB)
endif

.PHONY: guest guest-debian guest-wingman roomette debian wingman hello agent launcher distro
launcher: $(OVERLAY) | $(BUILD)
	mkdir -p $(LAUNCH)
	cp guest/main.go $(LAUNCH)/
ifeq ($(ARCH),amd64)
	@printf '%s  %s\n' "$(BUSYBOX_SHA256)" "$(BUSYBOX_DEB)" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	ar p "$(BUSYBOX_DEB)" data.tar.xz | tar -xJOf - ./usr/bin/busybox > $(LAUNCH)/busybox
	cp guest/busybox_amd64.go $(LAUNCH)/
endif

guest: launcher
	$(USERGO) -o "$(OUT)/roomette.elf" $(SOURCE)

distro: launcher
	cp guest/debian.go "$(MOLA)/shell/assets/debian.erofs.zst" $(LAUNCH)/

guest-debian: distro
	$(USERGO) -o "$(OUT)/debian.elf" $(SOURCE) "$(OUT)/.guest/debian.go"

agent: | $(BUILD)
	$(TARGET) go -C "$(WINGMAN_AGENT)" build -mod=readonly -trimpath -ldflags="-s -w" \
		-o "$(OUT)/wingman" ./cmd/wingman

# Mola's minimal Debian root omits the CLI's sandbox launcher. Cache the
# ARM64 package and check it against the signed trixie package index.
build/$(BWRAP_PACKAGE): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		"https://deb.debian.org/debian/pool/main/b/bubblewrap/$(BWRAP_PACKAGE)"
	mv "$@.tmp" "$@"

# Keep the regular Debian boot independent of the CLI checkout. Link the
# larger VMM above the virtual MMIO region so its load segments fit.
guest-wingman: distro agent $(BWRAP_DEB)
	cp "$(BWRAP_DEB)" $(LAUNCH)/bubblewrap.deb
	@cd $(LAUNCH) && printf '%s  bubblewrap.deb\n' "$(BWRAP_SHA256)" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	cp guest/wingman.go $(BUILD)/wingman $(LAUNCH)/
	$(TARGET) go -C "$(ROOMETTE)" build -mod=readonly -trimpath $(ROOMETTE_FLAGS) -ldflags="-s -w -T 0x10011000" \
		-o "$(OUT)/wingman.elf" $(SOURCE) "$(OUT)/.guest/debian.go" "$(OUT)/.guest/wingman.go"
	@test $$(wc -c < $(BUILD)/wingman.elf) -le 301989888 || { echo "Guest image exceeds 288 MiB"; exit 1; }

hello: $(OVERLAY) | $(BUILD)
	$(USERGO) -o "$(OUT)/hello.elf" ./examples/hello

# Pass the executable as bytes, its size and a boot mode. Capybara loads
# its segments, schedules its threads and services its system calls.
guest_flags = -device loader,file=$(BUILD)/$(1).elf,addr=0x42000000,force-raw=on \
	-device loader,addr=0x41fff000,data=$$(wc -c < $(BUILD)/$(1).elf | tr -d ' '),data-len=4 \
	-device loader,addr=0x41fff004,data=$(2),data-len=4

roomette: MODE=1
debian wingman: MODE=2
roomette: guest
debian: guest-debian
wingman: guest-wingman
roomette debian wingman: all $(DISK)
	$(QEMU) $(QEMUFLAGS) $(call guest_flags,$@,$(MODE)) $(DRIVE)

.PHONY: test test-roomette test-debian test-wingman
TEST_ENV := TEST_ARCH=$(ARCH) QEMU="$(QEMU)" DISK_TOOL="$(OUT)/disk" NETWORK="$(NETWORK)"
test: all $(BUILD)/disk
	$(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)" go test -count=1 -tags=integration ./...

test_guest = $(TEST_ENV) TEST_GUEST=$(1) TEST_MMU=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,$(1),$(2))" \
	go test -tags=integration -run ^TestGuest$$ -count=1 -v ./test

test-roomette: guest hello all $(BUILD)/disk
	$(call test_guest,hello,1)
	$(call test_guest,roomette,1)

test-debian: guest-debian all $(BUILD)/disk
	$(call test_guest,debian,2)

test-wingman: guest-wingman all $(BUILD)/disk
	$(call test_guest,wingman,2)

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

test-mmu-mode: all $(OVERLAY) $(MMU_DIR)/probe-arm64 $(MMU_DIR)/probe-amd64
	cp test/mmu/boot.go $(MMU_DIR)/
	$(USERGO) -o "$(OUT)/.mmu/$(MMU).elf" "$(OUT)/.mmu/boot.go"
	$(TEST_ENV) TEST_MMU=$(MMU) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,.mmu/$(MMU),1)" \
		go test -tags=integration -run TestGuestMMU -count=1 -v ./test
