/* SPDX-License-Identifier: GPL-2.0-or-later */
/*
 * Local TPM 2.0 for the Capybara appliance. The usual swtpm control
 * protocol passes a Unix socket over SCM_RIGHTS, which Capybara does
 * not implement. Use libtpms in this process, one TPM per VM. Its
 * default storage callbacks use TPM_PATH in the VM's private WFS2.
 */
#include "qemu/osdep.h"
#include "qemu/error-report.h"
#include "qemu/module.h"
#include "system/tpm_backend.h"
#include "system/tpm_util.h"
#include "tpm_int.h"
#include <libtpms/tpm_library.h>
#include <libtpms/tpm_memory.h>
#include <libtpms/tpm_tis.h>

#define TYPE_LOCAL_TPM "tpm-emulator"

static bool claimed, running;
static uint8_t locality;

static TPM_RESULT get_locality(TPM_MODIFIER_INDICATOR *out, uint32_t number)
{
    *out = locality;
    return 0;
}

static TPMBackend *local_create(QemuOpts *opts)
{
    struct libtpms_callbacks callbacks = {
        .sizeOfStruct = sizeof(callbacks),
        .tpm_io_getlocality = get_locality,
    };

    if (claimed || !getenv("TPM_PATH") ||
        TPMLIB_ChooseTPMVersion(TPMLIB_TPM_VERSION_2) ||
        TPMLIB_RegisterCallbacks(&callbacks)) {
        error_report("Cannot configure private TPM 2.0");
        return NULL;
    }
    claimed = true;
    return TPM_BACKEND(object_new(TYPE_LOCAL_TPM));
}

static TPMVersion local_version(TPMBackend *tb)
{
    return TPM_VERSION_2_0;
}

static size_t local_size(TPMBackend *tb)
{
    return 4096;
}

static void local_stop(void)
{
    if (running) {
        TPMLIB_Terminate();
        running = false;
    }
}

static int local_start(TPMBackend *tb, size_t size)
{
    uint32_t minimum, maximum;
    local_stop();
    locality = 0;
    if (TPMLIB_SetBufferSize(size, &minimum, &maximum) != size ||
        TPMLIB_MainInit()) {
        error_report("Cannot initialize TPM 2.0 in %s", getenv("TPM_PATH"));
        return -1;
    }
    running = true;
    info_report("Capybara TPM 2.0 online");
    return 0;
}

static void local_request(TPMBackend *tb, TPMBackendCmd *cmd, Error **errp)
{
    uint8_t *response = NULL;
    uint32_t length = 0, alloc = 0;
    bool test = tpm_util_is_selftest(cmd->in, cmd->in_len);

    /* QEMU serializes requests, with exactly one worker active per TPM. */
    locality = cmd->locty;
    cmd->selftest_done = false;
    if (TPMLIB_Process(&response, &length, &alloc,
                       (uint8_t *)cmd->in, cmd->in_len) ||
        length < sizeof(struct tpm_resp_hdr) || length > cmd->out_len) {
        tpm_util_write_fatal_error_response(cmd->out, cmd->out_len);
        error_setg(errp, "TPM 2.0 command failed");
    } else {
        memcpy(cmd->out, response, length);
        cmd->selftest_done = test && !tpm_cmd_get_errcode(response);
    }
    TPM_Free(response);
}

static void local_cancel(TPMBackend *tb)
{
    TPMLIB_CancelCommand();
}

static TpmTypeOptions *local_options(TPMBackend *tb)
{
    TpmTypeOptions *o = g_new0(TpmTypeOptions, 1);
    o->type = TPM_TYPE_EMULATOR;
    o->u.emulator.data = g_new0(TPMEmulatorOptions, 1);
    o->u.emulator.data->chardev = g_strdup("in-process");
    return o;
}

static void local_finalize(Object *obj)
{
    local_stop();
    claimed = false;
}

static void local_class(ObjectClass *klass, const void *data)
{
    static const QemuOptDesc opts[] = { TPM_STANDARD_CMDLINE_OPTS, {} };
    TPMBackendClass *k = TPM_BACKEND_CLASS(klass);
    k->type = TPM_TYPE_EMULATOR;
    k->desc = "Local TPM 2.0 (libtpms)";
    k->opts = opts;
    k->create = local_create;
    k->startup_tpm = local_start;
    k->get_tpm_version = local_version;
    k->get_buffer_size = local_size;
    k->get_tpm_options = local_options;
    k->handle_request = local_request;
    k->cancel_cmd = local_cancel;
}

static void local_register(void)
{
    static const TypeInfo type = {
        .name = TYPE_LOCAL_TPM,
        .parent = TYPE_TPM_BACKEND,
        .instance_finalize = local_finalize,
        .class_init = local_class,
    };
    type_register_static(&type);
}
type_init(local_register)
