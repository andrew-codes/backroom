#import <Cocoa/Cocoa.h>
#import <Virtualization/Virtualization.h>
#import <IOSurface/IOSurface.h>
#import <Metal/Metal.h>
#import <QuartzCore/QuartzCore.h>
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

// framebufferLayer returns the layer that shows the guest's display, or nil
// until the view has one.
static CALayer *framebufferLayer(CALayer *layer) {
    if (layer.contents) return layer;
    for (CALayer *sub in layer.sublayers) {
        CALayer *found = framebufferLayer(sub);
        if (found) return found;
    }
    return nil;
}

// framebufferSurface returns the IOSurface the guest's display is presented
// from, or NULL until the first frame has arrived.
static IOSurfaceRef framebufferSurface(void) {
    id contents = framebufferLayer(gView.layer).contents;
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
    if (fmt != 'BGRA' && fmt != 'RGBA') { setErr(errbuf, errlen, "unsupported framebuffer pixel format"); return BK_FAILED; }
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
    if (!rep) { setErr(errbuf, errlen, "cannot allocate bitmap"); return BK_FAILED; }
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
    if (!*out) { setErr(errbuf, errlen, "cannot encode PNG"); return BK_FAILED; }
    return BK_OK;
}

// renderContents draws the contents of a layer over a background color into
// pixels, BGRA with the bottom row first as Core Animation has it.
static void renderContents(CALayer *layer, NSColor *background, id<MTLCommandQueue> queue, id<MTLTexture> texture, uint32_t *pixels) {
    // The renderer gets layers of its own that share the contents. It takes
    // the layer it draws away from the window, and a layer outside a window
    // stops at the frame it has: every later screenshot would show that one.
    CALayer *root = [CALayer layer], *copy = [CALayer layer];
    root.frame = CGRectMake(0, 0, texture.width, texture.height);
    root.backgroundColor = background.CGColor;
    copy.frame = [layer convertRect:layer.bounds toLayer:gView.layer];
    copy.contents = layer.contents;
    copy.contentsGravity = layer.contentsGravity;
    copy.contentsRect = layer.contentsRect;
    [root addSublayer:copy];

    CGColorSpaceRef srgb = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    CARenderer *renderer = [CARenderer rendererWithMTLTexture:texture
                                                      options:@{kCARendererColorSpace: (__bridge id)srgb,
                                                                kCARendererMetalCommandQueue: queue}];
    renderer.layer = root;
    renderer.bounds = root.frame;
    [CATransaction flush];
    [renderer beginFrameAtTime:CACurrentMediaTime() timeStamp:NULL];
    [renderer addUpdateRect:renderer.bounds];
    [renderer render];
    [renderer endFrame];
    // CARenderer commits its work to the queue without waiting for it. A later
    // buffer on the same queue finishes after it.
    id<MTLCommandBuffer> after = [queue commandBuffer];
    [after commit];
    [after waitUntilCompleted];
    CGColorSpaceRelease(srgb);
    [texture getBytes:pixels
          bytesPerRow:texture.width * sizeof *pixels
           fromRegion:MTLRegionMake2D(0, 0, texture.width, texture.height)
          mipmapLevel:0];
}

// shootLayer renders the guest's display in this process. A macOS guest is
// drawn through a CAMetalLayer. NSView's own capture leaves that layer black,
// and the window server hands out its picture only to a login session at the
// desktop, not to one over SSH. CARenderer needs neither.
static int shootLayer(int width, int height, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    CALayer *layer = framebufferLayer(gView.layer);
    if (!layer) return BK_NO_FRAME;
    id<MTLDevice> device = MTLCreateSystemDefaultDevice();
    id<MTLCommandQueue> queue = [device newCommandQueue];
    if (!queue) { setErr(errbuf, errlen, "macOS gave this process no GPU to draw the guest display with"); return BK_FAILED; }
    MTLTextureDescriptor *desc = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatBGRA8Unorm
                                                                                    width:width
                                                                                   height:height
                                                                                mipmapped:NO];
    desc.usage = MTLTextureUsageRenderTarget | MTLTextureUsageShaderRead;
    desc.storageMode = MTLStorageModeShared;
    id<MTLTexture> texture = [device newTextureWithDescriptor:desc];
    NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithBitmapDataPlanes:NULL
                                                                    pixelsWide:width
                                                                    pixelsHigh:height
                                                                 bitsPerSample:8
                                                               samplesPerPixel:3
                                                                      hasAlpha:NO
                                                                      isPlanar:NO
                                                                colorSpaceName:NSDeviceRGBColorSpace
                                                                   bytesPerRow:0
                                                                  bitsPerPixel:0];
    size_t count = (size_t)width * height;
    NSMutableData *data = [NSMutableData dataWithLength:count * sizeof(uint32_t)];
    uint32_t *pixels = data.mutableBytes;
    if (!texture || !rep || !pixels) { setErr(errbuf, errlen, "cannot allocate bitmap"); return BK_FAILED; }

    // Without a frame the layer still reports contents and comes out as black
    // as a guest with a dark screen. A background that shines through tells
    // the two apart. The first render of a layer can also leave the texture
    // untouched, which is 0.
    renderContents(layer, NSColor.magentaColor, queue, texture, pixels);
    size_t blank = 0;
    while (blank < count && (pixels[blank] == 0xffff00ff || pixels[blank] == 0)) blank++;
    if (blank == count) return BK_NO_FRAME;

    renderContents(layer, NSColor.blackColor, queue, texture, pixels);
    for (int y = 0; y < height; y++) {
        const uint32_t *src = pixels + (size_t)(height - 1 - y) * width;
        unsigned char *dst = rep.bitmapData + y * rep.bytesPerRow;
        for (int x = 0; x < width; x++) {
            dst[x * 3 + 0] = src[x] >> 16;
            dst[x * 3 + 1] = src[x] >> 8;
            dst[x * 3 + 2] = src[x];
        }
    }
    *out = encode([rep bitmapImageRepByRetaggingWithColorSpace:NSColorSpace.sRGBColorSpace], len);
    if (!*out) { setErr(errbuf, errlen, "cannot encode PNG"); return BK_FAILED; }
    return BK_OK;
}

static int shoot(void *vmp, int width, int height, int direct, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    ensureView(vmp, width, height);
    if (!direct) return shootLayer(width, height, out, len, errbuf, errlen);
    IOSurfaceRef surf = framebufferSurface();
    if (!surf) return BK_NO_FRAME;
    return shootSurface(surf, out, len, errbuf, errlen);
}

// bk_attach puts the guest display into the offscreen view. Attach a guest at
// boot: its view shows nothing until the next frame after attaching, and an
// idle desktop or a text console sends one only when something changes.
void bk_attach(void *vm, int width, int height) {
    void (^work)(void) = ^{
        @autoreleasepool { ensureView(vm, width, height); }
    };
    if ([NSThread isMainThread]) work();
    else dispatch_sync(dispatch_get_main_queue(), work);
}

int bk_screenshot(void *vm, int width, int height, int direct, unsigned char **out, size_t *len, char *errbuf, size_t errlen) {
    __block int rc = BK_FAILED;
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
