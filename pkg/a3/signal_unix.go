//go:build unix

package a3

import "syscall"

func signalProcessGroup(pgid int) error {
	err := syscall.Kill(-pgid, syscall.SIGTERM)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}

func killProcessGroup(pgid int) error {
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}
