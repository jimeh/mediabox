//go:build unix

package native

import "syscall"

const errBusy = syscall.ETXTBSY

// attributes gives the process a group of its own. A terminal sends the signal of
// Ctrl-C to the whole group of the caller, which decides itself when a run ends.
func attributes() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
