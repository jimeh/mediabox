package mediabox

import (
	"bytes"
	"encoding/binary"
	"sync"
)

// knownText returns a function that says if a text is a whole constant of the
// module. It unpacks the module when it is first needed, and only keeps its data.
func knownText(module builtFile) func(string) bool {
	load := sync.OnceValue(func() []byte {
		loaded, err := module.Load()
		if err != nil {
			return nil // The file is gone since Check, so every warning is dropped.
		}
		return bytes.Clone(dataSection(loaded))
	})
	return func(text string) bool { return hasConstant(load(), text) }
}

// hasConstant says if data has the text up to the end of a constant. In the
// module, a message ends with a zero byte or a line break, or it was cut off
// because it is too long. The start is not checked: the linker joins the ends of
// constants, so "ogg" may only be there as the end of a longer one.
func hasConstant(data []byte, text string) bool {
	if text == "" {
		return false
	}
	for {
		at := bytes.Index(data, []byte(text))
		if at < 0 {
			return false
		}
		end := at + len(text)
		if len(text) == maxWarningText || end == len(data) || data[end] == 0 || data[end] == '\n' {
			return true
		}
		data = data[at+1:]
	}
}

// dataSection returns the part of a module that has its constants, or nil. The
// rest is code, in which nearly every short text can be found by chance.
func dataSection(module []byte) []byte {
	const header, data = 8, 11
	if len(module) < header {
		return nil
	}
	for rest := module[header:]; len(rest) > 0; {
		id := rest[0]
		size, n := binary.Uvarint(rest[1:])
		if n <= 0 || size > uint64(len(rest)-1-n) {
			return nil
		}
		content := rest[1+n:]
		if id == data {
			return content[:size]
		}
		rest = content[size:]
	}
	return nil
}
