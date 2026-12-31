package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jimeh/mediabox"
)

// The commands.
const (
	probe   = "probe"
	packets = "packets"
)

const usage = `Usage: mediabox <command> [flags] FILE

Reads the technical facts of a media file with FFmpeg, in isolation.

Commands:
  probe      Print the facts of a file, such as its streams, codecs and times
  packets    List all packets of a file as JSON

"mediabox <command> --help" shows the flags of a command. "mediabox --version"
shows the version, and where to get the source of FFmpeg.
`

const probeUsage = `Usage: mediabox probe [flags] FILE

Prints the facts of a media file.

Flags:
  --json                Print JSON instead of a summary
  --tags                Also print the text that people wrote into the file, such
                        as titles
` + commonUsage

const packetsUsage = `Usage: mediabox packets --json [flags] FILE

Lists all packets of a media file, without their content. This reads the whole
file.

Flags:
  --json                Print JSON. There is no other form, so it is required
` + commonUsage

const commonUsage = `  --limit NAME=VALUE    End the run at this limit instead of the default. Can be
                        repeated. The names are:
                          memory, bytes, output   a size, such as 512MiB
                          requests                a number
                          work, time              a time, such as 90s or 10m
  --backend NAME        auto, native or wazero. The default is auto, which uses
                        wazero if the native program does not work here
  --program PATH        Run another native program, such as one with a changed
                        FFmpeg. It is trusted
`

// options are the arguments, which were checked.
type options struct {
	command string // empty if none was named
	text    string // of the help, if that was asked for
	version bool   // only asks for the version
	json    bool
	tags    bool
	config  mediabox.Config
	limits  mediabox.Limits // zero where there was no flag
	file    string
}

// parse reads the arguments. An error has nothing from them that was not cleaned.
// The options then only have the command.
func parse(arguments []string) (options, error) {
	if len(arguments) == 0 {
		return options{}, errors.New("name a command")
	}
	var o options
	name, rest := arguments[0], arguments[1:]
	switch name {
	case "help", "--help", "-help", "-h":
		o.text = usage
	case "--version", "-version":
		o.version = true
	case probe, packets:
		o.command = name
		return parseCommand(o, rest)
	default:
		return options{}, errors.New("unknown command: " + clean(name))
	}
	if len(rest) > 0 {
		return options{}, fmt.Errorf("%s has no arguments: %s", name, clean(rest[0]))
	}
	return o, nil
}

func parseCommand(o options, arguments []string) (options, error) {
	only := options{command: o.command}
	flags := flag.NewFlagSet(o.command, flag.ContinueOnError)
	// It would print names as they are.
	flags.SetOutput(io.Discard)
	flags.BoolVar(&o.json, "json", false, "")
	if o.command == probe {
		flags.BoolVar(&o.tags, "tags", false, "")
	}
	flags.Func("limit", "", func(text string) error { return setLimit(&o.limits, text) })
	flags.Func("backend", "", func(text string) error { return setBackend(&o.config, text) })
	flags.Func("program", "", func(text string) error {
		if text == "" {
			return errors.New("it names no file")
		}
		o.config.Program = text
		return nil
	})

	files, err := parseFlags(flags, arguments)
	if errors.Is(err, flag.ErrHelp) {
		only.text = map[string]string{probe: probeUsage, packets: packetsUsage}[o.command]
		return only, nil
	}
	switch {
	case err != nil:
	case len(files) == 0:
		err = errors.New("name a file")
	case len(files) > 1:
		err = errors.New("only one file is possible, and this is another: " + clean(files[1]))
	case o.command == packets && !o.json:
		err = errors.New("packets only has JSON, so add --json")
	case o.config.Program != "" && o.config.Backend == mediabox.Wazero:
		err = errors.New("wazero cannot run what --program names")
	}
	if err != nil {
		return only, err
	}
	o.file = files[0]
	return o, nil
}

// parseFlags sets the flags, and returns the other arguments. The package flag
// alone would stop at the first of those.
func parseFlags(flags *flag.FlagSet, arguments []string) ([]string, error) {
	var others []string
	for len(arguments) > 0 {
		first := arguments[0]
		if first == "--" {
			return append(others, arguments[1:]...), nil
		}
		if !strings.HasPrefix(first, "-") || first == "-" {
			others, arguments = append(others, first), arguments[1:]
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimPrefix(first[1:], "-"), "=")
		if name == "h" || name == "help" {
			return nil, flag.ErrHelp
		}
		found := flags.Lookup(name)
		if found == nil {
			// The error of the package has the name as it is.
			return nil, errors.New("unknown flag: " + clean(first))
		}
		size := 1
		if simple, ok := found.Value.(interface{ IsBoolFlag() bool }); !hasValue && (!ok || !simple.IsBoolFlag()) {
			size = min(2, len(arguments))
		}
		if err := flags.Parse(arguments[:size]); err != nil {
			return nil, err
		}
		arguments = arguments[size:]
	}
	return others, nil
}

func setBackend(config *mediabox.Config, text string) error {
	for _, backend := range []mediabox.Backend{mediabox.Auto, mediabox.Native, mediabox.Wazero} {
		if text == backend.String() {
			config.Backend = backend
			return nil
		}
	}
	return errors.New("it is not auto, native or wazero")
}

// The names of --limit are the reasons that the library gives for a run that
// reached one.
const (
	limitMemory   = string(mediabox.ReasonMemory)
	limitBytes    = string(mediabox.ReasonBytes)
	limitRequests = string(mediabox.ReasonRequests)
	limitOutput   = string(mediabox.ReasonOutput)
	limitWork     = string(mediabox.ReasonWork)
	limitTime     = string(mediabox.ReasonTime)
)

// setLimit takes NAME=VALUE.
func setLimit(limits *mediabox.Limits, text string) error {
	name, value, ok := strings.Cut(text, "=")
	if !ok {
		return errors.New("it is not NAME=VALUE")
	}
	var err error
	switch name {
	case limitMemory:
		limits.Memory, err = parseSize(value)
	case limitBytes:
		limits.ReadBytes, err = parseSize(value)
	case limitRequests:
		limits.Requests, err = parseCount(value)
	case limitOutput:
		limits.Output, err = parseSize(value)
	case limitWork:
		limits.Work, err = parseTime(value)
	case limitTime:
		limits.Total, err = parseTime(value)
	default:
		return errors.New("the name is not memory, bytes, requests, output, work or time")
	}
	return err
}

// limitValue returns the value of a limit in the form that setLimit takes, or
// nothing if there is no limit with this name.
func limitValue(limits mediabox.Limits, name string) string {
	switch name {
	case limitMemory:
		return formatSize(limits.Memory)
	case limitBytes:
		return formatSize(limits.ReadBytes)
	case limitRequests:
		return strconv.FormatInt(limits.Requests, 10)
	case limitOutput:
		return formatSize(limits.Output)
	case limitWork:
		return limits.Work.String()
	case limitTime:
		return limits.Total.String()
	}
	return ""
}

var (
	errNumber = errors.New("the value is not a whole number")
	errLow    = errors.New("a limit has to be above 0")
	errHigh   = errors.New("the limit is too large")
)

// units are those of a size, from the largest.
var units = []struct {
	name string
	size int64
}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}}

func parseSize(text string) (int64, error) {
	unit := int64(1)
	for _, u := range units {
		if number, ok := strings.CutSuffix(text, u.name); ok {
			text, unit = number, u.size
			break
		}
	}
	n, err := parseCount(text)
	if errors.Is(err, errNumber) {
		return 0, errors.New("the size is not a whole number, which can have KiB, MiB or GiB after it")
	}
	if err != nil {
		return 0, err
	}
	if n > math.MaxInt64/unit {
		return 0, errHigh
	}
	return n * unit, nil
}

func formatSize(size int64) string {
	for _, u := range units {
		if size%u.size == 0 {
			return strconv.FormatInt(size/u.size, 10) + u.name
		}
	}
	return strconv.FormatInt(size, 10)
}

func parseCount(text string) (int64, error) {
	n, err := strconv.ParseInt(text, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange) && n > 0:
		return 0, errHigh
	case err == nil && n <= 0 || errors.Is(err, strconv.ErrRange):
		return 0, errLow
	case err != nil:
		return 0, errNumber
	}
	return n, nil
}

func parseTime(text string) (time.Duration, error) {
	d, err := time.ParseDuration(text)
	if err != nil {
		return 0, errors.New("the time is not one such as 90s or 1h30m, or too long")
	}
	if d <= 0 {
		return 0, errLow
	}
	return d, nil
}

// packetLimits returns the default limits for a list of packets, which needs the
// whole file. FFmpeg can read some parts twice. The output is enough for more than
// five million packets.
func packetLimits(size int64) mediabox.Limits {
	limits := mediabox.DefaultLimits()
	if size > (math.MaxInt64-limits.ReadBytes)/2 {
		limits.ReadBytes = math.MaxInt64
	} else {
		limits.ReadBytes += 2 * size
	}
	limits.Requests += size / (4 << 10)
	limits.Output = 256 << 20
	limits.Work = 10 * time.Minute
	limits.Total = time.Hour
	return limits
}
