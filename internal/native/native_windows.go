package native

import (
	"syscall"

	"golang.org/x/sys/windows"
)

const errBusy = windows.ERROR_SHARING_VIOLATION

// attributes keeps a console window from opening.
func attributes() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
