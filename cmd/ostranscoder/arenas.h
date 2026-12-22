// The bound on glibc's malloc arenas: arenas.go says why.

#ifndef OSV2_ARENAS_H
#define OSV2_ARENAS_H

// OSV2_ARENA_MAX is the number of arenas glibc's malloc may make.
#define OSV2_ARENA_MAX 1

// osv2_arena_bound returns the bound the program set when it was loaded:
// OSV2_ARENA_MAX, or 0 when it left the arenas alone, which it does when
// the environment sets them or the C library is not glibc.
int osv2_arena_bound(void);

#endif
