//go:build windows

package core

import (
	"os"

	"golang.org/x/sys/windows"
)

func acquireOperationOwner(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	o := new(windows.Overlapped)
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, o)
	if err != nil {
		_ = f.Close()
		return nil, os.ErrExist
	}
	return f, nil
}

func releaseOperationOwner(f *os.File, _ string) error {
	if f == nil {
		return nil
	}
	o := new(windows.Overlapped)
	err := windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, o)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// Windows cannot fsync a directory handle through os.File.Sync. Use a
// write-through rename after syncing the temporary file instead.
func replaceOperationFile(source, dest, _ string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dest)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
