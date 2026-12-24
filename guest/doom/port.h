// Both Capybara targets are little-endian. Each game tic exchanges one
// snapshot of the controls for a palette, pixels and a tic of stereo PCM.
#ifndef CAPYBARA_PORT_H
#define CAPYBARA_PORT_H

#include <stdint.h>

enum { SAMPLE_RATE = 11025, TICKS_PER_SECOND = 35 };

typedef struct {
    int16_t turn;
    uint8_t buttons;
    uint8_t keys[16];
    uint8_t text; // send the keys as ordered taps instead of holding them
} controls;

typedef struct {
    uint8_t palette[256 * 3];
    uint8_t pixels[320 * 200];
    int16_t sound[SAMPLE_RATE / TICKS_PER_SECOND][2];
} frame;

int read_all(int fd, void *buffer, int length);
void mix(frame *out);
void cheat_prompt(const char *code);
void run(int argc, char **argv);

#endif
