package vod

// refusedBytes are the bytes no VOD path holds (R-V4); on Windows also ':',
// the drive and stream syntax.
const refusedBytes = `\%?#@=:`

// systemDirs is empty on Windows: R-V2's guard names Unix directories.
var systemDirs []string
