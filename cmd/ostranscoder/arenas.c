//go:build libav

// The bound on glibc's malloc arenas: arenas.go says why.

#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef __GLIBC__
#include <malloc.h>
#endif

#include "arenas.h"

// osv2_bound is the bound in force, 0 when the arenas were left alone.
static int osv2_bound;

#ifdef __GLIBC__
// osv2_tunable is the name by which GLIBC_TUNABLES sets the arenas.
static const char osv2_tunable[] = "glibc.malloc.arena_max=";

// osv2_number reports whether s starts with a whole number above zero that
// ends at stop or at the end of s, written in digits as strtoul reads them.
// glibc ignores 0 for its arenas and a number that no unsigned long holds,
// and its versions differ on a number that text follows.
static int osv2_number(const char *s, char stop) {
	if (*s < '0' || *s > '9')
		return 0;
	char *end;
	errno = 0;
	unsigned long n = strtoul(s, &end, 0);
	return errno == 0 && n > 0 && (*end == '\0' || *end == stop);
}

// osv2_tunables_set_arenas reports whether v, the value of GLIBC_TUNABLES,
// sets the arenas to a number above zero. v is a list of name=value separated
// by colons, of which glibc takes the last with a name, and from 2.39 on it
// ignores the whole list when one item is empty or has not exactly one '='.
static int osv2_tunables_set_arenas(const char *v) {
	int set = 0;
	for (;;) {
		size_t len = strcspn(v, ":");
		const char *eq = memchr(v, '=', len);
		if (eq == NULL || memchr(eq + 1, '=', (size_t)(v + len - (eq + 1))) != NULL)
			return 0;
		if (strncmp(v, osv2_tunable, sizeof osv2_tunable - 1) == 0)
			set = osv2_number(v + sizeof osv2_tunable - 1, ':');
		if (v[len] == '\0')
			return set;
		v += len + 1;
	}
}

// osv2_env_sets_arenas reports whether the environment sets glibc's arenas:
// MALLOC_ARENA_MAX, or glibc.malloc.arena_max among the tunables of
// GLIBC_TUNABLES, with a number above zero. Any other value counts as no
// setting: the program then sets its own bound, in place of whatever glibc
// made of the value.
static int osv2_env_sets_arenas(void) {
	const char *v = getenv("MALLOC_ARENA_MAX");
	if (v != NULL && osv2_number(v, '\0'))
		return 1;
	v = getenv("GLIBC_TUNABLES");
	return v != NULL && osv2_tunables_set_arenas(v);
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

// osv2_arena_count asks glibc for the state of its malloc, which names each
// arena in a <heap> element, and counts them.
int osv2_arena_count(void) {
#ifdef __GLIBC__
	char *state = NULL;
	size_t size = 0;
	FILE *f = open_memstream(&state, &size);
	if (f == NULL)
		return -1;
	int rc = malloc_info(0, f);
	if (fclose(f) != 0 || rc != 0) {
		free(state);
		return -1;
	}
	int n = 0;
	for (const char *p = state; (p = strstr(p, "<heap nr=")) != NULL; p++)
		n++;
	free(state);
	return n;
#else
	return -1;
#endif
}
