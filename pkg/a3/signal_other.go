//go:build !unix

package a3

import "errors"

func signalProcessGroup(pgid int) error {
	return errors.New("process groups are unsupported on this platform")
}

func killProcessGroup(pgid int) error {
	return errors.New("process groups are unsupported on this platform")
}
