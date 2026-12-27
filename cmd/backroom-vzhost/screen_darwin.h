#ifndef BK_SCREEN_H
#define BK_SCREEN_H
#include <stddef.h>

void bk_init_app(int accessory);
void bk_run_app(void);

enum { BK_OK, BK_FAILED, BK_NO_FRAME };
// bk_screenshot renders the guest display of the VZVirtualMachine vm into a
// PNG. With direct set the pixels are read from the framebuffer ignoring alpha
// (Linux guests), else the layer that shows them is rendered (macOS guests).
// On BK_OK *out is malloc'd and owned by the caller. BK_NO_FRAME means that
// the display has not reached this process yet: ask again. Frames arrive on
// the main thread, so wait between two calls, never inside one.
int bk_screenshot(void *vm, int width, int height, int direct, unsigned char **out, size_t *len, char *errbuf, size_t errlen);
// bk_attach shows the guest display in the offscreen view from now on.
void bk_attach(void *vm, int width, int height);
int bk_key(void *vm, int width, int height, unsigned short code, unsigned long flags, const char *chars);
int bk_pointer(void *vm, int width, int height, int kind, double x, double y);
#endif
