//go:build windows

package proc

import (
	"os"
	"os/exec"
	"syscall"
)

// Windows has no process groups in this sense; TaskWing needs bash, so
// Windows users run it under WSL, where the unix version applies.
func setGroup(cmd *exec.Cmd) {}

func killGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }

// Locked reports whether another process holds the lock file at path.
func Locked(path string) bool {
	f, err := os.Open(path)
	f.Close()
	return err != nil && !os.IsNotExist(err)
}

// tryLock takes the lock file at path: opened without sharing, nobody else can
// open it.
func tryLock(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}
