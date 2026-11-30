//go:build !unix

package dvr

// syncDir does nothing: outside Unix a directory cannot be fsynced, and a
// rename is made durable by the file system.
func syncDir(string) error { return nil }
