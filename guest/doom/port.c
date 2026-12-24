// The system interfaces that Linux Doom normally implements with X11 and
// a multiplayer network driver.
#include <stdio.h>
#include <string.h>
#include <unistd.h>

#include "d_main.h"
#include "doomdef.h"
#include "doomstat.h"
#include "i_net.h"
#include "i_system.h"
#include "i_video.h"
#include "m_argv.h"
#include "v_video.h"
#include "w_wad.h"
#include "z_zone.h"
#include "_cgo_export.h"

_Static_assert(TICKS_PER_SECOND == TICRATE, "Display rate differs from game rate");

static controls input;
static int needs_input = 1;
static frame video;
int displaytic;

void run(int argc, char **argv)
{
    myargc = argc;
    myargv = argv;
    D_DoomMain();
}

// A WAD lump or save file can exceed Capybara's single-read limit.
int read_all(int fd, void *buffer, int length)
{
    int count = 0;
    while (count < length) {
        int n = read(fd, (byte *)buffer + count, length - count);
        if (n <= 0)
            I_Error("Short read after %d of %d bytes", count, length);
        count += n;
    }
    return count;
}

void I_InitNetwork(void)
{
    static doomcom_t game = {
        .id = DOOMCOM_ID, .numplayers = 1, .numnodes = 1, .ticdup = 1
    };
    doomcom = &game;
}

void I_NetCmd(void) { I_Error("Only single-player games are supported"); }

void I_InitGraphics(void)
{
    I_SetPalette(W_CacheLumpName("PLAYPAL", PU_CACHE));
    display(NULL, &input);
    displaytic = 1;
}

void I_SetPalette(byte *palette)
{
    for (int i = 0; i < sizeof(video.palette); i++)
        video.palette[i] = gammatable[usegamma][palette[i]];
}

void I_ReadScreen(byte *pixels)
{
    memcpy(pixels, screens[0], sizeof(video.pixels));
}

void I_FinishUpdate(void)
{
    I_ReadScreen(video.pixels);
    mix(&video);
    // During a melt the engine draws many frames without reading input.
    // Leave local events in the queue until a game tic can use them.
    display(&video, needs_input ? &input : NULL);
    needs_input = 0;
    displaytic++;
}

// Draw only on the completed copy, leaving the engine's screen intact.
void cheat_prompt(const char *code)
{
    extern void M_WriteText(int x, int y, char *string);
    char prompt[64];
    snprintf(prompt, sizeof(prompt), "CHEAT > %.16s_\nENTER TO SEND    ESC TO CANCEL", code);
    byte *old = screens[0];
    screens[0] = video.pixels;
    memset(video.pixels, 0, 29 * SCREENWIDTH);
    M_WriteText(6, 5, prompt);
    screens[0] = old;
}

void I_StartFrame(void) {}
void I_ShutdownGraphics(void) {}
void I_UpdateNoBlit(void) {}

static void post(evtype_t type, byte key)
{
    event_t event = {type, key};
    D_PostEvent(&event);
}

void I_StartTic(void)
{
    static byte held[256];
    static int buttons;
    byte down[256] = {0};
    needs_input = 1;

    // Release missing keys, then post presses in typing order. Movement
    // aliases belong in G_BuildTiccmd so they never interrupt cheat codes.
    if (!input.text)
        for (int i = 0; i < sizeof(input.keys); i++)
            down[input.keys[i]] = 1;
    for (int key = 1; key < 256; key++) {
        if (held[key] && !down[key]) {
            post(ev_keyup, key);
            held[key] = 0;
        }
    }
    for (int i = 0; i < sizeof(input.keys); i++) {
        byte key = input.keys[i];
        if (!key || held[key])
            continue;
        if (input.text) {
            // All the taps occur in one tic so typing never moves or fires.
            if (gamestate == GS_LEVEL && !menuactive && !demoplayback &&
                ((key >= 'a' && key <= 'z') || (key >= '0' && key <= '9'))) {
                post(ev_keydown, key);
                post(ev_keyup, key);
            }
            input.keys[i] = 0;
        } else {
            post(ev_keydown, key);
            held[key] = 1;
        }
    }
    if (input.turn || input.buttons != buttons) {
        buttons = input.buttons;
        event_t e = {ev_mouse, buttons, input.turn * 4, 0};
        D_PostEvent(&e);
        input.turn = 0;
    }
}
