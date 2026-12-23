//go:build !linux

package sample

// The soak runs on Linux. Elsewhere the package only builds, and every read
// of the host fails.

func readFile(string) ([]byte, error) { return nil, failUnreadable }

func listDir(string) ([]string, error) { return nil, failUnreadable }

func diskFree(string) (uint64, error) { return 0, failUnreadable }
