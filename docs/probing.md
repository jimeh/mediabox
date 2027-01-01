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

## Channel layouts

`Audio.Layout` says which channels a stream has. It is one of these:

| `Layout` | When |
| --- | --- |
| A name such as `stereo`, `5.1` or `5.1(side)` | FFmpeg has a name for these channels in this order |
| A list such as `4 channels (FL+FR+LFE+BC)` | It has none |
| `ambisonic 1`, or `ambisonic 1+stereo` | Ambisonic sound in its usual order. The number is its ambisonic order, and what follows the `+` is the layout of the other channels, which can be a list too |
| Empty | The file only says how many channels there are, or knows none of them. Use `Audio.Channels` then |

`ffmpeg -layouts` prints the names of the usual layouts and channels. A list can also have
`AMBI0`, `AMBI1` and so on for ambisonic channels in another order, `USR` and a number for a
channel that FFmpeg has no name for, `UNK` for one that is not known, and `UNSD` for one that
is not used.

`Layout` is also empty if the text would have more than 96 characters, as a list of very many
channels can.

## Streams that are left out

`Facts.Streams` has at most 256 streams. `Facts.StreamsLeftOut` is how many more FFmpeg
found, and 0 for nearly every file. It cannot count these:

- **Streams that show up late.** In containers such as FLV and MPEG-TS, FFmpeg can find a
  stream only with its first packet. If that comes after the part that was read, the stream
  is neither in `Streams` nor in `StreamsLeftOut`. If `ReadToEnd` is true, there are none.
- **More than 1000 streams in all**, where FFmpeg stops. For Matroska, `StreamsLeftOut` is
  744 then, or slightly less, because FFmpeg skips tracks of a kind that it does not support.
  Other containers, such as MP4, give no facts, and the run ends with the reason `memory`,
  although more memory does not help.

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

## Codec headers

Many codecs have a header that a decoder needs before the first packet, such as the
parameter sets of H.264 and HEVC. FFmpeg calls it extradata. If you set
`ProbeOptions.CodecHeaders`, `Probe.CodecHeaders` has it as raw bytes for each
stream, in the order of `Facts.Streams`. It can help to find out what is wrong with
a file when you do not have the file itself.

| `Size` | `Data` | What it means |
| --- | --- | --- |
| 0 | `nil` | FFmpeg has no header for the stream. The file may still have one, see below |
| more than 0 | `Size` bytes | The whole header |
| more than 0 | `nil` | The header was left out, and `Size` is its real size |

A header is left out if it has more than 256 KiB, or if it does not fit into what is
left of 2 MiB for all streams of the file together. A smaller one of a later stream
can still fit. A header is never cut. All of them count for `Limits.Output`, together
with the facts, tags and warnings. If you ask for tags too, or have set a lower limit,
a file with much of both can need a higher one.

**Treat the bytes as untrusted, and as private.** mediabox does not look into them.
They can hold text, such as a title or the notes of an encoder. For a stream of the
kind `attachment`, they are the whole attached file, such as a font.

The bytes are those that FFmpeg has after it read the header of the file, and before it
read on to find more facts. **They are not always the bytes in the file.** For MP4 and
Matroska they mostly are, such as the content of `avcC` or `hvcC`, or the CodecPrivate.
These are the exceptions that you are most likely to see, and there are others:

- A stream often has no header if its parameters are only in the packets. That is usual
  for the video in MPEG-TS and FLV, and for files without a container. The same goes for
  a stream that only shows up later in the file.
- FFmpeg drops the header of VP9, both the CodecPrivate in Matroska and `vpcC` in MP4.
  The stream then looks like one that has none in the file.
- It only keeps a part of some headers. For FLAC in Matroska and MP4 that is the
  STREAMINFO block without the `fLaC` in front of it. In Matroska it leaves out a
  `BITMAPINFOHEADER` or `WAVEFORMATEX`, and what comes before the codec's own part for
  RealVideo and RealAudio. If a track in MP4 has more than one sample description, only
  the header of the first one is there.
- It changes others. It unpacks a compressed CodecPrivate, turns `dOps` of Opus in MP4
  into an `OpusHead`, adds the content of `lhvC` to that of `hvcC`, puts the head of a
  box in front of ALAC in Matroska, and turns the palette of a DVD subtitle in MP4 into
  text.
- For some codecs it makes a header from other fields, such as for AAC, TTA and WavPack
  in Matroska, for AVC-Intra, and for Opus in MPEG-TS.

## Warnings

A `Report` has FFmpeg's warnings as the text in its source code, such as
`Packet corrupt (stream = %d)`, without the values. So a report has no text from the
file, and you can log it. A text that is not in the module is dropped. Only a file
that takes over the module could give away a little of itself in warnings, see
[the design](design.md#the-boundary).
