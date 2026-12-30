//go:build unix

package native

import "syscall"

const errBusy = syscall.ETXTBSY

func attributes() *syscall.SysProcAttr { return nil }
