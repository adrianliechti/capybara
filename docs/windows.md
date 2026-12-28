# Windows on Capybara

A native ARM64 build of QEMU runs inside Capybara. Its standard KVM accelerator opens `/dev/kvm` and runs Windows at EL1. Capybara implements the ARM64 subset of the [Linux KVM API](https://docs.kernel.org/virt/kvm/api.html) needed by this machine. The Windows build has no TCG CPU emulator.

This is a prototype for trusted workloads. Avoid production credentials and sensitive data. Anyone with access to the machine image has the guest disk, UEFI variables and software TPM state. A local application can also control the unauthenticated VNC console.

## Start Windows

Use an Apple silicon Mac with [nested virtualization](https://developer.apple.com/documentation/hypervisor/apple-silicon), a recent `qemu-system-aarch64` with HVF, the usual Capybara tools, Docker Buildx and Python 3. Testing used an M4 Max and host QEMU 11.2.0. The outer machine uses four CPUs and 7 GiB of RAM. Have your own Windows 11 ARM64 ISO and a [VirtIO driver ISO](https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/) with ARM64 drivers.

```sh
make run-windows WINDOWS_ISO="/path/to/Win11_Arm64.iso" \
  VIRTIO_ISO="/path/to/virtio-win-0.1.302.iso"
```

The first run builds a [VMM and firmware bundle](../tools/windows/Dockerfile) with Docker, then [assembles the disk](../tools/windows/image.sh) locally. The ISO files stay on the host and are read into separate volumes. The VM sees read-only DVDs. The default `windows.img` is an 80 GiB sparse file with a blank 64 GiB Windows volume. Allow room for the media, build cache and disk writes. Set `WINDOWS_DISK` to keep it elsewhere. `make windows-demo` creates an image without booting and refuses to overwrite a file.

- **Windows window** — use the mouse and keyboard here. The launcher sends Space at the DVD prompt for an empty disk. You choose the edition, licence terms, partition, account and other settings.
- **Capybara terminal** — press Enter on a new disk to leave remote management off. The password prompt here controls Capybara SSH and SFTP. `ps` and `log windows` show the VMM status.
- **Next boot** — run `make run-windows` with the same disk path. Once Windows writes to the disk, the launcher lets UEFI choose the boot entry. Use `WINDOWS_BOOT=dvd` to boot the attached installer again or `WINDOWS_BOOT=disk` to suppress the boot key.
- **Shutdown** — shut down Windows in the guest. Wait for the VMM to exit, then type `poweroff` at the Capybara prompt. `kill windows` cuts guest power and can lose writes.

### Reconnect to the display

```sh
make view-windows
```

Closing the viewer leaves Windows running. Both Make targets also have Task equivalents, `task run:windows` and `task view:windows`. Set `WINDOWS_PORT` for a different port on both commands. `WINDOWS_VIEWER=off` starts the VM without a window. The Mac forwards only `127.0.0.1:15901` by default. The display offers VNC without a password. If macOS Screen Sharing asks for credentials, cancel it and use the [AppKit viewer](../tools/windows/viewer.m).

The viewer forwards physical keys, so select the matching keyboard layout in Windows. Both Shift keys work. Right Option acts as right Alt (AltGr). On the Swiss Windows layout, Right Option + 2 types `@` and Shift + 2 types `"`. Command-W or Command-Q closes the window. The screen is a scaled 800 × 600 RAM framebuffer. There is no accelerated GPU or USB security-key passthrough.

### Storage and network drivers

| Device | What to do |
| --- | --- |
| NVMe, the default | Windows includes the storage driver. Setup sees the blank disk immediately. |
| VirtIO Ethernet | Supply `VIRTIO_ISO` when creating the machine. At **Let's connect you to a network**, choose **Install driver** and browse to `NetKVM\w11\ARM64` on the VirtIO DVD. |
| VirtIO block, optional | On a fresh image set `WINDOWS_STORAGE=virtio` and supply `VIRTIO_ISO`. At disk selection use **Load driver** and browse to `viostor\w11\ARM64`. |

Without the driver ISO the default NVMe machine has no network adapter. A Windows 11 Home installation needs networking during first-run setup. Windows' [normal setup requirements](https://support.microsoft.com/en-us/windows/experience/compatibility/windows-11-system-requirements) include a Microsoft account. A [security key](https://support.microsoft.com/en-us/accounts-billing/security/create-save-passkey) authenticates an account. Windows also supports [switching to a local account](https://support.microsoft.com/en-us/accounts-billing/manage/change-from-a-local-account-to-a-microsoft-account-in-windows) after setup.

For a manual network check, Shift-F10 opens Command Prompt during setup. Use `diskpart`, `list volume`, then `exit` to identify the driver DVD. It was `E:` with both DVDs and `D:` after the installer was detached. Substitute its drive letter below.

```bat
pnputil /add-driver D:\NetKVM\w11\ARM64\netkvm.inf /install
ipconfig
curl http://www.msftconnecttest.com/connecttest.txt
```

Allow a few seconds for DHCP. Windows obtained `10.0.3.15` via gateway `10.0.3.2`. The adapter is backed by libslirp in the native VMM. Capybara's own VirtIO interface uses the separate outer QEMU network, normally `10.0.2.15`. Adding a NIC only to the outer VM would give connectivity to Capybara alone.

### Upgrade an installed machine

The VMM, configuration and libraries live inside each image. Building a new kernel alone leaves those files unchanged. Shut down the source machine first. The following command creates a new, bootable copy of an existing installation. It keeps the Windows disk, storage controller, firmware, variable store and TPM state, and detaches the Setup DVD. It reuses any existing driver volume.

```sh
make windows-upgrade WINDOWS_SOURCE=build/vm/windows-net.img WINDOWS_DISK=windows.img
make run-windows WINDOWS_DISK=windows.img
```

Add `VIRTIO_ISO=/path/to/virtio-win.iso` to the upgrade when the old image lacks the drivers. The clone uses APFS on macOS. Keep the original until you have checked the new disk. The upgrade refuses an open source or an existing destination. For the earlier prototype, `make run-windows` with no ISO and no existing destination looks for `build/vm/windows-net.img` first and `build/vm/windows.img` second. It upgrades a copy before starting. `make clean` preserves those two legacy paths. Keep other persistent disks outside `build/`.

## Architecture

```mermaid
flowchart TB
    win["Windows 11 ARM64 · two vCPUs · 4 GiB"]
    subgraph capy["Capybara OS"]
        qemu["Native QEMU · -accel kvm · -cpu host"]
        kernel["/dev/kvm · EL2 · stage 2 · GICv3 + ITS"]
        io["NVMe or VirtIO block · VirtIO net · TPM · USB · RAMFB"]
        storage["WFS2 volumes · network stack"]
        qemu -->|"KVM_RUN"| kernel
        kernel -->|"MMIO exits"| qemu
        qemu --- io
        io --> storage
    end
    win -->|"Guest CPU"| kernel
    win -->|"PCIe and USB"| io
    kernel --- outer["Outer QEMU virt · HVF · nested EL2"]
    storage --- outer
    outer --- mac["Apple silicon"]
    viewer["Mac viewer"] <-->|"Loopback VNC"| outer
```

The [outer VM](../Makefile) supplies Capybara's virtual hardware. Capybara starts the [native VMM](../tools/windows/windows.vm) with its own memory budget and three CPUs to schedule vCPU and I/O threads. AAVMF boots Windows using Microsoft-enrolled Secure Boot variables. QEMU's [virt board](https://www.qemu.org/docs/master/system/arm/virt.html) supplies ACPI, PCIe and the [virtual devices](../tools/windows/devices.cfg). The [TPM backend](../tools/windows/tpm.c) uses libtpms inside QEMU. The [VNC surface change](../tools/windows/qemu.patch) keeps pixels in process memory. Both changes are separate from QEMU's upstream KVM code.

## The kernel interface

Access requires `guest=native hypervisor=on`, ARM64 EL2 and GICv3. It is off by default. The VMM is an ordinary Linux ABI application. Capybara remains the host kernel. There is no Linux kernel or KVM module between Capybara and Windows.

| Responsibility | Implementation |
| --- | --- |
| VM and vCPU file descriptors | [API version 12, capabilities, memory slots, shared run page](../kernel/kvm.go), [ARM64 ioctls](../kernel/kvm_arm64.go) and [register access](../kernel/kvm_regs_arm64.go) |
| CPU execution | [Stage 2 and VMIDs](../kernel/hyp_arm64.go), [EL2 entry and exit](../kernel/hyp_arm64.s), [KVM_RUN, MMIO and PSCI](../kernel/kvm_run_arm64.go), [cycle counter](../kernel/kvm_pmu_arm64.go) |
| Interrupts | [Device ioctls, irqfd, ioeventfd and MSI](../kernel/kvm_device_arm64.go), [GICv3](../kernel/vgic_arm64.go) and [ITS](../kernel/vgic_its_arm64.go) |
| Guest disk | [Raw volumes](../kernel/volume.go) and [sector transfers](../kernel/disk.go) support requests split across unaligned I/O vectors, including UEFI's GPT reads. |

The VM uses private memory slots backed by the VMM's pages, mapped lazily with 4 KiB pages or aligned 2 MiB blocks. The kernel pins those ranges against removal or remapping until the slot is removed. A vCPU's shared `struct kvm_run` carries the reason for an exit and any MMIO data. The kernel keeps the guest context and pending access details separately. Windows uses the [GICv3](https://docs.kernel.org/virt/kvm/devices/arm-vgic-v3.html) and [ITS](https://docs.kernel.org/virt/kvm/devices/arm-vgic-its.html) for MSI-X interrupts from PCI devices.

The implementation supports up to eight vCPUs, 32 slots and 40-bit guest physical addresses. Probe features with `KVM_CHECK_EXTENSION`. It omits live migration, dirty logging, optional CPU extensions such as SVE and a general-purpose PMU. Test new VMMs against the advertised subset. This prototype has not been audited as an isolation boundary.

## Verification

```sh
make test-kvm NETWORK=off
make test-kvm NETWORK=off EL2=off
make test-kvm NETWORK=off ACCEL=tcg
make test-windows-viewer
make test-windows WINDOWS_ISO="/path/to/Win11_Arm64.iso" \
  VIRTIO_ISO="/path/to/virtio-win-0.1.302.iso"
```

- [The test VMM](../test/kvm/main.c) builds against `<linux/kvm.h>` with Docker and runs a [small EL1 guest](../test/kvm/guest.S) directly. It checks VM creation, memory and register state, MMIO, read-only flash writes, timer notifications, preemption, interrupt delivery, CPU startup, reset, raw I/O and resource reclamation. The integration test also checks disabled permissions. The second command verifies the device is unavailable without EL2. The third tests the ABI under an emulated **outer** CPU, useful on other hosts.
- The macOS [viewer tests](../tools/windows/viewer_test.m) exercise framebuffer decoding, scaling, both Shift keys, Caps Lock and focus changes. The [launcher tests](../tools/windows/run_test.py) check boot selection, busy ports and protection of open or existing disks. Neither needs an ISO.
- `make test-windows` requires HVF with nested virtualization. It uses a separate installer image under `build/vm/` and an outer disk snapshot. It checks the EL2, TPM and firmware startup messages and saves `build/vm/setup.png`. [Screen detection](../tools/windows/run.py) uses the English International 25H2 language picker. To test the alternate disk controller add `WINDOWS_STORAGE=virtio`. Equivalent Task targets are `test:kvm` and `test:windows`.

### Observed on the M4 Max

| Check | Result |
| --- | --- |
| Windows 11 ARM64 25H2 | Setup reached the language picker in 34 s with NVMe and 31 s with VirtIO block. Each time is a single run including UEFI. A manual Home run passed the hardware check and stopped at the licence page. |
| Installed system | A copy of an existing NVMe installation booted to first-run setup, restarted and shut down cleanly, Windows build 10.0.26200.8037. No Microsoft account was used in these tests. |
| Firmware | `Confirm-SecureBootUEFI` returned true. `tpmtool getdeviceinformation` reported an initialized TPM 2.0. A software TPM has no hardware root of trust. |
| Ethernet | The ARM64 NetKVM driver from virtio-win 0.1.302 started, obtained a DHCP address and reached Microsoft's connectivity endpoint before and after restart. |
| Optional storage | In WinPE, `drvload E:\viostor\w11\ARM64\viostor.inf` followed by DiskPart's `list disk` showed the 64 GiB drive online. Boot from an installed VirtIO system remains unverified. |

These checks cover Setup and an existing installation. They do not establish desktop performance, Windows Update reliability or [full Windows hardware support](https://learn.microsoft.com/en-us/windows/whats-new/windows-11-requirements).

## Why this stack

| Option | Fit for Windows |
| --- | --- |
| [QEMU](https://www.qemu.org/docs/master/system/introduction.html) with the KVM ABI | Reuses the firmware interfaces, ACPI, PCIe and devices Windows needs. Capybara can implement the same guest execution interface for another VMM later. |
| [Firecracker](https://github.com/firecracker-microvm/firecracker/blob/main/FAQ.md) | Targets Linux and OSv guests on Linux KVM. The Windows machine model and firmware integration would be new work. |
| [Cloud Hypervisor](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/windows.md) and [OpenVMM](https://openvmm.dev/guide/user_guide/openvmm.html) | Useful references. Running either would require verifying its CPU, runtime, interrupt and I/O dependencies against Capybara. |
| [Roomette](https://github.com/adrianliechti/roomette/blob/5b0a3b03bd5cebecce73af3525307fd5abed2b49/accel/README.md) | Accelerates Linux applications under a WebAssembly Linux kernel. Windows needs a privileged CPU for its own kernel. Roomette's [VirtIO queues](https://github.com/adrianliechti/roomette/tree/5b0a3b03bd5cebecce73af3525307fd5abed2b49/internal/virtio) and [device wiring](https://github.com/adrianliechti/roomette/blob/5b0a3b03bd5cebecce73af3525307fd5abed2b49/devices.go) could inform a smaller VMM. Reuse would need a guest-memory adapter, PCI transport and interrupt integration. |

On a supported physical ARM64 machine Capybara could own EL2 directly, removing the outer QEMU and HVF. That needs board-specific boot, timer and interrupt work. The current [Pi boot path](../kernel/pi_arm64.s) drops to EL1 before relocation. Physical Windows hosting has not been demonstrated.

The [Linux guest](linux.md) exercises AMD SVM/NPT and Intel VMX/EPT through the same descriptor model. The x86-64 interface currently handles one vCPU with a userspace PIC and PIT. Windows x64 still needs a compatible x86 VMM and CPU model, APIC interrupts, firmware, ACPI and TPM integration, plus installation and driver tests. [Nested testing](https://docs.kernel.org/virt/kvm/x86/running-nested-guests.html) needs the outer host to expose the relevant extensions. Apple silicon can only emulate x86-64.

A replacement for the inner QEMU could start with the test VMM and add firmware loading, ACPI, PCIe, TPM, storage, input and display. My rough estimate for one experienced VMM engineer reusing firmware and TPM libraries is **2–4 engineer-months** to reach ARM64 Setup, **6–12 total** for reliable installation, reboot, networking and recovery, and **another 3–6** for initial AMD64 bring-up on suitable hardware. These are planning estimates. Firmware compatibility, drivers and validation on physical machines carry the greatest uncertainty.
