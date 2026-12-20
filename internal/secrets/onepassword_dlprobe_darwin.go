//go:build secrets_1password && darwin && cgo

package secrets

/*
// No -ldl: dlopen is part of libSystem on macOS, and the 1Password SDK
// already passes -ldl, so a second one makes ld warn about a duplicate.
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>

// ccodolo_probe_dlopen opens path and closes it again. On failure it copies
// dlerror()'s text into buf: that text lives in thread-local storage and is
// overwritten by the next dl call on the thread, so it is copied here, in the
// same C call that produced it.
static int ccodolo_probe_dlopen(const char *path, char *buf, size_t n) {
	void *h = dlopen(path, RTLD_NOW);
	if (h != NULL) {
		dlclose(h);
		return 0;
	}
	const char *e = dlerror();
	strlcpy(buf, e != NULL ? e : "", n);
	return 1;
}
*/
import "C"

import "unsafe"

// probeErrLen bounds the dlerror text kept. macOS lists every path it tried
// and why each failed, which can run to a few hundred bytes.
const probeErrLen = 2048

// probeLibraryLoad opens path once more, to get the dynamic loader's reason
// for the failure that the SDK discards (its loadCore never calls dlerror).
// It runs only after the SDK has failed to load a path that passed
// checkSDKLibrary, so it never opens a library that was not checked. If the
// open succeeds this time, the library is closed again and "" is returned.
func probeLibraryLoad(path string) string {
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	buf := (*C.char)(C.calloc(probeErrLen, 1))
	defer C.free(unsafe.Pointer(buf))
	if C.ccodolo_probe_dlopen(cPath, buf, probeErrLen) == 0 {
		return ""
	}
	return C.GoString(buf)
}
