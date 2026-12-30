# What the facts mean

Names of formats, codecs and colours are those of FFmpeg. The comments in
[facts.go](../facts.go) say for each field what it holds if it is not known.
`Version.Facts` grows when the same file can give other facts than before, so
that a caller who stored them knows what to read again.

Most facts are what `ffprobe` says. This page lists where mediabox looks further
or decides otherwise. [The test files](../testmedia/README.md) show each case.

## Facts that are only in the pictures

For HEVC, and for H.264 whose header names an HDR format, one key frame is
decoded. The same is done for every film whose first picture comes so late that
FFmpeg has stopped to look for it.

- HLG for older televisions has another transfer in its header. Only a message
  beside each picture says HLG, and `Transfer` is then `arib-std-b67`.
- The data of the display, the light level and HDR10+ can also be there alone.

For AV1, these facts are only known if the container has them. FFmpeg's own AV1
decoder needs the hardware of a graphics card.

`KeyFrame` says if a key frame was seen. If one or the size is missing after the
usual start of a file, reading goes on within the limits. `ReadToEnd` says that
all packets were looked at. A video without a size and key frame then has none,
as in an encrypted broadcast.

## Frame rate

`FrameRate` is the average. If the times of the pictures fit an even rate that is
less than 3% away, it is that one. A container that does not state the rate would
otherwise give 293/12 instead of 24000/1001.

## Where things end

`Facts.Duration` is that of the whole file, and `DurationFrom` says where it
comes from. `Stream.End` is where one stream ends. Sound can go on for minutes
after the last picture.

- **MP4**: the header has the end of every track.
- **MPEG-TS and MPEG-PS**: FFmpeg measures it at the end of the file.
- **Matroska**: reads from the last key frame in the index to the end of the
  file, if the limits allow it. Without an index it is not known.
- **MP4 in fragments**: the header has no duration. FFmpeg would read the head of
  every fragment, which are more than 1,000 requests for two hours. Instead, only
  the last fragments are read. An index at the end of the file helps to find them
  but is not trusted to be complete. Otherwise the file is searched back from its
  end. A fragment can lack its time, and then the ones before it are read, too,
  up to one that has a time. If none has, the duration is not known.
- **Other containers**: not known.

`DurationFrom` is `estimate` if FFmpeg only divided the size by the bit rate. Do
not rely on such a duration.

## Faults of FFmpeg

`ffprobe` has these, too, and mediabox does not correct them.
[faults.txt](../testmedia/faults.txt) has a test file and the right value for
each.

- The duration of an MPEG-PS file is wrong if its clock starts again or jumps.
- That of an OGM file ends with the start of the last picture.
- The average frame rate of a Matroska file is the one that its header states,
  also if the pictures come less often.
- A Matroska chapter is missing if it starts before the one that is listed before
  it.
- Sound in an encrypted MPEG-TS file can be named `mp3` when it is `mp2`.

## Tags

Titles, names of streams and chapters and all other tags are only in `Tags`. The
text is valid UTF-8, but can have any character, also control characters. Text
that is not UTF-8 is repaired, a name is cut at 128 bytes and a value at 4 KiB.
At most 4,096 tags are returned, and no more once they take 4 MiB together in the
form in which the module returns them. So they leave enough of the default
`Limits.Output` for the facts. A warning in the report says so.

A stream's language is also in `Facts`, if it has the form of a code.

## Warnings

A `Report` has FFmpeg's warnings as the text in its source code, such as
`Packet corrupt (stream = %d)`, without the values. So a report has no text from
the file and can be logged. Texts that do not occur in the embedded module are
dropped. Only a file that takes over the module could give away a little in
warnings, see [the design](design.md#the-boundary).
