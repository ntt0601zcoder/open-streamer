//go:build libav

package main

// #include "arenas.h"
import "C"

// arenaMax is the number of arenas the child lets glibc's malloc make: one.
//
// A build is the decoder and the encoders of one epoch. Every new epoch,
// such as each loop of a file, closes them and opens new ones, whose threads
// are new too. glibc gives a thread an arena of its own while there are
// fewer than 8 for each processor, and free puts a buffer back into the
// arena it came from, where only a malloc on that arena finds it. So what
// one build frees, the next one mostly does not take: the process keeps
// both, and grows with every epoch, for days. v2.0.0 held 2 GB after 60
// hours of a looping file with a 720p and a 480p rendition, in 45 arenas,
// where a new child holds 0.4 GB.
//
// With one arena the next build takes what the last one freed. Measured on
// 8 processors with glibc 2.43, for a 720p source that loops every 2
// seconds and H.264 renditions of 720p and 480p: 1.3 GB and rising after
// 700 loops with glibc's default, 0.8 GB with 4 arenas, 0.63 GB with 2, and
// 0.46 GB with 1, flat from the 30th loop on. One epoch of 22500 pictures
// stayed at 0.36 GB with the default too: nothing grows with the pictures.
//
// One arena has one lock, for every malloc and free. Nothing contends for
// it, on any number of processors. In a steady epoch an H.264 ladder of
// three makes about 120 allocations for each picture: 110 by the pipeline,
// which runs on one thread at a time, 13 on the decoder's threads, and none
// on libx264's threads, which take their buffers when the encoder opens.
// The threads of libx265 make about 3 for each picture, and those of
// SVT-AV1 one. More processors add encoder threads, and no allocation.
// The processor time of a 720p, 480p and 360p ladder over 2000 pictures was
// the same with one arena as with the default: 104.8 s and 104.7 s, each
// the mean of three runs.
//
// The bound is set when the program is loaded (arenas.c), and left to an
// environment that sets it to a number above zero: MALLOC_ARENA_MAX, or
// glibc.malloc.arena_max in GLIBC_TUNABLES. The other half is native's trim
// of the heap after each drained build, which gives the memory the build
// held back to the system.
const arenaMax = C.OSV2_ARENA_MAX

// arenaBound returns the bound on glibc's malloc arenas that the child set
// when it was loaded: arenaMax, or 0 when it left them alone, as it does
// when the environment sets them to a number above zero or the C library is
// not glibc.
func arenaBound() int { return int(C.osv2_arena_bound()) }

// arenaCount returns the number of arenas malloc has made so far, or -1 when
// it cannot tell, as with a C library that is not glibc. The tests read it,
// to see that glibc keeps to the bound.
func arenaCount() int { return int(C.osv2_arena_count()) }
