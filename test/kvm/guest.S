// Run entirely at EL1 with the guest MMU off.
.section .rodata
.balign 4
.global guest, end_guest, irq_guest, secondary, spin, reset_guest
guest:
    mov x0, #42
    str x0, [x1]
    ldr w2, [x3]
    str x2, [x3, #8]
    ldrsb x2, [x3]
    mrs x4, mpidr_el1
    // Write to an already mapped, read-only page (pflash).
    adr x5, guest
    str w0, [x5]
    mov w0, #0x84000000
    movk w0, #8
    hvc #0
    b .

irq_guest:
    // x0 = distributor, x1 = redistributor, x2 = ITS, x3 = RAM.
    // x4 is a userspace doorbell, x5 points to the secondary entry.
    mov x6, #1
    msr icc_sre_el1, x6
    isb
    mov x6, #255
    msr icc_pmr_el1, x6
    mov x6, #1
    msr icc_igrpen1_el1, x6
    mov w6, #2
    str w6, [x0]
    mov w6, #256
    str w6, [x0, #0x84]
    str w6, [x0, #0x104]

    // GICR_PROPBASER and PENDBASER. Enable physical LPIs.
    add x6, x3, #4, lsl #12
    orr x6, x6, #15
    str x6, [x1, #0x70]
    add x6, x3, #16, lsl #12
    str x6, [x1, #0x78]
    mov w6, #1
    str w6, [x1]
    // GITS_CBASER, BASER0 and BASER1.
    orr x6, x3, #0x8000000000000000
    str x6, [x2, #0x80]
    add x6, x6, #1, lsl #12
    str x6, [x2, #0x100]
    add x6, x6, #1, lsl #12
    str x6, [x2, #0x108]
    mov w6, #1
    str w6, [x2]
    mov w6, #96
    str x6, [x2, #0x88]
    ldr x7, [x2, #0x90]
    mov w6, #42
    str w6, [x4]      // ioeventfd
    str x7, [x4, #8]  // userspace injects SPI 40 and an MSI
    isb
    mrs x8, icc_iar1_el1
    msr icc_eoir1_el1, x8
    isb
    mrs x9, icc_iar1_el1
    msr icc_eoir1_el1, x9
    isb
    mrs x10, icc_iar1_el1
    mov w0, #0xc4000000
    movk w0, #3
    mov x1, #1
    mov x2, x5
    mov x3, #123
    hvc #0 // PSCI CPU_ON
    mov x11, x0
    mov w0, #0x84000000
    movk w0, #8
    hvc #0
    b .

secondary:
    mov x1, x0
    mrs x2, mpidr_el1
    mov w0, #0x84000000
    movk w0, #8
    hvc #0 // PSCI SYSTEM_OFF
    b .

spin:
    add x6, x6, #1
    b spin
reset_guest:
    mov w0, #0x84000000
    movk w0, #9
    hvc #0 // PSCI SYSTEM_RESET
    b .
end_guest:
