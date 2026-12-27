// Local AppKit display for the 800x600 RAMFB used by the Windows demo.
// run.py hands us a connected, shared RFB socket on stdin, already
// negotiated for the raw encoding and little-endian BGRX pixels.
#import <Cocoa/Cocoa.h>
#include <arpa/inet.h>
#include <errno.h>
#include <signal.h>
#include <unistd.h>

enum { Width = 800, Height = 600, Stride = 4 * Width };

static BOOL receiveBytes(void *buffer, size_t count) {
    uint8_t *p = buffer;
    while (count) {
        ssize_t n = read(STDIN_FILENO, p, count);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) return NO;
        p += n;
        count -= n;
    }
    return YES;
}

// Only the main thread writes to the socket.
static void sendBytes(const uint8_t *bytes, size_t count) {
    while (count) {
        ssize_t n = write(STDIN_FILENO, bytes, count);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) {
            [NSApp terminate:nil];
            return;
        }
        bytes += n;
        count -= n;
    }
}

static void requestFrame(BOOL incremental) {
    uint8_t request[] = {3, incremental, 0, 0, 0, 0, Width >> 8, Width & 255,
                         Height >> 8, Height & 255};
    sendBytes(request, sizeof(request));
}

static BOOL receiveFrame(uint8_t *pixels) {
    uint8_t message;
    do {
        if (!receiveBytes(&message, 1)) return NO;
    } while (message == 2); // bell
    uint8_t header[3];
    if (message != 0 || !receiveBytes(header, sizeof(header))) return NO;
    unsigned count = (header[1] << 8) | header[2];
    while (count--) {
        uint16_t rect[6];
        if (!receiveBytes(rect, sizeof(rect))) return NO;
        unsigned x = ntohs(rect[0]), y = ntohs(rect[1]);
        unsigned w = ntohs(rect[2]), h = ntohs(rect[3]);
        if (rect[4] || rect[5] || x + w > Width || y + h > Height) return NO;
        for (unsigned row = y; row < y + h; ++row) {
            if (!receiveBytes(pixels + row * Stride + x * 4, w * 4)) return NO;
        }
    }
    return YES;
}

static void keyEvent(uint16_t key, BOOL down) {
    if (!key) return;
    uint8_t msg[] = {4, down, 0, 0, 0, 0, key >> 8, key & 255};
    sendBytes(msg, sizeof(msg));
}

// Use physical Mac keys. QEMU translates US keysyms into USB keyboard
// positions and Windows applies the keyboard layout chosen in Setup.
static const uint16_t keys[128] = {
    [0]='a','s','d','f','h','g','z','x','c','v',0x3c,'b','q','w','e','r',
    [16]='y','t','1','2','3','4','6','5','=','9','7','-','8','0',']','o',
    [32]='u','[','i','p',0xff0d,'l','j','\'','k',';','\\',',','/','n','m','.',
    [48]=0xff09,' ','\x60',0xff08, [53]=0xff1b,
    [56]=0xffe1,0xffe5,0xffe9,0xffe3,0xffe2,0xffea,0xffe4,
    [65]='.',[67]='*',[69]='+',[75]='/',[76]=0xff0d,[78]='-',[81]='=',
    [82]='0','1','2','3','4','5','6','7', [91]='8','9',
    [96]=0xffc2,0xffc3,0xffc4,0xffc0,0xffc5,0xffc6, [103]=0xffc8,
    [109]=0xffc7, [111]=0xffc9, [114]=0xff63,0xff50,0xff55,0xffff,
    [118]=0xffc1,0xff57,0xffbf,0xff56,0xffbe,0xff51,0xff53,0xff54,0xff52,
};

@interface GuestView : NSView <NSWindowDelegate> {
    NSData *screen;
    // Retain the exact RFB keysym until key-up, even if Shift changes.
    uint16_t held[128];
    uint8_t buttons;
    NSPoint lastPoint;
}
- (void)start;
@end

@implementation GuestView
- (BOOL)acceptsFirstResponder { return YES; }
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }

- (void)start {
    requestFrame(NO);
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSMutableData *buffer = [NSMutableData dataWithLength:Stride * Height];
        while (receiveFrame(buffer.mutableBytes)) {
            @autoreleasepool {
                NSData *snapshot = [buffer copy];
                dispatch_sync(dispatch_get_main_queue(), ^{
                    self->screen = snapshot;
                    [self setNeedsDisplay:YES];
                    requestFrame(YES);
                });
            }
        }
        dispatch_async(dispatch_get_main_queue(), ^{ [NSApp terminate:nil]; });
    });
}

- (void)drawRect:(NSRect)dirty {
    if (!screen) return;
    CGDataProviderRef data = CGDataProviderCreateWithCFData((__bridge CFDataRef)screen);
    CGColorSpaceRef rgb = CGColorSpaceCreateDeviceRGB();
    CGImageRef image = CGImageCreate(Width, Height, 8, 32, Stride, rgb,
        kCGBitmapByteOrder32Little | kCGImageAlphaNoneSkipFirst, data, NULL,
        false, kCGRenderingIntentDefault);
    CGContextDrawImage(NSGraphicsContext.currentContext.CGContext, self.bounds, image);
    CGImageRelease(image);
    CGColorSpaceRelease(rgb);
    CGDataProviderRelease(data);
}

- (void)releaseKey:(unsigned)code {
    if (code < 128 && held[code]) {
        keyEvent(held[code], NO);
        held[code] = 0;
    }
}

- (void)keyDown:(NSEvent *)event {
    unsigned code = event.keyCode;
    if (event.modifierFlags & NSEventModifierFlagCommand) {
        if (code == 12 || code == 13) [self.window performClose:nil];
        return;
    }
    if (code >= 128 || !keys[code] || event.isARepeat || held[code]) return;

    BOOL shift = (event.modifierFlags & NSEventModifierFlagShift) != 0;
    BOOL caps = (event.modifierFlags & NSEventModifierFlagCapsLock) != 0;
    // The window may have gained focus while Shift was already down.
    if (shift && !held[56] && !held[60]) {
        held[56] = keys[56];
        keyEvent(held[56], YES);
    } else if (!shift) {
        [self releaseKey:56];
        [self releaseKey:60];
    }

    // QEMU uses the case of the keysym to synchronize Caps Lock. Sending
    // Shift + 'a' makes it toggle Caps Lock and type a lowercase letter.
    uint16_t symbol = keys[code];
    if (symbol >= 'a' && symbol <= 'z' && shift != caps) symbol -= 'a' - 'A';
    held[code] = symbol;
    keyEvent(symbol, YES);
}

- (void)keyUp:(NSEvent *)event {
    [self releaseKey:event.keyCode];
}

- (void)flagsChanged:(NSEvent *)event {
    unsigned code = event.keyCode;
    NSEventModifierFlags flag;
    switch (code) {
        case 56: case 60: flag = NSEventModifierFlagShift; break;
        case 59: case 62: flag = NSEventModifierFlagControl; break;
        case 58: case 61: flag = NSEventModifierFlagOption; break;
        case 57: // macOS signals each Caps Lock toggle once.
            keyEvent(keys[code], YES);
            keyEvent(keys[code], NO);
            return;
        default: return;
    }
    // A key-up can arrive after focus loss already released everything.
    if (flag == NSEventModifierFlagShift && !(event.modifierFlags & flag)) {
        [self releaseKey:56];
        [self releaseKey:60];
    } else if ((event.modifierFlags & flag) && !held[code]) {
        held[code] = keys[code];
        keyEvent(held[code], YES);
    } else {
        [self releaseKey:code];
    }
}

- (void)pointer:(NSPoint)point mask:(uint8_t)mask {
    lastPoint = point;
    int x = point.x * Width / self.bounds.size.width;
    int y = Height - 1 - (int)(point.y * Height / self.bounds.size.height);
    x = MAX(0, MIN(x, Width - 1));
    y = MAX(0, MIN(y, Height - 1));
    uint8_t msg[] = {5, mask, x >> 8, x & 255, y >> 8, y & 255};
    sendBytes(msg, sizeof(msg));
}
- (void)mouseMoved:(NSEvent *)e {
    [self pointer:[self convertPoint:e.locationInWindow fromView:nil] mask:buttons];
}
- (void)mouseDown:(NSEvent *)e { buttons |= 1; [self mouseMoved:e]; }
- (void)mouseUp:(NSEvent *)e { buttons &= ~1; [self mouseMoved:e]; }
- (void)mouseDragged:(NSEvent *)e { [self mouseMoved:e]; }
- (void)otherMouseDown:(NSEvent *)e {
    if (e.buttonNumber == 2) {
        buttons |= 2;
        [self mouseMoved:e];
    }
}
- (void)otherMouseUp:(NSEvent *)e {
    if (e.buttonNumber == 2) {
        buttons &= ~2;
        [self mouseMoved:e];
    }
}
- (void)otherMouseDragged:(NSEvent *)e { [self mouseMoved:e]; }
- (void)rightMouseDown:(NSEvent *)e { buttons |= 4; [self mouseMoved:e]; }
- (void)rightMouseUp:(NSEvent *)e { buttons &= ~4; [self mouseMoved:e]; }
- (void)rightMouseDragged:(NSEvent *)e { [self mouseMoved:e]; }
- (void)scrollWheel:(NSEvent *)e {
    if (!e.deltaY) return;
    [self pointer:[self convertPoint:e.locationInWindow fromView:nil]
            mask:buttons | (e.deltaY > 0 ? 8 : 16)];
    [self pointer:lastPoint mask:buttons];
}
- (void)windowDidResignKey:(NSNotification *)note {
    for (unsigned code = 0; code < 128; ++code) {
        [self releaseKey:code];
    }
    if (buttons) {
        buttons = 0;
        [self pointer:lastPoint mask:0];
    }
}
- (void)windowWillClose:(NSNotification *)note { [NSApp terminate:nil]; }
@end

int main(void) {
    @autoreleasepool {
        signal(SIGPIPE, SIG_IGN);
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
        NSRect bounds = NSMakeRect(0, 0, Width, Height);
        NSWindow *window = [[NSWindow alloc] initWithContentRect:bounds
            styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                      NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable
            backing:NSBackingStoreBuffered defer:NO];
        window.title = @"Windows 11 — Capybara OS";
        window.contentAspectRatio = bounds.size;
        window.contentMinSize = NSMakeSize(400, 300);
        window.acceptsMouseMovedEvents = YES;
        window.releasedWhenClosed = NO;
        GuestView *view = [[GuestView alloc] initWithFrame:bounds];
        window.contentView = view;
        window.delegate = view;
        [window center];
        [window makeKeyAndOrderFront:nil];
        [window makeFirstResponder:view];
        [NSApp activateIgnoringOtherApps:YES];
        [view start];
        [NSApp run];
    }
    return 0;
}
