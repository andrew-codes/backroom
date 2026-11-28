#ifndef BK_SCREEN_H
#define BK_SCREEN_H
#include <stddef.h>

void bk_init_app(int accessory);
void bk_run_app(void);
// bk_screenshot renders the guest display of the VZVirtualMachine vm into a
// PNG. It returns 0 on success; *out is malloc'd and owned by the caller.
int bk_screenshot(void *vm, int width, int height, unsigned char **out, size_t *len, char *errbuf, size_t errlen);
int bk_key(void *vm, int width, int height, unsigned short code, unsigned long flags, const char *chars);
int bk_pointer(void *vm, int width, int height, int kind, double x, double y);
#endif
