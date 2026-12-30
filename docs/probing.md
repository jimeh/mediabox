# What the facts mean

Most facts that `Probe` returns are the same as those of `ffprobe`. This page
describes where mediabox looks further or decides otherwise, and which facts can be
wrong or unknown. [The test files](../testmedia/README.md) show each case.

Formats, codecs and colours have the names that FFmpeg uses. The comments in
[facts.go](../facts.go) say what each field holds if its value is not known.

If you store facts, store `Version.Facts` with them. It grows when the same file
can give other facts than before, so you know which files to probe again.

## Facts that are only in the pictures

Some facts are not in the header of a file, but only stored with its pictures:

- HLG video that older televisions can also show names another transfer function in
  its header. Only a message with each picture says that it is HLG. `Transfer` is
  then `arib-std-b67`.
- The description of the mastering display, the light level and HDR10+ metadata can
  also be there and nowhere else.

To find them, mediabox decodes one key frame of HEVC video, and of H.264 video whose
header names an HDR format. It does the same for every video whose first picture
comes so late that FFmpeg has stopped looking for it.

For AV1, these facts are only known if the container has them, because FFmpeg's own
AV1 decoder needs a graphics card.

### Videos without a size or key frame

`KeyFrame` says whether a key frame was seen. If the start of a file has no key
frame or does not tell the size of the picture, mediabox reads on within the limits.
`ReadToEnd` says that it looked at all packets. If the size or key frame is still
missing then, the file really has none, as in an encrypted broadcast.

## Frame rate

`FrameRate` is the average rate. If the times of the pictures fit an even rate that
is less than 3% away from it, `FrameRate` is the even rate. Otherwise, a file whose
container does not state the rate could give 293/12 instead of 24000/1001.

## Where things end

`Facts.Duration` is the duration of the whole file, and `DurationFrom` says where it
comes from. If that is `estimate`, FFmpeg only divided the size by the bit rate. Do
not rely on such a duration.

`Stream.End` is where one stream ends, because sound can go on for minutes after the
last picture. How mediabox finds it depends on the container:

| Container | Where the end comes from |
| --- | --- |
| MP4 | The header has the end of every track |
| MP4 in fragments | The last fragments, as described below |
| MPEG-TS and MPEG-PS | FFmpeg measures it at the end of the file |
| Matroska | mediabox reads from the last key frame in the index to the end of the file, if the limits allow it. The end is not known without an index, or if there is no video |
| Others | Not known |

### MP4 in fragments

The header of these files has no duration. FFmpeg would read the head of every
fragment, which can take more than 1,000 requests for two hours of video. mediabox
only reads the last fragments instead:

- It uses an index at the end of the file to find them, but does not trust that the
  index is complete. Without an index, it searches back from the end of the file.
- If a fragment does not say its time, it also reads the ones before it, up to one
  that does. If none does, the duration is not known.

## Faults of FFmpeg

These facts can be wrong. `ffprobe` has the same faults, and mediabox does not
correct them. [faults.txt](../testmedia/faults.txt) has a test file and the right
value for each.

- The duration of an MPEG-PS file is wrong if its clock starts again or jumps.
- The duration of an OGM file ends with the start of the last picture.
- The average frame rate of a Matroska file is the one that its header states,
  also if the pictures come less often.
- A Matroska chapter is missing if it starts before the one that is listed before
  it.
- Sound in an encrypted MPEG-TS file can be named `mp3` when it is `mp2`.

## Tags

Titles, names of streams and chapters, and all other tags are only in `Tags`, which
is `nil` unless you set `ProbeOptions.Tags`. A stream's language is also in `Facts`,
if it has the form of a code.

**Treat tags as untrusted text.** They are valid UTF-8, but can have any character,
including control characters.

- Text that is not UTF-8 is repaired.
- A name is cut at 128 bytes, and a value at 4 KiB.
- At most 4,096 tags are returned, and no more once they take 4 MiB together in the
  form in which the module returns them. That leaves enough of the default
  `Limits.Output` for the facts.

A warning in the report says if tags were changed or left out.

## Warnings

A `Report` has FFmpeg's warnings as the text in its source code, such as
`Packet corrupt (stream = %d)`, without the values. So a report has no text from the
file, and you can log it. A text that is not in the module is dropped. Only a file
that takes over the module could give away a little of itself in warnings, see
[the design](design.md#the-boundary).
