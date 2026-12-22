# Invoked from the repository root. Each board has its own complete set of
# archives, so switching targets never mixes ARMv7, ARM64 and QEMU objects.
.DEFAULT_GOAL := image
.DELETE_ON_ERROR:
KERNEL_DIR := kernel/pi
BUILD := build/$(BOARD)
ifneq ($(filter pi2-usb pi5-usb,$(BOARD)),)
USB_IMAGE := $(BUILD)/capybara-$(BOARD).img
override BOARD := $(patsubst %-usb,%,$(BOARD))
KERNEL_LDFLAGS := -X main.usbDebug=1
endif
ifeq ($(BOARD),pi2)
override ARCH := arm
SOC := bcm283x
TEXT_ADDR := 0x9000
NAME := kernel7.img
MACHINE := raspi2b
LOAD := -bios
PI_QEMU ?= qemu-system-arm
else ifneq ($(filter pi5 raspi3b xhci gem,$(BOARD)),)
override ARCH := arm64
SOC := bcm2712
PI_QEMU ?= qemu-system-aarch64
TEXT_ADDR := 0x81000
NAME := kernel8.img
# The separate raspi3b build is only used to exercise the 64-bit boot path.
ifeq ($(BOARD),raspi3b)
SOC := bcm283x
MACHINE := raspi3b
LOAD := -kernel
else ifeq ($(BOARD),xhci)
SOC := virt
TEXT_ADDR := 0x40081000
MACHINE := virt,highmem=off,virtualization=on -cpu cortex-a76 -m 512M -nodefaults -device qemu-xhci,id=xhci,addr=1
LOAD := -kernel
else ifeq ($(BOARD),gem)
SOC := zynqmp
MACHINE := xlnx-zcu102 -m 512M
LOAD := -kernel
endif
else
$(error expected BOARD=pi2 or BOARD=pi5)
endif

KERNEL := $(addprefix $(KERNEL_DIR)/,main.go io.go network.go remote.go display.go font.go $(SOC).go)
ifneq ($(BOARD),gem)
KERNEL += $(KERNEL_DIR)/pl011.go
endif
ifeq ($(SOC),bcm283x)
KERNEL += $(KERNEL_DIR)/dwc2.go
else ifeq ($(BOARD),gem)
KERNEL += $(KERNEL_DIR)/gem.go
else
KERNEL += $(KERNEL_DIR)/xhci.go $(KERNEL_DIR)/xhci_device.go
endif
ifeq ($(SOC),bcm2712)
KERNEL += $(KERNEL_DIR)/rp1.go $(KERNEL_DIR)/gem.go
endif
ASM := $(KERNEL_DIR)/boot_$(ARCH).s
ifeq ($(ARCH),arm64)
KERNEL += $(KERNEL_DIR)/mmu_arm64.go
endif
include kernel/go.mk
ifeq ($(BOARD),xhci)
AS += -D QEMU_VIRT
endif
ifneq ($(filter xhci gem,$(BOARD)),)
AS += -D QEMU_TIMER
endif

PIBOOT := $(filter-out %_test.go,$(wildcard internal/piboot/*.go))
$(LIB)/piboot.a: $(PIBOOT) $(LIB)/fs.a
	$(COMPILE) -p $(MODULE)/internal/piboot -o $@ $(PIBOOT)

USB := $(filter-out %_test.go,$(wildcard internal/usb/*.go))
$(LIB)/usb.a: $(USB) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/usb -o $@ $(USB)

$(BUILD)/kernel.elf: $(LIB)/piboot.a $(LIB)/usb.a $(LIB)/netstack.a

BOARD_DIR := $(KERNEL_DIR)/$(BOARD)
RAW := $(BUILD)/$(NAME)
IMAGE := $(BUILD)/capybara-$(BOARD).img
PIIMAGE := $(BUILD)/piimage
$(PIIMAGE): $(filter-out %_test.go,$(wildcard cmd/piimage/*.go)) go.mod $(TOOLCHAIN)
	go build -trimpath -o $@ ./cmd/piimage

$(RAW): $(BUILD)/kernel.elf $(PIIMAGE)
	$(PIIMAGE) kernel $< $@

.PHONY: image run test
image: $(RAW) $(BOARD_DIR)/config.txt $(KERNEL_DIR)/notice.txt
	$(PIIMAGE) image $(BOARD) $(BUILD) "$(PI_FIRMWARE)"
ifneq ($(USB_IMAGE),)
	mv $(IMAGE) $(USB_IMAGE)
	@echo "USB test image (plain LAN console starts after DHCP): $(USB_IMAGE)"
else
	@echo "SD image: $(IMAGE)"
endif

ifeq ($(BOARD),pi5)
test: image
	@echo "QEMU has no Pi 5 model. Testing the ARM64 kernel with the raspi3b peripheral map."
	$(MAKE) -f kernel/pi/Makefile BOARD=raspi3b test
	@echo "Testing the Pi 5 USB driver with QEMU virt and a PCI xHCI controller."
	$(MAKE) -f kernel/pi/Makefile BOARD=xhci test
	@echo "Testing the Pi 5 Ethernet driver with a Cadence GEM on QEMU ZynqMP."
	$(MAKE) -f kernel/pi/Makefile BOARD=gem test
else
BOOT := $(if $(filter xhci gem,$(BOARD)),$(BUILD)/kernel.elf,$(RAW))
PI_FLAGS := -M $(MACHINE) $(LOAD) $(BOOT) -display none

ifneq ($(PI_REMOTE_PORT),)
PI_FORWARD := ,hostfwd=tcp:127.0.0.1:$(PI_REMOTE_PORT)-:2323
endif
ifeq ($(BOARD),gem)
PI_NET := -nic user,model=cadence_gem,ipv6=off$(PI_FORWARD)
else
PI_NET := -device usb-hub -device usb-kbd,port=1.1 -netdev user,id=eth$(PI_FORWARD) -device usb-net,port=1.2,netdev=eth
endif

run: $(RAW)
	$(PI_QEMU) $(PI_FLAGS) $(PI_NET) -serial mon:stdio

test: $(BOOT)
	QEMU="$(PI_QEMU)" QEMUFLAGS="$(PI_FLAGS) -serial stdio -monitor none" \
		PI_BOARD=$(BOARD) PI_USB_TEST=$(if $(USB_IMAGE),1,0) go test -count=1 -tags=integration -run '^TestPi' ./test
endif
