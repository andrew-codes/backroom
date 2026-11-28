#ifndef BK_SCREEN_H
#define BK_SCREEN_H
#include <stddef.h>

void bk_init_app(int accessory);
void bk_run_app(void);
// bk_screenshot renders the guest display of the VZVirtualMachine vm into a
// PNG. With direct set the pixels are read from the framebuffer ignoring alpha
// (Linux guests), else the view is captured (macOS guests). It returns 0 on
// success; *out is malloc'd and owned by the caller.
int bk_screenshot(void *vm, int width, int height, int direct, unsigned char **out, size_t *len, char *errbuf, size_t errlen);
// bk_attach shows the guest display in the offscreen view from now on.
void bk_attach(void *vm, int width, int height);
int bk_key(void *vm, int width, int height, unsigned short code, unsigned long flags, const char *chars);
int bk_pointer(void *vm, int width, int height, int kind, double x, double y);
#endif
