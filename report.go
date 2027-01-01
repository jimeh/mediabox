package mediabox

import (
	"bytes"
	"time"
)

// Version says which code a result comes from.
type Version struct {
	// FFmpeg is the version of FFmpeg, such as "9.1".
	FFmpeg string
	// ModuleSHA256 is the checksum of the WebAssembly module in hexadecimal. It
	// changes with every change of the code that reads files.
	ModuleSHA256 string
	// Facts grows when the same file can give other facts than before. A caller
	// that stored facts with a lower number can probe the file again.
	Facts int
}

// Report says how a run went. It has no text from the file. Only a module that a
// file has taken over could spell some with pieces of its constants in Warnings.
type Report struct {
	// Version and Backend are those of the engine.
	Version Version
	Backend Backend
	// Reason is empty if the run gave a result, or if it was refused because of a
	// wrong argument. Otherwise it is the same as in the *Error. For
	// ReasonMemory, ReasonBytes, ReasonRequests, ReasonOutput, ReasonWork and
	// ReasonTime, a higher value of that limit may help.
	Reason Reason
	// FFmpegCode is the negative error code of FFmpeg, or 0 if it returned none.
	// The numbers of system errors are those of Linux.
	FFmpegCode int32
	// Limits are the limits of the run, with the defaults filled in.
	Limits Limits
	// Requests is how often Source.ReadAt was called.
	Requests int64
	// ReadBytes is how much Source.ReadAt was asked for.
	ReadBytes int64
	// OutputBytes is what counted for Limits.Output.
	OutputBytes int64
	// WrittenBytes is how much the caller's io.Writer took. Nothing of it can be used
	// if there was an error.
	WrittenBytes int64
	// Total is the time that the run took, which is Work, Storage and Writing together.
	Total time.Duration
	// Work is the time without waiting for Source.ReadAt or the caller's io.Writer.
	Work time.Duration
	// Storage is the time that the run waited for Source.ReadAt.
	Storage time.Duration
	// Writing is the time that the run waited for the caller's io.Writer.
	Writing time.Duration
	// PeakMemory is the largest memory of the module in bytes, or -1 if it is not
	// known, as after the native program was stopped.
	PeakMemory int64
	// Warnings are the different warnings of FFmpeg, in the order of the first of
	// each.
	Warnings []Warning
	// DroppedWarnings counts the warnings that are not in Warnings, because there
	// were too many different ones or because their text was not acceptable.
	DroppedWarnings int
}

// Warning is a message of FFmpeg without the values in it, because those can be
// text from the file.
type Warning struct {
	// Level is FFmpeg's number: 0, 8 and 16 are errors, 24 is a warning.
	Level int
	// Component is the part of FFmpeg that wrote it, or empty.
	Component string
	// Template is the message in the form for C's printf, such as "Packet
	// corrupt (stream = %d)".
	Template string
	// Count says how often it came.
	Count int
}

const (
	maxWarnings = 32
	// maxWarningText is where the module cuts off a longer text.
	maxWarningText = 200
	// maxWarningChecks limits how often the module is searched for a text.
	maxWarningChecks = 2 * maxWarnings
)

// warnings collects the warnings of one run.
type warnings struct {
	// known says if a text is a constant of the module, see knownText. If it is
	// nil, every text is accepted.
	known   func(string) bool
	list    []Warning
	dropped int
	checks  int
}

// add takes a warning in the form of the module, which is the component, a zero
// byte and the template.
func (w *warnings) add(level uint32, data []byte) {
	if !w.accept(level, data) {
		w.dropped++
	}
}

func (w *warnings) accept(level uint32, data []byte) bool {
	component, template, ok := bytes.Cut(data, []byte{0})
	template = bytes.TrimRight(template, "\n")
	if !ok || level > 24 || level%8 != 0 || len(template) == 0 || !printable(component) || !printable(template) {
		return false
	}
	for i := range w.list {
		known := &w.list[i]
		if known.Level == int(level) && known.Component == string(component) && known.Template == string(template) {
			known.Count++
			return true
		}
	}
	if len(w.list) == maxWarnings || w.checks == maxWarningChecks {
		return false
	}
	added := Warning{Level: int(level), Component: string(component), Template: string(template), Count: 1}
	if w.known != nil {
		w.checks++
		if !w.knownComponent(added.Component) || !w.known(added.Template) {
			return false
		}
	}
	w.list = append(w.list, added)
	return true
}

// knownComponent also accepts the name of the module's own code, which the
// compiler puts into the instructions and not into the data.
func (w *warnings) knownComponent(text string) bool {
	return text == "" || text == "mediabox" || w.known(text)
}

func printable(text []byte) bool {
	for _, c := range text {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return len(text) <= maxWarningText
}
