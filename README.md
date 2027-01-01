<div align="center">

# mediabox

**Read the technical facts of media files with FFmpeg, in isolation.**

[![GitHub Release](https://img.shields.io/github/v/release/jimeh/mediabox?filter=v*&logo=github&label=Release)](https://github.com/jimeh/mediabox/releases/latest)
[![Go Reference](https://img.shields.io/badge/pkg.go.dev-reference-007d9c?logo=go&logoColor=white)](https://pkg.go.dev/github.com/jimeh/mediabox)
[![GitHub Issues](https://img.shields.io/github/issues/jimeh/mediabox?logo=github&label=Issues)](https://github.com/jimeh/mediabox/issues)
[![GitHub Pull Requests](https://img.shields.io/github/issues-pr/jimeh/mediabox?logo=github&label=PRs)](https://github.com/jimeh/mediabox/pulls)
[![License](https://img.shields.io/github/license/jimeh/mediabox?label=License)](https://github.com/jimeh/mediabox/blob/main/LICENSE)

</div>

mediabox is a Go package that tells you what is in a media file: its streams,
codecs, sizes, colours, HDR data, frame rates, durations and more. It can also cut
a film into segments for HLS. FFmpeg reads the file, but you need neither an FFmpeg
installation nor cgo.

FFmpeg understands nearly every media file, but it is a large C code base with a
long history of faults that a crafted file can exploit. mediabox therefore
compiles FFmpeg to WebAssembly. The code that reads a file can only ask for bytes
of that one file and return records, which mediabox checks. It has no
access to other files, the network, the environment or the clock, and it is
stopped when it reaches a limit.

- **Probe files.** Get the technical facts of a file as Go structs. Titles and
  other tags are kept separate, and only returned if you ask for them. So are the
  raw headers of the codecs.
- **List packets.** Get the time, size and position of every packet, without any
  picture or sound data.
- **List key frames.** Get the time and position of every key frame of a film. If the
  file has an index, that often needs only a small part of the file.
- **Make segments for streaming.** Copy the part of an MP4 or Matroska film between two key
  frames into fragmented MP4, without converting it, and write the one header that fits all
  segments.
- **Read from anywhere.** A source is one function that reads a range of bytes,
  so a file can be on disk, in an object store or somewhere else.
- **Set limits.** You control how much memory, input, output and time each run
  can use.

There are two backends, with the same limits and results:

- **Native**, the default, runs a program that is made from the WebAssembly
  module. Each run gets its own process.
- **wazero** runs the module inside your process. mediabox uses it where the
  native program is not available or cannot be started. It is slower, above all
  to start.

mediabox is a small module without a promise of support, and its API can change.

## Requirements

mediabox needs Go 1.27, but no C compiler. There are native programs for Linux,
macOS and Windows, each on amd64 and arm64. Other platforms use wazero.

## Quick start

The module and the native programs are not part of the Go package. Your project
gets them with `go generate` and embeds them.

1. Add mediabox to your project:

   ```sh
   go get github.com/jimeh/mediabox
   ```

2. Create a package that only holds the built files, such as
   `internal/media/media.go`. List the platforms that you build for:

   ```go
   // Package media has the built files of mediabox.
   package media

   //go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms linux/amd64,darwin/arm64
   ```

3. Download the files:

   ```sh
   go generate ./...
   ```

   This checks them against the checksums in your version of mediabox, and writes
   them into that package with a variable `Files` that embeds them. Either commit
   the files, or run this in each fresh checkout and in CI before you build.

Then create an engine, and probe a file:

```go
func printStreams(ctx context.Context, name string) error {
	engine, err := mediabox.New(ctx, mediabox.Config{Files: media.Files})
	if err != nil {
		return err
	}
	defer engine.Close()

	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}

	source := mediabox.FromReaderAt(file, info.Size())
	probe, _, err := engine.Probe(ctx, source, mediabox.ProbeOptions{})
	if err != nil {
		return err
	}
	for _, stream := range probe.Facts.Streams {
		fmt.Println(stream.Index, stream.Kind, stream.Codec)
	}
	return nil
}
```

This prints one line for each stream, such as `0 video hevc`. The second value
that `Probe` returns is a report. It says how much the run read, how long it
took, and why it ended if it failed.

An engine can be used for many files, also at the same time, so a program
usually creates one and keeps it.

[Use mediabox in another project](docs/build.md#use-mediabox-in-another-project)
covers pinning, vendoring, libraries and programs for `go install`.

## Command line program

`mediabox probe` prints the facts of a local file, as a summary or as JSON, and
`mediabox packets` lists its packets. The programs for Linux, macOS and Windows
are in the [releases](https://github.com/jimeh/mediabox/releases/latest), and
[mise](https://mise.jdx.dev) can install them:

```sh
mise use github:jimeh/mediabox
mediabox probe film.mkv
```

[The command line program](docs/cli.md) describes its flags and the JSON.

## Limits

Each run ends when it reaches one of its limits, and `Report.Reason` says which.
You can set them for each run in its options. The defaults are enough to probe nearly
every file, but `Packets` reads the whole file and needs higher ones for all but small
files. [`KeyFrames`](docs/key-frames.md#limits) and
[`WriteSegment`](docs/segments.md#limits) have defaults of their own, which grow with
the size of the file.

These are the defaults of `Probe`, `Packets` and `WriteHeader`:

| Limit | Default | What it covers |
| --- | --- | --- |
| `Memory` | 256 MiB | The memory of the module |
| `ReadBytes` | 64 MiB | The bytes read from the source |
| `Requests` | 1,000 | The calls of `Source.ReadAt` |
| `Output` | 8 MiB | Everything that the module returns |
| `Work` | 30 seconds | The time without waiting for the source or your `io.Writer` |
| `Total` | 5 minutes | The whole time |

mediabox does not limit how many runs there are at the same time. Your program
has to, above all with wazero, where one run can take up to twice its memory
limit and 160 MiB more from your process.

## Documentation

- [API reference](https://pkg.go.dev/github.com/jimeh/mediabox)
- [What the facts mean](docs/probing.md), and where they differ from `ffprobe`
- [Key frames](docs/key-frames.md): where they come from, and what listing them costs
- [Segments](docs/segments.md): what is in them, what they cost, and **how to serve them
  safely**
- [Design](docs/design.md): how the isolation works, and what it does not protect
  against
- [Build and delivery](docs/build.md): how to get, build and pin the files, and
  what to do when you distribute them
- [Test files](testmedia/README.md)

## License

The code of mediabox is under the [MIT license](LICENSE).

The built files contain FFmpeg, which is used under the LGPL 2.1 or later and
without its GPL parts. If you distribute a program that contains them, see
[what the licenses ask for](docs/build.md#licenses). [NOTICE](NOTICE) lists
everything in the built files.
