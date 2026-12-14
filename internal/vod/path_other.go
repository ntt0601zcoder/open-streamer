//go:build !windows

package vod

// refusedBytes are the bytes no VOD path holds (R-V4).
const refusedBytes = `\%?#@=`

// systemDirs are the directories a mount may neither be, contain nor lie in
// (R-V2, v1's list). The list is lexical, a guard against a typo and not a
// boundary: it refuses /run/media/<user>/<disk>, where desktop Linux mounts
// removable disks.
var systemDirs = []string{"/etc", "/sys", "/proc", "/boot", "/root", "/dev", "/run"}
