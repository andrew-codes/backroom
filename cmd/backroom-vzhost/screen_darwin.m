#import <Cocoa/Cocoa.h>
#import <Virtualization/Virtualization.h>
#include <stdlib.h>
#include <string.h>
#include "screen_darwin.h"

// The host process never becomes the active app: the activation policy is
// "prohibited" (no Dock icon, cannot take focus) and the offscreen window is
// ordered to the back without activating, so the user's focus is untouched.

static NSWindow *gWindow;
static VZVirtualMachineView *gView;

void bk_init_app(int accessory) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:accessory ? NSApplicationActivationPolicyAccessory : NSApplicationActivationPolicyProhibited];
    }
}

void bk_run_app(void) { [NSApp run]; }

static void setErr(char *buf, size_t n, const char *msg) {
    if (buf && n) { strncpy(buf, msg, n - 1); buf[n - 1] = 0; }
}

static void ensureView(void *vmp, int width, int height) {
    if (!gWindow) {
        NSRect frame = NSMakeRect(-30000, -30000, width, height);
        gWindow = [[NSWindow alloc] initWithContentRect:frame
                                              styleMask:NSWindowStyleMaskBorderless
                                                backing:NSBackingStoreBuffered
                                                  defer:NO];
        gWindow.releasedWhenClosed = NO;
        gWindow.ignoresMouseEvents = YES;
        gWindow.hasShadow = NO;
        gWindow.level = NSNormalWindowLevel - 1;
        gView = [[VZVirtualMachineView alloc] initWithFrame:NSMakeRect(0, 0, width, height)];
        gView.capturesSystemKeys = NO;
        gView.virtualMachine = (__bridge VZVirtualMachine *)vmp;
        gWindow.contentView = gView;
        [gWindow setFrame:frame display:NO];
        [gWindow orderBack:nil];
        // Let the framebuffer reach the layer before the first capture.
        [[NSRunLoop currentRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:0.5]];
    }
}

static int shoot(void *vmp, int width, int height, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    ensureView(vmp, width, height);
    NSRect bounds = gView.bounds;
    [gView layoutSubtreeIfNeeded];
    [gView displayIfNeeded];
    NSBitmapImageRep *rep = [gView bitmapImageRepForCachingDisplayInRect:bounds];
    if (!rep) { setErr(errbuf, errlen, "cannot allocate bitmap"); return 1; }
    [gView cacheDisplayInRect:bounds toBitmapImageRep:rep];
    NSData *png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
    if (!png) { setErr(errbuf, errlen, "cannot encode PNG"); return 1; }
    *len = png.length;
    *out = malloc(*len);
    memcpy(*out, png.bytes, *len);
    return 0;
}

int bk_screenshot(void *vm, int width, int height, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    __block int rc = 1;
    void (^work)(void) = ^{
        @autoreleasepool { rc = shoot(vm, width, height, out, len, errbuf, errlen); }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_sync(dispatch_get_main_queue(), work);
    return rc;
}

// Input is delivered to the offscreen view, never through the window server,
// so the host cursor and keyboard focus are not involved.

static void sendFlags(unsigned short code, NSEventModifierFlags flags) {
    NSEvent *ev = [NSEvent keyEventWithType:NSEventTypeFlagsChanged
                                   location:NSZeroPoint
                              modifierFlags:flags
                                  timestamp:[NSProcessInfo processInfo].systemUptime
                               windowNumber:gWindow.windowNumber
                                    context:nil
                                 characters:@""
                charactersIgnoringModifiers:@""
                                  isARepeat:NO
                                    keyCode:code];
    [gView flagsChanged:ev];
}

static void sendKey(unsigned short code, NSEventModifierFlags flags, NSString *chars) {
    // Modifiers reach the guest as separate flagsChanged events around the key.
    static const struct { NSEventModifierFlags flag; unsigned short code; } mods[] = {
        {NSEventModifierFlagControl, 59}, {NSEventModifierFlagOption, 58},
        {NSEventModifierFlagShift, 56}, {NSEventModifierFlagCommand, 55},
    };
    NSEventModifierFlags held = 0;
    for (size_t i = 0; i < sizeof mods / sizeof mods[0]; i++) {
        if (flags & mods[i].flag) { held |= mods[i].flag; sendFlags(mods[i].code, held); }
    }
    for (int down = 1; down >= 0; down--) {
        NSEvent *ev = [NSEvent keyEventWithType:down ? NSEventTypeKeyDown : NSEventTypeKeyUp
                                       location:NSZeroPoint
                                  modifierFlags:flags
                                      timestamp:[NSProcessInfo processInfo].systemUptime
                                   windowNumber:gWindow.windowNumber
                                        context:nil
                                     characters:chars
                    charactersIgnoringModifiers:chars
                                      isARepeat:NO
                                        keyCode:code];
        if (down) [gView keyDown:ev]; else [gView keyUp:ev];
    }
    for (size_t i = sizeof mods / sizeof mods[0]; i-- > 0;) {
        if (flags & mods[i].flag) { held &= ~mods[i].flag; sendFlags(mods[i].code, held); }
    }
}

int bk_key(void *vm, int width, int height, unsigned short code, unsigned long flags, const char *chars) {
    __block int rc = 0;
    void (^work)(void) = ^{
        @autoreleasepool {
            ensureView(vm, width, height);
            sendKey(code, (NSEventModifierFlags)flags, [NSString stringWithUTF8String:chars]);
        }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_sync(dispatch_get_main_queue(), work);
    return rc;
}

// bk_pointer sends a pointer event. kind: 0 move, 1 click. x, y are in view
// points measured from the top-left corner.
int bk_pointer(void *vm, int width, int height, int kind, double x, double y) {
    void (^work)(void) = ^{
        @autoreleasepool {
            ensureView(vm, width, height);
            NSPoint p = NSMakePoint(x, gView.bounds.size.height - y);
            NSTimeInterval t = [NSProcessInfo processInfo].systemUptime;
            NSInteger win = gWindow.windowNumber;
            NSEvent *mv = [NSEvent mouseEventWithType:NSEventTypeMouseMoved location:p modifierFlags:0 timestamp:t windowNumber:win context:nil eventNumber:0 clickCount:0 pressure:0];
            [gView mouseMoved:mv];
            if (kind == 1) {
                NSEvent *dn = [NSEvent mouseEventWithType:NSEventTypeLeftMouseDown location:p modifierFlags:0 timestamp:t windowNumber:win context:nil eventNumber:1 clickCount:1 pressure:1];
                NSEvent *up = [NSEvent mouseEventWithType:NSEventTypeLeftMouseUp location:p modifierFlags:0 timestamp:t windowNumber:win context:nil eventNumber:1 clickCount:1 pressure:0];
                [gView mouseDown:dn];
                [gView mouseUp:up];
            }
        }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_sync(dispatch_get_main_queue(), work);
    return 0;
}
