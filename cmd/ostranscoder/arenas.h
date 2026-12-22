// The bound on glibc's malloc arenas: arenas.go says why.

#ifndef OSV2_ARENAS_H
#define OSV2_ARENAS_H

// OSV2_ARENA_MAX is the number of arenas glibc's malloc may make.
#define OSV2_ARENA_MAX 1

// osv2_arena_bound returns the bound the program set when it was loaded:
// OSV2_ARENA_MAX, or 0 when it left the arenas alone, which it does when
// the environment sets them to a number above zero or the C library is not
// glibc.
int osv2_arena_bound(void);

// osv2_arena_count returns the number of arenas malloc has made so far, or
// -1 when it cannot tell, as with a C library that is not glibc. The tests
// read it, to see that glibc keeps to the bound.
int osv2_arena_count(void);

#endif
