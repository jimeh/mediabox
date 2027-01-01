# Segments

`Engine.WriteSegment` copies the part of a film between two key frames into fragmented MP4, and
`Engine.WriteHeader` writes the one header that fits all segments. Together they are what HLS
calls a media segment and its `EXT-X-MAP`. Pictures and sound are copied and not converted, so a
player has to know the codecs of the file.

```go
list, _, err := engine.KeyFrames(ctx, source, mediabox.KeyFrameOptions{})
if err != nil {
	return err
}
tracks := mediabox.Tracks{Film: &list.Stream, Sound: []int{1}}
header, _, err := engine.WriteHeader(ctx, source, headerFile, mediabox.HeaderOptions{Tracks: tracks})
if err != nil {
	return err
}
part, _, err := engine.WriteSegment(ctx, source, segmentFile, mediabox.SegmentOptions{
	Tracks: header.Tracks,
	Keys:   list,
	From:   0,
	To:     3, // the segment ends in front of this key frame
})
if err != nil {
	return err
}
fmt.Println(part.Refused, part.Cut)
```

Each segment is made in a run of its own, in any order and on any machine. A segment does not
depend on the ones before it. The same file, options and module always give the same bytes.

**A segment is not safer than its file.** It has the pictures and the sound as they are in the
file, so a file that attacks a decoder still does so after this. Read
[Serve the result](#serve-the-result) before a browser gets one.

## What is promised

Only MP4 and Matroska, with WebM, are tested for this. Other containers, such as MPEG-TS, M2TS and
AVI, are not refused, and some files work. Pictures and sound can be missing or at the wrong time in
them.

For MP4 and Matroska, the tests compare every segment of each test file with what native FFmpeg
decodes from the original: each picture and its time, and each packet of sound and its time. The
segments are made in random order, and compared when they are joined and when a player begins with a
later one. [testmedia/segments.txt](../testmedia/segments.txt) lists every difference that is left,
with its reason.

- **Each packet is in exactly one segment.** The pictures go from one key frame up to the next one
  that you chose. The sound goes from the time of the first to the time of the second. The first
  segment also has the sound in front of its key frame. If `To` is the number of key frames, the
  segment goes on to the end of the file.
- **The sound is found where the file stores it**, up to 1 second in front of its picture and up to
  `SoundWait` behind it, which is 3 seconds by default. In an MP4 file without fragments, the distance
  does not matter in front of it.
- **Tracks of Matroska that are compressed** with zlib, or without the bytes that all packets start
  with, are unpacked.
- **HDR10, HLG and Dolby Vision**: the header says what the file says about them, also if only the first
  picture says it. For AV1, [only the container can say it](probing.md). A film of profile 5 has the name
  `dvh1`, because a player without Dolby Vision would show it in wrong colours. All other HEVC has the
  name `hvc1`, which players of Apple need.
- **Dolby Vision of profile 7 becomes HDR10.** That is the kind with two layers, which copies of 4K
  Blu-ray discs have. Safari and Chromium on macOS refuse the whole film if the header names it. So the
  header does not, and they play the first layer. The second one stays in the pictures, and players
  ignore it. `Probe` still says that the file has Dolby Vision.

A file needs a film. Without one, both methods end with the reason `no-stream`.

## What the two methods return

`Part.Tracks` are the tracks that the result has. Give those of the header to each segment, as above.
A track of sound that you asked for can be missing in it:

- MP4 cannot store the codec. That is also so for TrueHD here. Its packets are closer together
  than the milliseconds of Matroska, and the muxer refuses packets with the same time.
- The muxer describes AC-3 and E-AC-3 from their packets, and AAC if the file does not describe it.
  The module looks for these from the start of the file, and gives up before it reaches a limit. A
  sound that starts later than that is left out, with a warning in the report. Raise
  `Limits.ReadBytes` to look further.

`Part.Refused` counts packets that the muxer did not take, mostly because of a time that cannot be
right. `Part.Cut` says that the file ended or was damaged in front of the end of the segment. In both
cases there is no error, because the rest of the segment can be used. A file that was cut off does not
always tell. If one in fragments ends exactly between two of them, `Part.Cut` is not set. It can also be
set for a segment that lacks nothing: if a file ends where the module still looks for late sound of the
segment, it does not know whether there was any.

With an error, the `Part` is nil and nothing that was written can be used. A segment goes to your
`io.Writer` while it is made, so write it to a place where you can throw it away. If the writer fails
or takes too little, the run ends with the reason `writer`, and `errors.Is` finds its error. The time
in the writer does not count as work, but for `Limits.Total`. A writer that never returns does not hold
up the run for longer than that, as with `Source.ReadAt`.

## Choose where segments start

Every segment starts with a key frame, and the list has all of them. HLS and DASH want segments of
about the same length, such as 6 seconds: go through the list, and start a new segment when that time
has passed.

The time of a segment in a playlist is the difference of `KeyFrame.Start`. The first segment also has
all sound before its picture, so count it from the start of the file, which is 0. For MP4,
`KeyFrame.Start` is the time at which a key frame is decoded, and can be slightly below 0. The list comes from the file, so expect that it is very long, and
that its times go back or are far apart. In a damaged file, neighbouring key frames can have the same `Time`.
No segment can start or end at the second one, because the module finds its place by the time. `WriteSegment`
then returns an error that says so, without a run.

Store the list as a whole with `Report.Version.ModuleSHA256`, as
[its page says](key-frames.md#store-a-list), and make all segments and the header with the same module.
The module does not trust the list. One of another file gives the reason `invalid` or wrong pictures,
but the run keeps to its limits.

### Key frames that later pictures jump over

Some films have open groups of pictures. Pictures that come behind a key frame in the file are shown in
front of it, and refer to pictures before it. They are in the segment of that key frame. Joined
segments have all pictures. **If a player begins at such a segment, or jumps to it, these few pictures
cannot be decoded.** FFmpeg and most players leave them out, and show the key frame first. In the test
files these are 1 to 5 pictures, which is up to a fifth of a second. VVC can have more.

Chromium does not leave them out in H.264. If you jump to such a place, it stops with the error
`PIPELINE_ERROR_DECODE`. It does the same if it plays the original file. Playing on from the segment
before it works.

## What it reads

A segment does not read the file from its start. The module opens the file, goes to the place that
the list has, and reads on in requests of 256 KiB.

| Two hours of film, and a segment of 20 s from the middle | Requests | Bytes read | Of these, to open the file |
| --- | --- | --- | --- |
| Matroska | 5 | 1.1 MB | 64 KB |
| MP4 in 1,440 fragments | 3 | 0.6 MB | 64 KB |
| MP4 | 29 | 6.2 MB | 5.7 MB |

- No byte is read twice in files with a few tracks, also if the pictures and each sound are far apart in
  a fragment. The module keeps what FFmpeg needs next in each track. Some requests can be made again in
  files with many tracks, above all if their fragments last minutes and you want all of the sounds, and
  in files with more than about 60 chapters. That costs time, and does not change the result.
- What is read beside the segment is the start of the file, at least 1 second in front of it, and up
  to `SoundWait` and 1 second more behind it, or until each sound has passed the end.
- **The header of an MP4 file without fragments describes every picture and every packet of sound.**
  FFmpeg needs all of it each time, so a long film costs some megabytes for each segment. If your
  storage is far away, keep the start and the end of the file in a cache.
- The index of a Matroska file is not read for a segment if it is at the end of the file. If it is in
  front of the pictures, it is read each time.
- If a fragment of an MP4 file does not say its time (`tfdt`), the module has to read the heads of all
  fragments for each segment.

The module never holds a whole segment. A fragment ends after about 8 MiB, so a segment of 222 MiB
needs 44 MiB of memory.

## Limits

`WriteHeader` has the defaults of `DefaultLimits`, as `Probe` has. A header needs little more than
opening the file, and usually is smaller than 10 KB. Of HEVC, and of H.264 in the colours of HDR, the
module decodes the first key frame for it, as it does for the facts.

`WriteSegment` has those of `DefaultSegmentLimits`, which depend on the size of the file:

| Limit | Default | Why |
| --- | --- | --- |
| `Memory` | 256 MiB | The index of a long MP4 file needs the most, 67 MiB for two hours |
| `ReadBytes` | 64 MiB and twice the size of the file | One segment can be the whole film. The rest is for opening the file |
| `Requests` | One for each 64 KiB of `ReadBytes` | FFmpeg can jump a lot in a file whose sound is far from its pictures |
| `Output` | 16 MiB and the size of the file | The packets are copied, and the muxer adds a few bytes to each |
| `Work` | 30 seconds, and 10 more for each GiB | |
| `Total` | 5 minutes, and 2 more for each GiB | |

These are far above what most segments need. Only a file whose tracks are compressed can need more
`Output`, because its unpacked packets can be larger than the file. If you make short segments for a
viewer who waits, set lower limits, but leave `Memory` far above what your files need. FFmpeg does not
always say that it got no memory, and a header can then have a wrong start time.

## Serve the result

The package checks the outer boxes before it hands bytes to your writer:

- A header has one `ftyp` and one `moov` and nothing else. Its tracks are those of `Part.Tracks`.
- A segment has only fragments, each with one `moof` and one `mdat`. Every size adds up, each track is
  one of the part, and all samples are inside the data of their fragment.

So what a module returns that a file has taken over never begins as HTML or a playlist does. **This proves nothing about
the pictures and the sound, and nothing about what is inside the boxes of a track.** The data of a
fragment goes to your writer before its end is there, so only the return value says that a segment is
complete.

Therefore:

- **Serve the bytes with a fixed type**, such as `video/mp4`, and with the header
  `X-Content-Type-Options: nosniff`. Never let the bytes decide what the type is.
- **Give them only to programs that expect hostile media**, such as a browser. Put a native FFmpeg that
  reads them into a sandbox.
- **Do not count on a track staying hidden.** A file that takes over the module can put any part of
  itself into the result, also a track or a tag that you did not ask for. It has nothing from other
  files.

[Design](design.md#media-in-the-result) has more about this.

## What is not right yet

- **Edit lists of MP4 are not applied.** Pictures that the original hides, mostly a few at the start, are
  shown, and everything after them keeps its time.
- **Sound that is stored later than `SoundWait`** is missing. Raise it for such a file.
- **The clock of a recording can start again.** What comes after that is refused or missing. Mostly
  `Part.Refused` is then not 0, but pictures can also be missing without any sign: a segment ends at the
  first key frame that has the time of its end or a later one. If two key frames have the same time and
  are in one cluster of Matroska, a segment can also begin at the wrong one.
- **A film that changes its size or codec settings in the middle** has the header of its start. Later
  pictures can then not be decoded.
- **Packets of E-AC-3 with less than 6 blocks** are joined, because MP4 wants 6. At the end of a segment,
  a rest of up to 27 ms can be lost. Files with such packets are rare.
- **Pictures in Matroska** are shown at the right times. But the file does not say when they are decoded, so
  two segments can have a step of 1 ms between the times for that, or a hole if the pictures are not evenly
  spaced.
- **Sound that is stored very late can have a step of 1 ms between two segments.** Matroska rounds times to
  that, so each packet lasts until the next one starts. A segment does not wait longer than `SoundWait` to
  find out when that is.
- **The times in the fragments of an MP4 file can change their offset in the middle.** FFmpeg then moves
  all pictures when it has read that far, and a segment in front of it does not know of it.
- **Encrypted files** end with the reason `unsupported`.

## Try it in a browser

[tools/player](../tools/player/README.md) makes a header, segments and a playlist from local files,
and serves a page that plays them and looks for clicks between two segments. It is a tool for tests, and
not a part of the package.
