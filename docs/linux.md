# Linux as a guest on Capybara

This demo boots a Linux kernel, runs BusyBox and a small benchmark, and powers down through Capybara's `/dev/kvm` interface. One [native C program](../tools/linux/main.c) contains the kernel and initial filesystem. It needs neither an installation ISO nor a second copy of QEMU inside Capybara.

## Try it

Use the [normal build tools](../README.md#requirements), Docker with Buildx and QEMU for the target CPU. Building the x86-64 kernel also uses Clang. Run one of these from the repository root.

| Guest | Make | Task |
| --- | --- | --- |
| ARM64 | `make run-linux ARCH=arm64` | `task run:linux` |
| x86-64 | `make run-linux ARCH=amd64` | `task run:linux:amd64` |
| x86-64 on the UEFI PC model | `make run-linux PLATFORM=pc` | |

The first build downloads Debian's Linux 6.12 source and BusyBox. Subsequent builds reuse Docker layers. The command prints the outer accelerator and starts the Linux VM automatically. At the Capybara prompt, type `attach linux`.

```text
capybara:/> attach linux
Starting Linux with /dev/kvm
Linux guest ready: Linux 6.12.122-capybara aarch64 GNU/Linux
linux # uname -m
aarch64
linux # /bench
linux # exit
```

The release depends on Debian's current patch level. The x86-64 shell reports `x86_64` on either AMD or Intel. After Linux exits, `start linux` followed by `attach linux` boots a fresh guest. Type `poweroff` at the Capybara prompt to close QEMU. Ctrl-T detaches and Ctrl-] stops a stuck guest.

**All guest changes are temporary.** The guest has one virtual CPU, 128 MiB of RAM, a RAM filesystem and a VirtIO console. It has no block device or network adapter. Capybara gives its native VMM a 256 MiB budget. The launcher uses a separate 64 MiB WFS2 image in QEMU snapshot mode. Your normal Capybara disk and Windows images stay untouched.

## Where the CPU runs

```mermaid
flowchart TB
    shell["BusyBox shell and /bench"]
    linux["Linux kernel · hvc0"]
    subgraph capy["Capybara OS"]
        vmm["Native linux.elf · boot loader and VirtIO MMIO console"]
        kvm["/dev/kvm · VM, memory slots and vCPU"]
        arm["ARM64 · EL2 and stage 2"]
        amd["AMD · SVM and NPT"]
        intel["Intel · VMX and EPT"]
        vmm -->|"ioctls and shared run page"| kvm
        kvm --> arm
        kvm --> amd
        kvm --> intel
    end
    shell --> linux
    linux <-->|"split queues in guest RAM"| vmm
    linux <-->|"guest entry and exits"| kvm
    vmm <--> tty["Capybara terminal"]
```

Capybara and its guest must have the same instruction set. The outer QEMU provides a development board for Capybara. Its `ACCEL` setting determines whether the physical CPU executes the guest instructions or the outer emulator translates them.

| Development host | Command or setting | Coverage |
| --- | --- | --- |
| Apple silicon with [nested HVF](https://developer.apple.com/documentation/hypervisor/apple-silicon) | `make test-linux` | Hardware-accelerated ARM64 with EL2 and GICv3, tested on an M4 Max |
| Any host with QEMU system emulation | `make test-linux ARCH=arm64 ACCEL=tcg` | Emulated ARM64 |
| Apple silicon or another host running QEMU TCG | `make test-linux ARCH=amd64 ACCEL=tcg` | Emulated AMD SVM and NPT, tested on microvm and the UEFI PC |
| Any host that can build [Bochs](https://bochs.sourceforge.io/doc/docbook/user/features.html) | `make test-vmx` | Emulated Intel Haswell with VMX and EPT |
| x86-64 Linux with [nested KVM](https://docs.kernel.org/virt/kvm/x86/running-nested-guests.html) | `make test-linux ARCH=amd64 ACCEL=kvm` | Uses the host CPU vendor. Hardware validation is still needed |
| ARM64 Linux with [nested KVM support](https://www.qemu.org/2025/08/26/qemu-10-1-0/) | `make test-linux ARCH=arm64 ACCEL=kvm` | Requires a host and QEMU that expose EL2. Hardware validation is still needed |

The demo uses one Capybara CPU by default. `CPUS=2` adds another CPU for Capybara while keeping Linux at one vCPU. The outer VM uses 1,024 MiB on ARM64 and 1,280 MiB on x86-64. The UEFI PC model uses 4,096 MiB.

On x86-64 Linux the demo and KVM tests default to KVM when the user can read and write the host's `/dev/kvm`. The outer hypervisor must also expose SVM or VMX. If it cannot, use `ACCEL=tcg` explicitly for the emulated AMD path. Capybara checks CPU features and firmware policy. A missing virtualization extension prevents the native VMM from opening `/dev/kvm`. On a physical PC, firmware must enable virtualization. A physical ARM64 board needs an EL2 entry path and compatible interrupt controller. The Raspberry Pi boot path does not provide these for this demo.

## The kernel interface

The VMM builds against the Linux [KVM UAPI](https://docs.kernel.org/virt/kvm/api.html). Only a trusted [native process](../tools/linux/linux.vm) with `hypervisor=on` can use it. The interface is a subset of API version 12. Check capabilities with `KVM_CHECK_EXTENSION`. This prototype has not been audited as an isolation boundary.

| Layer | Implementation |
| --- | --- |
| Shared API | [Descriptors and run pages](../kernel/kvm.go) and [VM lifetime](../kernel/hyp.go). Each VM has up to 32 private memory slots. Their backing ranges remain pinned while registered. |
| ARM64 | [Image and device tree](../tools/linux/arm64.c), [GICv3, timer and PSCI](../kernel/kvm_run_arm64.go), [EL2 entry](../kernel/hyp_arm64.s). SPI 33 signals console input and completions. The same ARM64 interface runs [Windows](windows.md) with QEMU providing a larger machine. |
| x86-64 | [bzImage boot](../tools/linux/amd64.c) follows the [32-bit Linux boot protocol](https://docs.kernel.org/arch/x86/boot.html). A userspace 8259 PIC and PIT supply IRQ 5 for the console and IRQ 0 for timekeeping. The VMM passes the TSC frequency to Linux. |
| AMD and Intel | [CPU state](../kernel/kvm_amd64.go), [CPUID and MSRs](../kernel/kvm_regs_amd64.go), [common exit handling](../kernel/kvm_run_amd64.go) and [assembly](../kernel/hyp_amd64.s) support one vCPU. [SVM](../kernel/svm_amd64.go) and [VMX](../kernel/vmx_amd64.go) use separate control structures and share [nested memory mapping](../kernel/hyp_amd64.go). |
| Devices | A [VirtIO MMIO console](../tools/linux/console.c) uses two [split queues](https://docs.oasis-open.org/virtio/virtio/v1.2/virtio-v1.2.html). The x86 kernel handles scalar port I/O and [decodes supported MMIO moves](../internal/vm/x86.go). It reports unsupported accesses to the VMM. |

The x86 implementation targets this small Linux machine. It lacks an in-kernel APIC, multiple vCPUs, a complete instruction emulator and the firmware and devices needed by Windows x64. The [Roomette](kernel.md#guest-memory-and-execution) application path remains available independently.

## Performance

Capybara backs eligible guest RAM with aligned 2 MiB blocks on first use. One clearing loop covers each block, and smaller or partially mapped regions keep 4 KiB pages. AMD reuses an ASID on the same CPU until the VM, CPU or mapping generation changes. Intel uses EPT invalidation and resumes the current VMCS across exits handled inside a single `KVM_RUN`.

When Linux is idle on ARM, the Capybara scheduler can sleep the vCPU until a timer or virtual interrupt arrives. A blocking terminal reader injects an interrupt for new data. On x86 the VMM waits for input and the next PIT deadline together on HLT. Linux uses tickless idle on both platforms. The active timer rates are 250 Hz on ARM and 100 Hz on x86, where handling a PIT tick involves the userspace PIC.

The console moves buffers through guest memory. The VMM uses MMIO for queue notifications and interrupt acknowledgements. The boot images use LZ4 for the initial filesystem and the x86 kernel. `/bench` times ten million integer updates, the first write to 16 MiB of anonymous memory and eight read passes over that memory. The expected checksum is `c63dbc153c6b3181`.

### Local measurements

These medians come from nine alternating runs of the first serial-console prototype and the tuned guest on the same Capybara kernel. Both used one outer CPU, one guest vCPU and 128 MiB of guest RAM on an M4 Max with QEMU 11.2.0 and Linux 6.12.122. The comparison includes changes to the guest configuration, logging, compression and device model. The serial prototype was a development build.

| Guest and outer accelerator | Build | Start to shell | Print 2 KiB | `KVM_RUN` calls |
| --- | --- | ---: | ---: | ---: |
| ARM64, HVF | Serial | 71.1 ms | 102.5 ms | 4,351 |
| ARM64, HVF | VirtIO | 31.1 ms | 8.1 ms | 333 |
| x86-64, TCG | Serial | 1,164 ms | 80.5 ms | 17,084 |
| x86-64, TCG | VirtIO | 344 ms | 10.3 ms | 1,260 |

The host measured time from `start linux` through the first shell prompt, excluding the build and Capybara startup. The output measurement includes entering the command and returning to the prompt. Both runs answered [BusyBox's cursor query](https://github.com/mirror/busybox/blob/master/libbb/lineedit.c) like an interactive terminal. The run count covers boot, a short sleep, `uname -m`, `/bench`, console output and shutdown. The normal integration test also checks wakeup after idle, so it makes additional calls.

The integer loop changed from 11.0 to 10.4 ms on ARM64 and from 12.7 to 11.8 ms on emulated x86-64. Most of the improvement was in boot and console I/O. The TCG measurements describe this development setup. They cannot predict native AMD or Intel performance.

## Build and verify

`make linux-demo ARCH=amd64` builds `build/amd64/linux/demo.img`. The native executable, Linux configuration and release are in the same directory. For ARM64 the directory is `build/linux/`. The [Dockerfile](../tools/linux/Dockerfile) cross-compiles on the build CPU and uses [a small kernel configuration](../tools/linux/kernel.sh). The initial filesystem contains [the init script](../tools/linux/init), BusyBox and [the benchmark](../tools/linux/bench.c).

```sh
make test-kvm NETWORK=off
make test-kvm NETWORK=off EL2=off
make test-kvm ARCH=amd64 NETWORK=off
make test-kvm ARCH=amd64 NETWORK=off ACCEL=tcg SVM=off
make test-linux LINUX_TEST_COUNT=5
make test-linux ARCH=amd64 LINUX_TEST_COUNT=5
make test-vmx
```

The [ABI tests](../test/kvm_test.go) check permission gating, vCPU execution, memory and cleanup. [The Linux integration test](../test/linux_guest_test.go) waits for a real shell, checks the architecture and timer, verifies the benchmark checksum and console output, wakes the guest after an idle period, and checks that shutdown returns all memory to Capybara.

`make test-vmx` [builds a private Bochs 3.1](../test/kvm/bochs/build.sh) with a pinned archive checksum. This requires a C++ toolchain, Make, curl, tar and Python 3. To reuse a compatible build, set `BOCHS=/path/to/bochs`. Enable VMX level 2 and the headless interface and disable A20 masking as in the script. The [test driver](../test/kvm/bochs/run.py) substitutes a RAM disk for the outer VirtIO storage and uses the same Capybara launcher, KVM backend and x86 guest binaries. It exercises the CPU path independently of the physical PC's UEFI and storage drivers.
