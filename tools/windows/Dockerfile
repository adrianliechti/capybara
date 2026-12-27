# Cross-build a small, native Linux ABI executable for Capybara on arm64.
FROM debian:trixie-slim AS firmware
RUN apt-get update && apt-get install -y --no-install-recommends qemu-efi-aarch64 \
    && mkdir -p /out/root \
    && cp -L /usr/share/AAVMF/AAVMF_CODE.ms.fd /out/root/uefi.fd \
    && cp -L /usr/share/AAVMF/AAVMF_VARS.ms.fd /out/vars.fd \
    && cp /usr/share/doc/qemu-efi-aarch64/copyright /out/edk2-licenses.txt
FROM alpine:3.23 AS build
RUN apk add --no-cache build-base glib-dev pixman-dev dtc-dev zlib-dev linux-headers \
    python3 py3-tomli py3-setuptools ninja meson perl bison flex bash
WORKDIR /qemu
COPY --from=release qemu-10.1.5.tar.xz /tmp/source.tar.xz
RUN echo '1f1209b4db82e6c4417eaf6e7e0b073563572a042d9fb7492b084ba65a9c0693  /tmp/source.tar.xz' | sha256sum -c - \
    && tar xJf /tmp/source.tar.xz --strip-components=1
# Only adapt the VNC surface allocation and use an in-process software
# TPM. The CPU accelerator, interrupt controller and KVM code are upstream.
COPY qemu.patch /tmp/
COPY tpm.c backends/tpm/tpm_emulator.c
RUN apk add --no-cache libtpms-dev libslirp-dev
RUN patch -p1 < /tmp/qemu.patch \
    && echo "system_ss.add(cc.find_library('tpms'))" >> backends/tpm/meson.build
# The virt board also references the PCIe and CXL bridge code.
RUN printf '%s\n' CONFIG_ARM_VIRT=y CONFIG_CXL=y CONFIG_PXB=y CONFIG_PCIE_PORT=y \
    CONFIG_PCI_BRIDGE=y CONFIG_CXL_MEM_DEVICE=y CONFIG_SPDM_SOCKET=y \
    CONFIG_USB_XHCI_PCI=y CONFIG_USB_HID=y CONFIG_USB_STORAGE_CLASSIC=y \
    CONFIG_NVME_PCI=y CONFIG_VIRTIO_PCI=y CONFIG_VIRTIO_BLK=y CONFIG_VIRTIO_RNG=y \
    CONFIG_TPM_TIS_SYSBUS=y CONFIG_TPM_EMULATOR=y CONFIG_VIRTIO_NET=y \
    > configs/devices/aarch64-softmmu/default.mak
RUN ./configure --target-list=aarch64-softmmu --without-default-features \
    --without-default-devices --enable-system --enable-kvm --disable-tcg --enable-vnc --enable-tpm \
    --enable-pixman --enable-fdt=system --enable-slirp --disable-werror --disable-debug-info \
    --disable-docs --disable-tools --disable-guest-agent --disable-download
RUN ninja -C build -j8 qemu-system-aarch64
RUN set -eu; mkdir -p /out/root/lib /out/root/keymaps /out/root/tpm; \
    cp build/qemu-system-aarch64 /out/qemu; strip /out/qemu; \
    /out/qemu -accel help | grep -x kvm; \
    if /out/qemu -accel help | grep -x tcg; then exit 1; fi; \
    ldd /out/qemu | awk '$2 == "=>" {print $3} $1 ~ /^\// {print $1}' | \
    while read -r lib; do cp -L "$lib" /out/root/lib/; done; \
    cp pc-bios/keymaps/en-us /out/root/keymaps/
FROM scratch
COPY --from=build /out/ /
COPY --from=firmware /out/ /
