// Package load runs the soak's sources, MediaMTX and decode probes in
// containers of their own, adopts the ones that outlived a restart of the
// tool, and starts again those that exit.
package load
