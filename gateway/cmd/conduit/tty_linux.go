//go:build linux || solaris || illumos || aix

package main

import "golang.org/x/sys/unix"

const getTermios = unix.TCGETS
