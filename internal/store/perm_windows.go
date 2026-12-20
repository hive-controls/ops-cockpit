//go:build windows

package store

// tighten does nothing on Windows: POSIX mode bits do not express Windows
// access control, and the data directory's ACL is the deployer's to set.
func tighten(string, string) ([]string, error) { return nil, nil }
