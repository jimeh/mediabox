package wire

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

// The other side of the pipe is written in C, so these bytes are fixed.
func TestLayout(t *testing.T) {
	start := Start{
		Version: 1, Job: JobPackets, Flags: FlagTags, MaxPages: 0x1000, Size: 0x0102030405060708,
		Extension: 't' | 's'<<8, ReadBytes: 3, Requests: 4,
	}
	hello := Hello{Version: 1, Status: StatusLimitTooLow, InitialPages: 0x20, FFmpeg: "9.1"}
	hello.Module[0], hello.Module[31] = 0xaa, 0xbb
	read := Read{Offset: -2, Length: 0x40000}
	end := End{GrowthRefused: true, Code: -48, PeakPages: 0x1234}

	for _, test := range []struct {
		name string
		got  []byte
		want string
	}{
		{"start", start.Encode(), "01000201" + "00100000" + "0807060504030201" + "7473000000000000" + "0300000000000000" + "0400000000000000"},
		{"hello", hello.Encode(), "01000200" + "20000000" + "aa" + string(bytes.Repeat([]byte("00"), 30)) + "bb" + "392e31"},
		{"read", read.Encode(), "feffffffffffffff" + "00000400"},
		{"end", end.Encode(), "00010000" + "d0ffffff" + "34120000"},
	} {
		if got := hex.EncodeToString(test.got); got != test.want {
			t.Errorf("%s is %s, want %s", test.name, got, test.want)
		}
	}

	if got, err := DecodeStart(start.Encode()); got != start || err != nil {
		t.Errorf("start is %+v, %v", got, err)
	}
	if got, err := DecodeHello(hello.Encode()); got != hello || err != nil {
		t.Errorf("hello is %+v, %v", got, err)
	}
	if got, err := DecodeRead(read.Encode()); got != read || err != nil {
		t.Errorf("read is %+v, %v", got, err)
	}
	if got, err := DecodeEnd(end.Encode()); got != end || err != nil {
		t.Errorf("end is %+v, %v", got, err)
	}
}

func TestReadHeaderRefuses(t *testing.T) {
	for _, test := range []struct {
		name  string
		frame string
		want  error
	}{
		{"nothing", "", io.EOF},
		{"a part of a header", "O\x01\x00", io.ErrUnexpectedEOF},
		{"an unknown kind", "X\x00\x00\x00\x00", ErrInvalid},
		{"an empty record", "O\x00\x00\x00\x00", ErrInvalid},
		{"a record that is too large", "O\x02\x00\x01\x00", ErrInvalid},
		{"the largest length", "O\xff\xff\xff\xff", ErrInvalid},
		{"a short end", "E\x0b\x00\x00\x00", ErrInvalid},
		{"a long hello", "H\x49\x00\x00\x00", ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ReadHeader(bytes.NewReader([]byte(test.frame))); !errors.Is(err, test.want) {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
}

func TestDecodeRefuses(t *testing.T) {
	hello := func(change func([]byte)) []byte {
		b := Hello{Version: Version, FFmpeg: "9.1"}.Encode()
		change(b)
		return b
	}
	for name, b := range map[string][]byte{
		"an unknown status":      hello(func(b []byte) { b[2] = 4 }),
		"a used reserved byte":   hello(func(b []byte) { b[3] = 1 }),
		"too much memory":        hello(func(b []byte) { b[7] = 1 }),
		"a line break in FFmpeg": hello(func(b []byte) { b[41] = '\n' }),
	} {
		if _, err := DecodeHello(b); !errors.Is(err, ErrInvalid) {
			t.Errorf("hello with %s: %v", name, err)
		}
	}
	for name, b := range map[string][]byte{
		"an unknown trap":         {4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"a refusal that is not 1": {0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"a used reserved byte":    {0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0},
		"a trap with a code":      {1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},
	} {
		if _, err := DecodeEnd(b); !errors.Is(err, ErrInvalid) {
			t.Errorf("end with %s: %v", name, err)
		}
	}
}
