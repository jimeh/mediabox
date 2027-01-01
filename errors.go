package mediabox

// Reason says why a run ended without a result. The texts do not change, so they
// can be stored.
type Reason string

const (
	// ReasonCanceled means that the caller's context was canceled.
	ReasonCanceled Reason = "canceled"
	// ReasonTime means that Limits.Total or the deadline of the caller's context
	// was reached.
	ReasonTime Reason = "time"
	// ReasonWork means that Limits.Work was reached.
	ReasonWork Reason = "work"
	// ReasonMemory means that Limits.Memory was not enough. A damaged file can also
	// end like this, because FFmpeg says it of a packet with an impossible size.
	ReasonMemory Reason = "memory"
	// ReasonBytes means that Limits.ReadBytes was reached.
	ReasonBytes Reason = "bytes"
	// ReasonRequests means that Limits.Requests was reached.
	ReasonRequests Reason = "requests"
	// ReasonOutput means that Limits.Output was reached.
	ReasonOutput Reason = "output"
	// ReasonStorage means that Source.ReadAt failed or returned too little.
	ReasonStorage Reason = "storage"
	// ReasonWriter means that the io.Writer of the caller failed or wrote too little.
	ReasonWriter Reason = "writer"
	// ReasonOutside means that the module asked for bytes that are not in the
	// file. FFmpeg never does this, whatever the file contains.
	ReasonOutside Reason = "outside"
	// ReasonInvalid means that the file is damaged or not a media file.
	ReasonInvalid Reason = "invalid"
	// ReasonNoStream means that the file has no film, or that the stream which the
	// caller chose is not one.
	ReasonNoStream Reason = "no-stream"
	// ReasonUnsupported means that FFmpeg, or this build of it, cannot read this
	// kind of file.
	ReasonUnsupported Reason = "unsupported"
	// ReasonFailed means that FFmpeg returned any other error. The report has its
	// code.
	ReasonFailed Reason = "failed"
	// ReasonTrap means that the module was stopped by a fault of its own, such as
	// an access outside of its memory.
	ReasonTrap Reason = "trap"
	// ReasonCrash means that the native program ended by itself before it was
	// done.
	ReasonCrash Reason = "crash"
	// ReasonProtocol means that the module or the native program sent something
	// that is not allowed.
	ReasonProtocol Reason = "protocol"
	// ReasonStart means that the module or the native program did not start.
	ReasonStart Reason = "start"
	// ReasonClosed means that the engine was closed.
	ReasonClosed Reason = "closed"
)

// Error is the error of a run, or of New if nothing could be started. Its text
// has nothing from the file, no path and nothing that the storage said. Those
// can be in the error that it wraps, which errors.Is and errors.As find, such as
// context.Canceled or the error of Source.ReadAt or of the caller's io.Writer.
type Error struct {
	// Reason is never empty.
	Reason Reason

	// detail is constant text of this package.
	detail string
	cause  error
}

// Error returns a text without anything from outside of this package.
func (e *Error) Error() string {
	text := "mediabox: " + e.Reason.text()
	if e.detail != "" {
		text += ": " + e.detail
	}
	return text
}

// Unwrap returns the cause, or nil if there is none.
func (e *Error) Unwrap() error { return e.cause }

// closeError is the error of Engine.Close. What it wraps can have a path.
type closeError struct{ cause error }

func (e *closeError) Error() string {
	return "mediabox: what the engine used could not be removed"
}

func (e *closeError) Unwrap() error { return e.cause }

func (r Reason) text() string {
	switch r {
	case ReasonCanceled:
		return "the run was canceled"
	case ReasonTime:
		return "the run took too long"
	case ReasonWork:
		return "the run computed for too long"
	case ReasonMemory:
		return "the run needs more memory than its limit"
	case ReasonBytes:
		return "the run needs to read more than its limit"
	case ReasonRequests:
		return "the run needs more requests than its limit"
	case ReasonOutput:
		return "the run has more output than its limit"
	case ReasonStorage:
		return "the file could not be read"
	case ReasonWriter:
		return "the result could not be written"
	case ReasonOutside:
		return "the module asked for bytes outside of the file"
	case ReasonInvalid:
		return "the file is damaged or not a media file"
	case ReasonNoStream:
		return "the file has no such stream"
	case ReasonUnsupported:
		return "the file is of a kind that is not supported"
	case ReasonFailed:
		return "FFmpeg failed"
	case ReasonTrap:
		return "the module was stopped by a fault"
	case ReasonCrash:
		return "the native program crashed"
	case ReasonProtocol:
		return "the module sent something that is not allowed"
	case ReasonStart:
		return "the module did not start"
	case ReasonClosed:
		return "the engine is closed"
	}
	return string(r)
}

// Error codes of FFmpeg that have a Reason. The module gives system errors the
// numbers of Linux, of which the first three are ENOMEM, ENOSYS and EOPNOTSUPP.
const (
	codeNoMemory      = -12
	codeNoFunction    = -38
	codeNotSupported  = -95
	codeInvalidData   = -('I' | 'N'<<8 | 'D'<<16 | 'A'<<24)
	codeEndOfFile     = -('E' | 'O'<<8 | 'F'<<16 | ' '<<24)
	codePatchWelcome  = -('P' | 'A'<<8 | 'W'<<16 | 'E'<<24)
	codeNoDemuxer     = -(0xf8 | 'D'<<8 | 'E'<<16 | 'M'<<24)
	codeNoDecoder     = -(0xf8 | 'D'<<8 | 'E'<<16 | 'C'<<24)
	codeNoProtocol    = -(0xf8 | 'P'<<8 | 'R'<<16 | 'O'<<24)
	codeNoStream      = -(0xf8 | 'S'<<8 | 'T'<<16 | 'R'<<24)
	codeBitstreamNone = -(0xf8 | 'B'<<8 | 'S'<<16 | 'F'<<24)
)

// codeReason returns the reason for a negative code of FFmpeg.
func codeReason(code int32) Reason {
	switch code {
	case codeNoMemory:
		return ReasonMemory
	case codeInvalidData, codeEndOfFile:
		return ReasonInvalid
	case codeNoStream:
		return ReasonNoStream
	case codeNoFunction, codeNotSupported, codePatchWelcome,
		codeNoDemuxer, codeNoDecoder, codeNoProtocol, codeBitstreamNone:
		return ReasonUnsupported
	}
	return ReasonFailed
}
