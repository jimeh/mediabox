package native

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// FromMemory keeps the program in a file that only exists in memory and that
// nobody can change. It returns an error if the system does not allow that.
func FromMemory(data []byte) (*Program, error) {
	const flags = unix.MFD_CLOEXEC | unix.MFD_ALLOW_SEALING
	fd, err := unix.MemfdCreate("mediabox", flags|unix.MFD_EXEC)
	if errors.Is(err, unix.EINVAL) {
		// Linux before 6.3 does not know MFD_EXEC, and always allows it.
		fd, err = unix.MemfdCreate("mediabox", flags)
	}
	if err != nil {
		return nil, err
	}
	image := os.NewFile(uintptr(fd), "mediabox")
	if _, err = image.Write(data); err == nil {
		_, err = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS,
			unix.F_SEAL_SEAL|unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE)
	}
	if err != nil {
		return nil, errors.Join(err, image.Close())
	}
	return &Program{path: fmt.Sprintf("/proc/self/fd/%d", fd), image: image}, nil
}
