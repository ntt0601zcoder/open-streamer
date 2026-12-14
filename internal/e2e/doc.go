// Package e2e runs the media core and the whole server end to end. Its files
// are named by feature or protocol (ts_inputs_test.go, rtmp_output_test.go,
// dvr_test.go, …); helpers that several features use live in
// helpers_<area>_test.go, and build-tagged twins end in _unix_test.go or
// _other_test.go. naming_test.go keeps file and identifier names free of
// milestones.
package e2e
