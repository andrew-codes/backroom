#import <Cocoa/Cocoa.h>
#import <Virtualization/Virtualization.h>
#import <IOSurface/IOSurface.h>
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

// framebufferSurface returns the IOSurface the guest's display is presented
// from, or NULL until the first frame has arrived.
static IOSurfaceRef framebufferSurface(void) {
    NSView *fb = gView.subviews.firstObject;
    id contents = fb.layer.contents;
    if (contents && CFGetTypeID((__bridge CFTypeRef)contents) == IOSurfaceGetTypeID()) {
        return (__bridge IOSurfaceRef)contents;
    }
    return NULL;
}

static unsigned char *encode(NSBitmapImageRep *rep, size_t *len) {
    NSData *png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
    if (!png) return NULL;
    *len = png.length;
    unsigned char *out = malloc(*len);
    memcpy(out, png.bytes, *len);
    return out;
}

// shootSurface encodes the guest framebuffer straight from its IOSurface,
// ignoring alpha. A Linux guest writes XRGB pixels with the X byte 0, which
// the view treats as alpha; a view capture would come out black.
static int shootSurface(IOSurfaceRef surf, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    uint32_t fmt = IOSurfaceGetPixelFormat(surf);
    if (fmt != 'BGRA' && fmt != 'RGBA') { setErr(errbuf, errlen, "unsupported framebuffer pixel format"); return 1; }
    size_t w = IOSurfaceGetWidth(surf), h = IOSurfaceGetHeight(surf);
    NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithBitmapDataPlanes:NULL
                                                                    pixelsWide:w
                                                                    pixelsHigh:h
                                                                 bitsPerSample:8
                                                               samplesPerPixel:3
                                                                      hasAlpha:NO
                                                                      isPlanar:NO
                                                                colorSpaceName:NSDeviceRGBColorSpace
                                                                   bytesPerRow:0
                                                                  bitsPerPixel:0];
    if (!rep) { setErr(errbuf, errlen, "cannot allocate bitmap"); return 1; }
    IOSurfaceLock(surf, kIOSurfaceLockReadOnly, NULL);
    const unsigned char *base = IOSurfaceGetBaseAddress(surf);
    size_t stride = IOSurfaceGetBytesPerRow(surf);
    for (size_t y = 0; y < h; y++) {
        const unsigned char *src = base + y * stride;
        unsigned char *dst = rep.bitmapData + y * rep.bytesPerRow;
        for (size_t x = 0; x < w; x++) {
            dst[x * 3 + 0] = src[x * 4 + (fmt == 'BGRA' ? 2 : 0)];
            dst[x * 3 + 1] = src[x * 4 + 1];
            dst[x * 3 + 2] = src[x * 4 + (fmt == 'BGRA' ? 0 : 2)];
        }
    }
    IOSurfaceUnlock(surf, kIOSurfaceLockReadOnly, NULL);
    *out = encode(rep, len);
    if (!*out) { setErr(errbuf, errlen, "cannot encode PNG"); return 1; }
    return 0;
}

static int shoot(void *vmp, int width, int height, int direct, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    ensureView(vmp, width, height);
    if (direct) {
        IOSurfaceRef surf = framebufferSurface();
        if (!surf) { setErr(errbuf, errlen, "the guest has not drawn a frame yet"); return 1; }
        return shootSurface(surf, out, len, errbuf, errlen);
    }
    NSRect bounds = gView.bounds;
    [gView layoutSubtreeIfNeeded];
    [gView displayIfNeeded];
    NSBitmapImageRep *rep = [gView bitmapImageRepForCachingDisplayInRect:bounds];
    if (!rep) { setErr(errbuf, errlen, "cannot allocate bitmap"); return 1; }
    [gView cacheDisplayInRect:bounds toBitmapImageRep:rep];
    *out = encode(rep, len);
    if (!*out) { setErr(errbuf, errlen, "cannot encode PNG"); return 1; }
    return 0;
}

// bk_attach puts the guest display into the offscreen view. Attach a Linux
// guest at boot: its view shows nothing until the next frame after attaching,
// and a text console only sends frames when the text changes.
void bk_attach(void *vm, int width, int height) {
    void (^work)(void) = ^{
        @autoreleasepool { ensureView(vm, width, height); }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_sync(dispatch_get_main_queue(), work);
}

int bk_screenshot(void *vm, int width, int height, int direct, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    __block int rc = 1;
    void (^work)(void) = ^{
        @autoreleasepool { rc = shoot(vm, width, height, direct, out, len, errbuf, errlen); }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_sync(dispatch_get_main_queue(), work);
    return rc;
}

// Input is delivered to the offscreen view, never through the window server,
// so the host cursor and keyboard focus are not involved.

// Device-dependent modifier bits (IOLLEvent.h NX_DEVICE*KEYMASK): a guest that
// is not macOS needs to know which side's key changed.
static NSEventModifierFlags deviceBit(unsigned short code, NSEventModifierFlags flags) {
    switch (code) {
    case 59: return (flags & NSEventModifierFlagControl) ? 0x1 : 0;   // left control
    case 56: return (flags & NSEventModifierFlagShift) ? 0x2 : 0;     // left shift
    case 55: return (flags & NSEventModifierFlagCommand) ? 0x8 : 0;   // left command
    case 58: return (flags & NSEventModifierFlagOption) ? 0x20 : 0;   // left option
    default: return 0;
    }
}

static void sendFlags(unsigned short code, NSEventModifierFlags flags) {
    NSEvent *ev = [NSEvent keyEventWithType:NSEventTypeFlagsChanged
                                   location:NSZeroPoint
                              modifierFlags:flags | deviceBit(code, flags)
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
