# Common bare-metal Go build. Each target selects its own build directory,
# kernel sources, assembly entry points and link address.
MODULE := $(shell awk '$$1 == "module" { print $$2; exit }' go.mod)
LIB := $(BUILD)/$(MODULE)/internal
FS := internal/fs/fs.go internal/fs/layout.go
GOROOT_DIR := $(shell go env GOROOT)
TARGET := GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0
ifeq ($(ARCH),arm)
TARGET += GOARM=7,softfloat
endif
KGO := $(TARGET) go tool
# Use module-relative source locations in the kernel's PC/line tables.
TRIMPATH := -trimpath "$(CURDIR)=>$(MODULE);$(GOROOT_DIR)=>go"
AS := $(KGO) asm $(TRIMPATH) -I "$(GOROOT_DIR)/pkg/include"
COMPILE := $(KGO) compile $(TRIMPATH) -dwarf=false -wb=false -pack -I $(BUILD)
OBJECTS := $(addprefix $(BUILD)/,$(notdir $(ASM:.s=.o)))

$(BUILD) $(LIB):
	mkdir -p $@

# Avoid reusing incompatible archives after a Go toolchain change.
TOOLCHAIN := $(BUILD)/.toolchain
.PHONY: force
force:
$(TOOLCHAIN): force | $(BUILD)
	@go version | cmp -s - $@ || go version > $@

$(BUILD)/runtime.a: kernel/runtime/runtime.go kernel/runtime/$(ARCH).s $(MAKEFILE_LIST) $(TOOLCHAIN)
	$(COMPILE) -p runtime -+ -o $@ $<
	$(AS) -p runtime -o $(BUILD)/runtime.o kernel/runtime/$(ARCH).s
	$(KGO) pack r $@ $(BUILD)/runtime.o
ifeq ($(ARCH),arm)
	# These leaf routines follow the installed compiler's ARM calling convention.
	@set -e; for name in memclr memmove duff; do \
		$(AS) -p runtime -o $(BUILD)/$$name.o "$(GOROOT_DIR)/src/runtime/$$name"_arm.s; \
		$(KGO) pack r $@ $(BUILD)/$$name.o; \
	done
endif

$(LIB)/block.a: internal/block/block.go go.mod $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/block -o $@ $<

$(LIB)/fs.a: $(FS) $(LIB)/block.a
	$(COMPILE) -p $(MODULE)/internal/fs -o $@ $(FS)

$(LIB)/shell.a: internal/shell/shell.go $(LIB)/fs.a
	$(COMPILE) -p $(MODULE)/internal/shell -o $@ $<

NET := $(filter-out %_test.go,$(wildcard internal/netstack/*.go))
$(LIB)/netstack.a: $(NET) $(MAKEFILE_LIST) $(TOOLCHAIN) | $(LIB)
	$(COMPILE) -p $(MODULE)/internal/netstack -o $@ $(NET)

$(OBJECTS): $(BUILD)/%.o: $(KERNEL_DIR)/%.s $(MAKEFILE_LIST) $(TOOLCHAIN)
	$(AS) -p main -o $@ $<

$(BUILD)/kernel.elf: $(KERNEL) $(OBJECTS) $(BUILD)/runtime.a $(LIB)/shell.a
	$(AS) -p main -gensymabis -o $(BUILD)/symabis $(ASM)
	$(COMPILE) -p main -symabis $(BUILD)/symabis -o $(BUILD)/main.a $(KERNEL)
	$(KGO) pack r $(BUILD)/main.a $(OBJECTS)
	$(KGO) link -w -d $(KERNEL_LDFLAGS) -L $(BUILD) -E _start -T $(TEXT_ADDR) -R 0x1000 -o $@ $(BUILD)/main.a
