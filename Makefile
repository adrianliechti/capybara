BUILD := build
LIB := $(BUILD)/wingman-os/internal
DISK ?= data.img
NETWORK ?= on
CA_BUNDLE ?= $(firstword $(wildcard /etc/ssl/certs/ca-certificates.crt /opt/homebrew/etc/ca-certificates/cert.pem /usr/local/etc/ca-certificates/cert.pem /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem))
ROOMETTE ?= ../roomette
MOLA ?= ../mola
WINGMAN_AGENT ?= ../wingman-agent
BWRAP_PACKAGE := bubblewrap_0.12.0-1~deb13u1_arm64.deb
BWRAP_SHA256 := d1ac1d0d81c815fc15842b9f04fdf414830ed14a0a602bf6344740f90bb36c00
BWRAP_DEB ?= $(BUILD)/$(BWRAP_PACKAGE)

# Use Go's ARM64 ELF toolchain with our own runtime and entry point.
TARGET := GOOS=linux GOARCH=arm64 CGO_ENABLED=0
KGO := $(TARGET) go tool
AS := $(KGO) asm -I "$(shell go env GOROOT)/pkg/include"
COMPILE := $(KGO) compile -dwarf=false -wb=false -pack -I $(BUILD)
KERNEL := $(filter-out %_test.go,$(wildcard kernel/*.go))
ASM := kernel/boot_arm64.s kernel/user_arm64.s
FS := internal/fs/fs.go internal/fs/layout.go
VM := internal/vm/regions.go internal/vm/elf.go
NET := $(filter-out %_test.go,$(wildcard internal/netstack/*.go))

QEMU ?= qemu-system-aarch64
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
QEMUFLAGS := $(MACHINE) -m 1G -display none \
	-chardev stdio,id=tty,signal=off -serial chardev:tty -monitor none \
	-global virtio-mmio.force-legacy=false -kernel $(BUILD)/kernel.elf -device virtio-rng-device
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
all: $(BUILD)/kernel.elf $(NETTOOL)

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

$(BUILD)/runtime.a: kernel/runtime/runtime.go kernel/runtime/arm64.s Makefile $(TOOLCHAIN)
	$(COMPILE) -p runtime -+ -o $@ $<
	$(AS) -p runtime -o $(BUILD)/runtime.o kernel/runtime/arm64.s
	$(KGO) pack r $@ $(BUILD)/runtime.o

$(LIB)/block.a: internal/block/block.go Makefile $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p wingman-os/internal/block -o $@ $<

$(LIB)/fs.a: $(FS) $(LIB)/block.a
	$(COMPILE) -p wingman-os/internal/fs -o $@ $(FS)

$(LIB)/shell.a: internal/shell/shell.go $(LIB)/fs.a
	$(COMPILE) -p wingman-os/internal/shell -o $@ $<

$(LIB)/vm.a: $(VM) Makefile $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p wingman-os/internal/vm -o $@ $(VM)

$(LIB)/netstack.a: $(NET) Makefile $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p wingman-os/internal/netstack -o $@ $(NET)

$(BUILD)/kernel.elf: $(KERNEL) $(ASM) $(LIB)/vm.a $(BUILD)/runtime.a $(LIB)/shell.a $(LIB)/netstack.a
	$(AS) -p main -gensymabis -o $(BUILD)/symabis $(ASM)
	$(COMPILE) -p main -symabis $(BUILD)/symabis -o $(BUILD)/main.a $(KERNEL)
	$(AS) -p main -o $(BUILD)/boot.o kernel/boot_arm64.s
	$(AS) -p main -o $(BUILD)/user.o kernel/user_arm64.s
	$(KGO) pack r $(BUILD)/main.a $(BUILD)/boot.o $(BUILD)/user.o
	$(KGO) link -w -d -L $(BUILD) -E _start -T 0x40080000 -R 0x1000 -o $@ $(BUILD)/main.a

$(BUILD)/disk: cmd/disk/main.go internal/block/block.go $(FS) go.mod $(TOOLCHAIN)
	go build -o $@ ./cmd/disk

# Only public CA certificates enter the image. Use the build machine's
# PEM bundle and Go's x509 verifier inside the guest.
$(BUILD)/nettool/roots.pem: force | $(BUILD)
	@test -f "$(CA_BUNDLE)" || { echo "Set CA_BUNDLE to a PEM root certificate bundle"; exit 1; }
	mkdir -p $(BUILD)/nettool
	awk '/^-----BEGIN CERTIFICATE-----/{p=1} p{print} /^-----END CERTIFICATE-----/{p=0}' "$(CA_BUNDLE)" > $@.tmp
	@grep -q '^-----END CERTIFICATE-----' $@.tmp || { echo "No certificates in CA_BUNDLE"; exit 1; }
	@cmp -s $@.tmp $@ && rm $@.tmp || mv $@.tmp $@

$(BUILD)/nettool.elf: guest/nettool.go guest/resolver.go $(BUILD)/nettool/roots.pem $(FS) go.mod Makefile $(TOOLCHAIN)
	cp guest/nettool.go guest/resolver.go $(BUILD)/nettool/
	$(TARGET) go build -trimpath -ldflags="-s -w" -o $@ $(BUILD)/nettool/nettool.go $(BUILD)/nettool/resolver.go
	@test $$(wc -c < $@) -le 16773120

# An existing disk never depends on build timestamps.
$(DISK): | $(BUILD)/disk
	$(BUILD)/disk create "$@"

# Named source files use the sibling checkout's module and Go's build
# cache. The kernel and the host disk utility have no external modules.
USERGO = $(TARGET) go -C "$(ROOMETTE)" build -mod=readonly -trimpath -ldflags="-s -w"
OUT := $(abspath $(BUILD))

.PHONY: guest guest-debian guest-wingman roomette debian wingman hello agent
guest: | $(BUILD)
	$(USERGO) -o "$(OUT)/roomette.elf" "$(CURDIR)/guest/main.go" "$(CURDIR)/guest/resolver.go"

guest-debian: | $(BUILD)
	mkdir -p $(BUILD)/debian
	cp guest/main.go guest/resolver.go guest/debian.go "$(MOLA)/shell/assets/debian.erofs.zst" $(BUILD)/debian/
	$(USERGO) -o "$(OUT)/debian.elf" "$(OUT)/debian/main.go" "$(OUT)/debian/resolver.go" "$(OUT)/debian/debian.go"

agent: | $(BUILD)
	$(TARGET) go -C "$(WINGMAN_AGENT)" build -mod=readonly -trimpath -ldflags="-s -w" \
		-o "$(OUT)/wingman" ./cmd/wingman

# Mola's minimal Debian root omits the CLI's sandbox launcher. Cache the
# ARM64 package and check it against the signed trixie package index.
$(BUILD)/$(BWRAP_PACKAGE): | $(BUILD)
	curl -fsSL --retry 3 --max-time 60 -o "$@.tmp" \
		"https://deb.debian.org/debian/pool/main/b/bubblewrap/$(BWRAP_PACKAGE)"
	mv "$@.tmp" "$@"

# Keep the regular Debian boot independent of the CLI checkout. Link the
# larger VMM above the virtual MMIO region so its load segments fit.
guest-wingman: agent $(BWRAP_DEB)
	mkdir -p $(BUILD)/agent
	cp "$(BWRAP_DEB)" $(BUILD)/agent/bubblewrap.deb
	@cd $(BUILD)/agent && printf '%s  bubblewrap.deb\n' "$(BWRAP_SHA256)" | \
		{ if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }
	cp guest/main.go guest/resolver.go guest/debian.go guest/wingman.go \
		"$(MOLA)/shell/assets/debian.erofs.zst" $(BUILD)/wingman $(BUILD)/agent/
	$(TARGET) go -C "$(ROOMETTE)" build -mod=readonly -trimpath -ldflags="-s -w -T 0x10011000" \
		-o "$(OUT)/wingman.elf" "$(OUT)/agent/main.go" "$(OUT)/agent/debian.go" \
		"$(OUT)/agent/resolver.go" "$(OUT)/agent/wingman.go"
	@test $$(wc -c < $(BUILD)/wingman.elf) -le 301989888 || { echo "Guest image exceeds 288 MiB"; exit 1; }

hello: | $(BUILD)
	$(USERGO) -o "$(OUT)/hello.elf" ./examples/hello

# Pass the executable as bytes, its size and a boot mode. Wingman loads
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
TEST_ENV := QEMU="$(QEMU)" DISK_TOOL="$(OUT)/disk" NETWORK="$(NETWORK)"
test: all $(BUILD)/disk
	$(TEST_ENV) QEMUFLAGS="$(QEMUFLAGS)" go test -count=1 -tags=integration ./...

test_guest = $(TEST_ENV) TEST_GUEST=$(1) QEMUFLAGS="$(QEMUFLAGS) $(call guest_flags,$(1),$(2))" \
	go test -tags=integration -run TestGuest -count=1 -v ./test

test-roomette: guest hello all $(BUILD)/disk
	$(call test_guest,hello,1)
	$(call test_guest,roomette,1)

test-debian: guest-debian all $(BUILD)/disk
	$(call test_guest,debian,2)

test-wingman: guest-wingman all $(BUILD)/disk
	$(call test_guest,wingman,2)
