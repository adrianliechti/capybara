# Common bare-metal Go build. Each target selects its own build directory,
# kernel sources, assembly entry points and link address.
MODULE := $(shell awk '$$1 == "module" { print $$2; exit }' go.mod)
LIB := $(BUILD)/$(MODULE)/internal
FS := $(filter-out %_test.go,$(wildcard internal/fs/*.go))
GOROOT_DIR := $(shell go env GOROOT)
TARGET := GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0
# The Go 1.27 SIMD API is experimental. Keep the flag local to this
# kernel and the memory benchmark. Older Go versions use portable Go.
SIMD ?= $(if $(filter go1.27%,$(shell go env GOVERSION)),on,off)
CHECKSUM := internal/checksum/crc.go internal/checksum/fletcher.go internal/checksum/scan.go
ifeq ($(SIMD),on)
SIMD_ENV := GOEXPERIMENT=simd
CHECKSUM += internal/checksum/vector.go internal/checksum/count_$(ARCH).go
KERNEL_PACKAGES += simd/archsimd
else ifeq ($(SIMD),off)
SIMD_ENV := GOEXPERIMENT=
CHECKSUM += internal/checksum/portable.go
else
$(error SIMD must be on or off)
endif
KGO := $(TARGET) $(SIMD_ENV) go tool
# Use module-relative source locations in the kernel's PC/line tables.
TRIMPATH := -trimpath "$(CURDIR)=>$(MODULE);$(GOROOT_DIR)=>go"
AS := $(KGO) asm $(TRIMPATH) -I "$(GOROOT_DIR)/pkg/include"
COMPILE := $(KGO) compile $(TRIMPATH) -dwarf=false -wb=false -pack -I $(BUILD) -I $(BUILD)/stdlib
OBJECTS := $(addprefix $(BUILD)/,$(notdir $(ASM:.s=.o)))

$(BUILD) $(LIB):
	mkdir -p $@

# Avoid reusing incompatible archives after a toolchain or package change.
TOOLCHAIN := $(BUILD)/.toolchain
TOOLCHAIN_FLAGS := $(TARGET) $(SIMD_ENV) $(KERNEL_PACKAGES)
.PHONY: force
force:
$(TOOLCHAIN): force | $(BUILD)
	@{ go version; echo "$(TOOLCHAIN_FLAGS)"; } | cmp -s - $@ || { go version; echo "$(TOOLCHAIN_FLAGS)"; } > $@

$(BUILD)/runtime.a: kernel/runtime/runtime.go kernel/runtime/memory.go kernel/runtime/$(ARCH).s $(MAKEFILE_LIST) $(TOOLCHAIN)
	$(COMPILE) -p runtime -+ -o $@ $(filter %.go,$^)
	$(AS) -p runtime -o $(BUILD)/runtime.o kernel/runtime/$(ARCH).s
	$(KGO) pack r $@ $(BUILD)/runtime.o

BLOCK := $(filter-out %_test.go,$(wildcard internal/block/*.go))
$(LIB)/block.a: $(BLOCK) go.mod $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/block -o $@ $(BLOCK)

# Collect the kernel's standard packages once, with the same experiment
# settings as the kernel. Several packages can depend on math/bits.
ifneq ($(KERNEL_PACKAGES),)
STDLIB := $(BUILD)/stdlib.list
$(STDLIB): $(TOOLCHAIN) $(MAKEFILE_LIST)
	$(TARGET) $(SIMD_ENV) go list -export -deps -f '{{if .Export}}{{.ImportPath}} {{.Export}}{{end}}' $(KERNEL_PACKAGES) > $@.tmp
	while read -r pkg file; do \
		mkdir -p "$(BUILD)/stdlib/$$(dirname "$$pkg")"; \
		cp "$$file" "$(BUILD)/stdlib/$$pkg.a" || exit 1; \
	done < $@.tmp
	mv $@.tmp $@
endif

$(LIB)/checksum.a: $(CHECKSUM) $(STDLIB) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/checksum -o $@ $(CHECKSUM)

$(LIB)/fs.a: $(FS) $(LIB)/block.a $(LIB)/checksum.a
	$(COMPILE) -p $(MODULE)/internal/fs -o $@ $(FS)

MEDIA := $(filter-out %_test.go,$(wildcard internal/media/*.go))
$(LIB)/media.a: $(MEDIA) $(LIB)/fs.a
	$(COMPILE) -p $(MODULE)/internal/media -o $@ $(MEDIA)

SHELL_GO := $(filter-out %_test.go,$(wildcard internal/shell/*.go))
$(LIB)/shell.a: $(SHELL_GO) $(LIB)/media.a
	$(COMPILE) -p $(MODULE)/internal/shell -o $@ $(SHELL_GO)

NET := $(filter-out %_test.go,$(wildcard internal/netstack/*.go))
$(LIB)/buffer.a: internal/buffer/copy.go $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/buffer -o $@ $<

$(LIB)/netstack.a: $(NET) $(LIB)/buffer.a $(LIB)/checksum.a $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/netstack -o $@ $(NET)

$(OBJECTS): $(BUILD)/%.o: $(KERNEL_DIR)/%.s $(MAKEFILE_LIST) $(TOOLCHAIN)
	$(AS) -p main -o $@ $<

$(BUILD)/kernel.elf: $(KERNEL) $(OBJECTS) $(BUILD)/runtime.a $(LIB)/shell.a
	$(AS) -p main -gensymabis -o $(BUILD)/symabis $(ASM)
	$(COMPILE) -p main -symabis $(BUILD)/symabis -o $(BUILD)/main.a $(KERNEL)
	$(KGO) pack r $(BUILD)/main.a $(OBJECTS)
	$(KGO) link -w -d $(KERNEL_LDFLAGS) -L $(BUILD) -L $(BUILD)/stdlib -E _start -T $(TEXT_ADDR) -R 0x1000 -o $@ $(BUILD)/main.a
