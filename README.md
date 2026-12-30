# mediabox

A Go package that reads the technical facts of media files with FFmpeg, in
isolation.

FFmpeg understands nearly every media file, and has had many faults that a
prepared file could use. mediabox compiles it to WebAssembly. The code that reads
a file can only ask for bytes of that one file and return small records, which
are checked. It has no access to files, the network, the environment or the
clock, and ends when it reaches a limit.

There are two ways to run it, with the same limits and results:

- **Native**, the default: a program for each platform that is made from the
  WebAssembly module with `wasm2c`. Every run is a process of its own.
- **wazero**: the module itself, inside your process, where a program cannot be
  started.

This is a small module without a promise of support. Its API can change.

## Use it

This package does not contain the module and the native programs. Your project
gets them with `go generate`, into a small package of its own, such as
`internal/media/media.go`:

```go
// Package media has the built files of mediabox.
package media

//go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms linux/amd64,darwin/arm64
```

```sh
go get github.com/jimeh/mediabox
go generate ./...
```

This downloads the files, compares them with the checksums of your version of
mediabox, and writes them there with a variable `Files` that embeds them. Run it in
each fresh checkout and in CI before you build, or commit the files.
[docs/build.md](docs/build.md#use-it-in-another-project) has the details, and what
to do while this repository is private or has no release.

```go
engine, err := mediabox.New(ctx, mediabox.Config{Files: media.Files})
if err != nil {
	return err
}
defer engine.Close()

file, err := os.Open("film.mkv")
if err != nil {
	return err
}
defer file.Close()
info, err := file.Stat()
if err != nil {
	return err
}

source := mediabox.FromReaderAt(file, info.Size())
probe, report, err := engine.Probe(ctx, source, mediabox.ProbeOptions{})
if err != nil {
	// report.Reason says which limit was reached, or what was wrong.
	return err
}
for _, stream := range probe.Facts.Streams {
	fmt.Println(stream.Index, stream.Kind, stream.Codec)
}
```

- `Probe` returns facts such as streams, codecs, sizes, colours, HDR data, frame
  rates and where each stream ends. Titles and tags are apart, and only returned
  if you ask for them.
- `Packets` lists all packets with their times, sizes and places, without any
  picture or sound.
- `Source.ReadAt` can read from anywhere, such as a file or an object store.
- `Limits` belong to the caller. The defaults are 256 MiB of memory, 64 MiB in
  1,000 requests, 8 MiB of output, 30 seconds of work and 5 minutes in all.
- The caller decides how many runs there are at the same time. With wazero, one can
  take up to twice its memory limit and 160 MiB from your process.

It works on Linux, macOS and Windows, on amd64 and arm64, and needs Go 1.27 but
no C compiler.

## More

- [How it works and what it protects against](docs/design.md)
- [What the facts mean](docs/probing.md)
- [How it is built, and the licenses](docs/build.md)
- [The test files](testmedia/README.md)

## Licenses

The code of mediabox itself is under the [MIT license](LICENSE).

FFmpeg, which is in the built files, is used under the LGPL 2.1 or later, without
its GPL parts. [NOTICE](NOTICE) lists everything that they contain.
