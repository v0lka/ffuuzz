//go:build unix

package artifactio

import "syscall"

const nonblock = syscall.O_NONBLOCK
