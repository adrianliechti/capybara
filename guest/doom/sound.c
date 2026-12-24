// Play only the sound effects in the user's IWAD. A DMX sound has an
// eight-byte little-endian header followed by unsigned 8-bit mono samples.
#include <limits.h>
#include <stdio.h>

#include "i_sound.h"
#include "w_wad.h"
#include "z_zone.h"
#include "port.h"

typedef struct {
    const byte *samples;
    unsigned length, step;
    uint64_t position; // 16 fractional bits
    int left, right, handle;
} voice;

enum { VOICES = 8 };
static voice voices[VOICES];

int I_GetSfxLumpNum(sfxinfo_t *sfx)
{
    char name[9];
    if (sfx->link)
        sfx = sfx->link;
    snprintf(name, sizeof(name), "ds%.6s", sfx->name);
    return W_CheckNumForName(name);
}

int I_SoundIsPlaying(int handle)
{
    if (handle < 0)
        return 0;
    voice *v = &voices[handle % VOICES];
    return v->samples && v->handle == handle;
}

void I_StopSound(int handle)
{
    if (I_SoundIsPlaying(handle))
        voices[handle % VOICES].samples = NULL;
}

void I_UpdateSoundParams(int handle, int volume, int sep, int pitch)
{
    if (!I_SoundIsPlaying(handle))
        return;
    voice *v = &voices[handle % VOICES];
    v->left = volume * (255 - sep);
    v->right = volume * sep;
}

int I_StartSound(int id, int volume, int sep, int pitch, int priority)
{
    int lump = S_sfx[id].lumpnum;
    if (lump < 0 || W_LumpLength(lump) < 8)
        return -1;
    const byte *p = W_CacheLumpNum(lump, PU_SOUND);
    unsigned rate = p[2] | p[3] << 8;
    unsigned length = p[4] | p[5] << 8 | p[6] << 16 | (unsigned)p[7] << 24;
    if (p[0] != 3 || p[1] != 0 || !rate || length > W_LumpLength(lump) - 8)
        return -1;

    // The engine can query an old handle after its slot has been reused.
    static unsigned next;
    for (int i = 0; i < VOICES; i++) {
        int handle = next++ & INT_MAX;
        voice *v = &voices[handle % VOICES];
        if (v->samples)
            continue;
        *v = (voice){
            .handle = handle, .samples = p + 8, .length = length,
            .step = (uint64_t)rate * pitch * 512 / SAMPLE_RATE
        };
        I_UpdateSoundParams(handle, volume, sep, pitch);
        return handle;
    }
    return -1;
}

static int16_t clip(int sample)
{
    sample /= 16;
    return sample > 32767 ? 32767 : sample < -32768 ? -32768 : sample;
}

void mix(frame *out)
{
    for (int i = 0; i < SAMPLE_RATE / TICRATE; i++) {
        int left = 0, right = 0;
        for (int j = 0; j < VOICES; j++) {
            voice *v = &voices[j];
            if (!v->samples)
                continue;
            if ((v->position >> 16) >= v->length) {
                v->samples = NULL;
                continue;
            }
            int sample = v->samples[v->position >> 16] - 128;
            v->position += v->step;
            left += sample * v->left;
            right += sample * v->right;
        }
        out->sound[i][0] = clip(left);
        out->sound[i][1] = clip(right);
    }
}

void I_InitSound(void) {}
void I_SetChannels(void) {}
void I_UpdateSound(void) {}
void I_SubmitSound(void) {}
void I_ShutdownSound(void) {}

// As in Linux Doom, there is no music synthesizer.
void I_InitMusic(void) {}
void I_ShutdownMusic(void) {}
void I_SetMusicVolume(int volume) {}
void I_PauseSong(int handle) {}
void I_ResumeSong(int handle) {}
int I_RegisterSong(void *data) { return 0; }
void I_PlaySong(int handle, int looping) {}
void I_StopSong(int handle) {}
void I_UnRegisterSong(int handle) {}
