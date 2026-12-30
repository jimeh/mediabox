//go:build unix

package main

import (
	"testing"

	"github.com/jimeh/mediabox/internal/testbed"
)

// Neither is a file with a size. To open a named pipe normally waits for a writer,
// and this one never gets any.
func TestIrregular(t *testing.T) {
	for _, name := range []string{testbed.Fifo(t), "/dev/null"} {
		got := call(t, newCommand(t), "probe", "--json", name)
		got.want(t, 1, "it is not a regular file")
		if document := got.parse(t); document.reason() != reasonOpen {
			t.Errorf("%s gave %s", name, got.out)
		}
	}
}
