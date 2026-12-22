//go:build libav

package native

// #include <stdlib.h>
// #ifdef __GLIBC__
// #include <malloc.h>
// #endif
//
// // osv2_trim_heap gives the free pages of malloc's heaps back to the
// // system. Only glibc has the call.
// static void osv2_trim_heap(void) {
// #ifdef __GLIBC__
// 	malloc_trim(0);
// #endif
// }
//
// // End of the cgo helper.
import "C"

// trimHeap gives the free pages of the C heap back to the system, with
// glibc; with another C library it does nothing. glibc's free keeps what it
// frees for the next malloc, and gives back only the end of a heap on its
// own. The pictures of a released build would so stay in the process: some
// hundred megabytes for a 720p ladder, held until the next build takes them
// again, or for good when none follows the drain.
//
// The call itself takes 30 to 40 ms for a ladder of three. The next build
// then takes its pages from the system again, which costs page faults:
// measured for a 720p, 480p and 360p ladder, 0.14 s of processor time for
// each build, and 0.08 s for a 720p and 480p one. A picture costs nothing
// more. In return the child of that ladder of three, whose source loops
// every 2 seconds, holds 0.39 GB in place of 0.49 GB, and 0.05 GB between
// a drain and the next build.
//
// Only a drain trims: the first frame of another epoch, of another codec
// configuration or of a lower video track, Discontinuity, Flush. An input
// that falls silent drains nothing: the build and its pictures stay.
func trimHeap() { C.osv2_trim_heap() }
