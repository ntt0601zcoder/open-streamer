//go:build libav

// The bound on glibc's malloc arenas: arenas.go says why.

#include <stdlib.h>
#include <string.h>

#ifdef __GLIBC__
#include <malloc.h>
#endif

#include "arenas.h"

// osv2_bound is the bound in force, 0 when the arenas were left alone.
static int osv2_bound;

#ifdef __GLIBC__
// osv2_env_sets_arenas reports whether the environment sets glibc's arenas:
// MALLOC_ARENA_MAX, or glibc.malloc.arena_max in GLIBC_TUNABLES.
static int osv2_env_sets_arenas(void) {
	const char *v = getenv("MALLOC_ARENA_MAX");
	if (v != NULL && *v != '\0')
		return 1;
	v = getenv("GLIBC_TUNABLES");
	return v != NULL && strstr(v, "glibc.malloc.arena_max=") != NULL;
}
#endif

// osv2_bound_arenas runs when the program is loaded: before main, so before
// the Go runtime or a library starts a thread, while malloc has its first
// arena only. mallopt returns 1 when it took the value.
__attribute__((constructor)) static void osv2_bound_arenas(void) {
#ifdef __GLIBC__
	if (osv2_env_sets_arenas())
		return;
	if (mallopt(M_ARENA_MAX, OSV2_ARENA_MAX) == 1)
		osv2_bound = OSV2_ARENA_MAX;
#endif
}

int osv2_arena_bound(void) { return osv2_bound; }
