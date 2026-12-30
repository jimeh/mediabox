//go:build !linux

package native

import "errors"

// FromMemory returns an error, because only Linux can start a program from
// memory.
func FromMemory([]byte) (*Program, error) {
	return nil, errors.ErrUnsupported
}
