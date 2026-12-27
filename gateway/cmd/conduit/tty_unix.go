//go:build darwin || freebsd || netbsd || openbsd || dragonfly || linux || solaris || illumos || aix

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// isTerminal reports whether f is a terminal: it has terminal attributes.
// /dev/null is a character device but not a terminal, so `apply < /dev/null`
// in a script refuses instead of reading an empty answer.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), getTermios)
	return err == nil
}
