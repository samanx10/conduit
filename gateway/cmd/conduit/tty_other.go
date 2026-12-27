//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly || linux || solaris || illumos || aix || windows)

package main

import "os"

// isTerminal is false where the CLI can't tell: apply then needs --yes.
func isTerminal(*os.File) bool { return false }
