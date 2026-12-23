# Invoked from the repository root. Each board has its own complete set of
# archives, so switching targets never mixes them.
.DEFAULT_GOAL := image
.DELETE_ON_ERROR:
KERNEL_DIR := kernel/pi
BUILD := build/$(BOARD)
ifneq ($(filter pi5-usb xhci-usb,$(BOARD)),)
USB_IMAGE := $(BUILD)/capybara-$(BOARD).img
override BOARD := $(patsubst %-usb,%,$(BOARD))
KERNEL_LDFLAGS := -X main.usbDebug=1
endif
ifeq ($(filter pi5 raspi3b xhci gem,$(BOARD)),)
$(error expected BOARD=pi5)
endif
override ARCH := arm64
SOC := bcm2712
PI_QEMU ?= qemu-system-aarch64
TEXT_ADDR := 0x81000
NAME := kernel8.img
# QEMU has no Pi 5. These builds exercise its startup and drivers.
ifeq ($(BOARD),raspi3b)
SOC := raspi3b
MACHINE := raspi3b
else ifeq ($(BOARD),xhci)
SOC := virt
TEXT_ADDR := 0x40081000
MACHINE := virt,highmem=off,virtualization=on -cpu cortex-a76 -m 512M -nodefaults -device qemu-xhci,id=xhci,addr=1
else ifeq ($(BOARD),gem)
SOC := zynqmp
MACHINE := xlnx-zcu102 -m 512M
else ifeq ($(BOARD),pi5)
# PCIe as the firmware leaves it with pciex4_reset=0.
MACHINE := raspi5b,pcie2-preinit=on
endif

KERNEL := $(addprefix $(KERNEL_DIR)/,main.go io.go network.go remote.go display.go font.go mmu_arm64.go $(SOC).go)
ifneq ($(BOARD),gem)
KERNEL += $(KERNEL_DIR)/pl011.go
endif
ifneq ($(filter pi5 xhci,$(BOARD)),)
KERNEL += $(KERNEL_DIR)/xhci.go $(KERNEL_DIR)/xhci_device.go
endif
ifneq ($(filter pi5 gem,$(BOARD)),)
KERNEL += $(KERNEL_DIR)/gem.go
endif
ifeq ($(BOARD),pi5)
KERNEL += $(KERNEL_DIR)/rp1.go
endif
ASM := $(KERNEL_DIR)/boot_arm64.s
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
	$(PIIMAGE) image $(BUILD)
ifneq ($(USB_IMAGE),)
	mv $(IMAGE) $(USB_IMAGE)
	@echo "USB test image (plain LAN console starts after DHCP): $(USB_IMAGE)"
else
	@echo "SD image: $(IMAGE)"
endif

ifeq ($(BOARD),pi5)
test: image
	@echo "QEMU has no Pi 5 model. Testing startup and HDMI on raspi3b."
	$(MAKE) -f kernel/pi/Makefile BOARD=raspi3b test
	@echo "Testing the Pi 5 USB driver with QEMU virt and a PCI xHCI controller."
	$(MAKE) -f kernel/pi/Makefile BOARD=xhci test
	$(MAKE) -f kernel/pi/Makefile BOARD=xhci-usb test
	@echo "Testing the Pi 5 Ethernet driver with a Cadence GEM on QEMU ZynqMP."
	$(MAKE) -f kernel/pi/Makefile BOARD=gem test
ifneq ($(PI5_QEMU),)
	@echo "Testing the Pi 5 image on an emulated Pi 5."
	$(PI_TEST)
endif
endif

BOOT := $(if $(filter xhci gem,$(BOARD)),$(BUILD)/kernel.elf,$(RAW))
PI_FLAGS := -M $(MACHINE) -kernel $(BOOT) -display none

ifneq ($(PI_REMOTE_PORT),)
PI_FORWARD := ,hostfwd=tcp:127.0.0.1:$(PI_REMOTE_PORT)-:2323
endif
ifeq ($(BOARD),pi5)
PI_QEMU := $(PI5_QEMU)
PI_NET := -nic user,ipv6=off$(PI_FORWARD) -device usb-kbd,bus=usb-bus.0
else ifeq ($(BOARD),gem)
PI_NET := -nic user,model=cadence_gem,ipv6=off$(PI_FORWARD)
else
PI_NET := -device usb-hub -device usb-kbd,port=1.1 -netdev user,id=eth$(PI_FORWARD) -device usb-net,port=1.2,netdev=eth
endif

run: $(BOOT)
	$(PI_QEMU) $(PI_FLAGS) $(PI_NET) -serial mon:stdio

PI_TEST = QEMU="$(PI_QEMU)" QEMUFLAGS="$(PI_FLAGS) -serial stdio -monitor none" \
	PI_BOARD=$(BOARD) PI_USB_TEST=$(if $(USB_IMAGE),1,0) go test -count=1 -tags=integration -run '^TestPi' ./test
ifneq ($(BOARD),pi5)
test: $(BOOT)
	$(PI_TEST)
endif
