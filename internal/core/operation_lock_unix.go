//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package core

import (
	"os"

	"golang.org/x/sys/unix"
)

func acquireOperationOwner(path string) (*os.File, error) {
	// The operation store path is selected by the server configuration, and the
	// owner file is deliberately created with private permissions.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600) // #nosec G304 -- path is the configured operation-store owner file.
	if err != nil {
		return nil, err
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil { // #nosec G115 -- file descriptors returned by the OS fit the platform's int ABI.
		_ = f.Close()
		return nil, os.ErrExist
	}
	return f, nil
}

func releaseOperationOwner(f *os.File, _ string) error {
	if f == nil {
		return nil
	}
	err := unix.Flock(int(f.Fd()), unix.LOCK_UN) // #nosec G115 -- file descriptors returned by the OS fit the platform's int ABI.
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func replaceOperationFile(source, dest, dir string) error {
	if err := os.Rename(source, dest); err != nil { // #nosec G703 -- both paths are generated inside the configured private operation-store directory.
		return err
	}
	d, err := os.Open(dir) // #nosec G304 -- dir is the configured operation-store directory; syncing it is required for durable rename.
	if err != nil {
		return err
	}
	err = d.Sync()
	closeErr := d.Close()
	if err != nil {
		return err
	}
	return closeErr
}
