# Separate output directory so test device drivers cannot leak into any
# normal kernel, update, disk or firmware image.
ARCH := amd64
override BUILD := build/amd64/bochs
NETWORK := off
include Makefile
KERNEL := $(filter-out kernel/devices_amd64.go,$(KERNEL)) test/kvm/bochs/devices_amd64.go
$(BUILD)/kernel.elf: test/kvm/bochs/devices_amd64.go
