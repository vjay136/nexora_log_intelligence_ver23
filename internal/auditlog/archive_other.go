//go:build !linux

package auditlog

func filesystemCapacity(string) (uint64, uint64) { return 0, 0 }

// The supported controller RPM runs on Linux, where directory sync is required.
func syncDir(string) error { return nil }
