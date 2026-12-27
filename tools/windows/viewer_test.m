// In-process checks with a local socket pair. No VM, GUI window or ISO.
#import <Cocoa/Cocoa.h>
#include <assert.h>
#include <sys/socket.h>

#define main viewerMain
#import "viewer.m"
#undef main

static int peer;

static void expectBytes(const uint8_t *expected, size_t n) {
    uint8_t got[16];
    assert(n <= sizeof(got));
    assert(recv(peer, got, n, MSG_WAITALL) == (ssize_t)n);
    assert(memcmp(got, expected, n) == 0);
}

#define EXPECT(...) expectBytes((const uint8_t[]){__VA_ARGS__}, \
                                sizeof((const uint8_t[]){__VA_ARGS__}))

static void testFrame(void) {
    requestFrame(NO);
    EXPECT(3, 0, 0, 0, 0, 0, 3, 32, 2, 88);
    requestFrame(YES);
    EXPECT(3, 1, 0, 0, 0, 0, 3, 32, 2, 88);

    // Bell, then a 2x2 rectangle in the bottom-right corner.
    uint8_t packet[] = {
        2, 0, 0, 0, 1,
        3, 30, 2, 86, 0, 2, 0, 2, 0, 0, 0, 0,
        1, 2, 3, 0, 4, 5, 6, 0,
        7, 8, 9, 0, 10, 11, 12, 0,
    };
    uint8_t *pixels = calloc(Height, Stride);
    assert(write(peer, packet, sizeof(packet)) == sizeof(packet));
    assert(receiveFrame(pixels));
    assert(pixels[0] == 0);
    assert(memcmp(pixels + (Height - 1) * Stride - 8, packet + 17, 8) == 0);
    assert(memcmp(pixels + Height * Stride - 8, packet + 25, 8) == 0);
    packet[6]++; // one pixel too far right
    assert(write(peer, packet, 17) == 17);
    assert(!receiveFrame(pixels));
    packet[6]--;
    packet[16] = 1; // unrequested encoding
    assert(write(peer, packet, 17) == 17);
    assert(!receiveFrame(pixels));
    free(pixels);
}

static NSEvent *key(NSEventType type, unsigned short code, NSEventModifierFlags flags) {
    return [NSEvent keyEventWithType:type location:NSZeroPoint modifierFlags:flags
        timestamp:0 windowNumber:0 context:nil characters:@"" charactersIgnoringModifiers:@""
        isARepeat:NO keyCode:code];
}

static void testInput(void) {
    GuestView *view = [[GuestView alloc] initWithFrame:NSMakeRect(0, 0, 400, 300)];
    [view pointer:NSMakePoint(200, 150) mask:1];
    EXPECT(5, 1, 1, 144, 1, 43);
    [view pointer:NSMakePoint(800, -1) mask:0];
    EXPECT(5, 0, 3, 31, 2, 87);
    [view pointer:NSMakePoint(-1, 310) mask:0];
    EXPECT(5, 0, 0, 0, 0, 0);
    [view keyDown:key(NSEventTypeKeyDown, 48, 0)];
    EXPECT(4, 1, 0, 0, 0, 0, 0xff, 0x09);
    [view keyUp:key(NSEventTypeKeyUp, 48, 0)];
    EXPECT(4, 0, 0, 0, 0, 0, 0xff, 0x09);

    // Losing focus with Shift and A held must release both. A late
    // flagsChanged notification must not synthesize a new Shift press.
    [view flagsChanged:key(NSEventTypeFlagsChanged, 56, NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0xff, 0xe1);
    [view keyDown:key(NSEventTypeKeyDown, 0, NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0, 'A');
    [view windowDidResignKey:[NSNotification notificationWithName:NSWindowDidResignKeyNotification
                                                            object:nil]];
    EXPECT(4, 0, 0, 0, 0, 0, 0, 'A');
    EXPECT(4, 0, 0, 0, 0, 0, 0xff, 0xe1);
    [view flagsChanged:key(NSEventTypeFlagsChanged, 56, 0)];
    [view keyUp:key(NSEventTypeKeyUp, 0, 0)];

    // Right Shift, released before the letter, and then plain typing.
    [view flagsChanged:key(NSEventTypeFlagsChanged, 60, NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0xff, 0xe2);
    [view keyDown:key(NSEventTypeKeyDown, 6, NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0, 'Z');
    [view flagsChanged:key(NSEventTypeFlagsChanged, 60, 0)];
    EXPECT(4, 0, 0, 0, 0, 0, 0xff, 0xe2);
    [view keyUp:key(NSEventTypeKeyUp, 6, 0)];
    EXPECT(4, 0, 0, 0, 0, 0, 0, 'Z');
    [view keyDown:key(NSEventTypeKeyDown, 6, 0)];
    EXPECT(4, 1, 0, 0, 0, 0, 0, 'z');
    [view keyUp:key(NSEventTypeKeyUp, 6, 0)];
    EXPECT(4, 0, 0, 0, 0, 0, 0, 'z');

    // Caps Lock inverts Shift. Reconstruct a Shift held across focus gain.
    NSEventModifierFlags caps = NSEventModifierFlagCapsLock;
    [view keyDown:key(NSEventTypeKeyDown, 0, caps)];
    EXPECT(4, 1, 0, 0, 0, 0, 0, 'A');
    [view keyUp:key(NSEventTypeKeyUp, 0, caps)];
    EXPECT(4, 0, 0, 0, 0, 0, 0, 'A');
    [view keyDown:key(NSEventTypeKeyDown, 0, caps | NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0xff, 0xe1);
    EXPECT(4, 1, 0, 0, 0, 0, 0, 'a');
    [view keyUp:key(NSEventTypeKeyUp, 0, caps)];
    EXPECT(4, 0, 0, 0, 0, 0, 0, 'a');
    [view flagsChanged:key(NSEventTypeFlagsChanged, 56, caps)];
    EXPECT(4, 0, 0, 0, 0, 0, 0xff, 0xe1);

    // Keep the physical number key. Windows applies Shift and its own
    // layout, which may use a different shifted symbol than macOS.
    [view flagsChanged:key(NSEventTypeFlagsChanged, 56, NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0xff, 0xe1);
    [view keyDown:key(NSEventTypeKeyDown, 19, NSEventModifierFlagShift)];
    EXPECT(4, 1, 0, 0, 0, 0, 0, '2');
    [view keyUp:key(NSEventTypeKeyUp, 19, NSEventModifierFlagShift)];
    EXPECT(4, 0, 0, 0, 0, 0, 0, '2');
    [view flagsChanged:key(NSEventTypeFlagsChanged, 56, 0)];
    EXPECT(4, 0, 0, 0, 0, 0, 0xff, 0xe1);
    uint8_t extra;
    assert(recv(peer, &extra, 1, MSG_DONTWAIT) < 0 && errno == EAGAIN);
}

int main(void) {
    @autoreleasepool {
        int fds[2];
        assert(socketpair(AF_UNIX, SOCK_STREAM, 0, fds) == 0);
        assert(dup2(fds[0], STDIN_FILENO) == STDIN_FILENO);
        close(fds[0]);
        peer = fds[1];
        struct timeval timeout = {2, 0};
        for (int i = 0; i < 2; ++i) {
            assert(setsockopt(i ? peer : STDIN_FILENO, SOL_SOCKET,
                SO_RCVTIMEO, &timeout, sizeof(timeout)) == 0);
        }
        testFrame();
        testInput();
        close(peer);
        puts("Windows viewer framebuffer and input checks passed");
    }
    return 0;
}
