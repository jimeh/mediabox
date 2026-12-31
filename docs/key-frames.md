# Key frames

`Engine.KeyFrames` lists the key frames of a film, which are the places where decoding can
start. For each one it says when it comes and where it is in the file. With that you can
plan parts of a film, such as segments for streaming.

```go
list, _, err := engine.KeyFrames(ctx, source, mediabox.KeyFrameOptions{})
if err != nil {
	return err
}
for _, frame := range list.Frames {
	fmt.Println(frame.Start, frame.Position)
}
```

These are the packets of the film that have `PacketKey` in the list of `Packets`, in the same
order. That includes those with `PacketDiscard`, which are decoded but not shown. `KeyFrames`
often needs only a small part of the file to find them.

`KeyFrameOptions.Stream` chooses the film. Without it, FFmpeg decides which one is the best,
and a cover never counts as a film. If the file has no film, or the chosen stream is none, the
run ends with the reason `no-stream`.

## Where the key frames come from

| Container | Without an index that can be used | With an index |
| --- | --- | --- |
| MP4 | Cannot be read | The header describes every picture, so nothing else is read |
| MP4 in fragments | The whole file | The heads of the fragments, and from the last known key frame to the end |
| Matroska and WebM | The whole file | The index, and from its last key frame to the end |
| AVI | The whole file | The index, and from its last key frame to the end |
| All others, such as MPEG-TS, MPEG-PS and Ogg | The whole file | FFmpeg has no index of the file for them, so the whole file is read |

An index can stop early, for example if a recording was interrupted. So the module looks up
the last key frame of the index in the file, and reads everything behind it. If that key frame
is not there, the index is wrong. The module then ignores it and reads the whole file.

`FromIndex` is `true` if some key frames came from the index. **Only the last one of them was
compared with the pictures.** If an index lacks key frames in the middle, the list lacks them
too. If the time or the place of one in the middle is wrong, it is also wrong in the list.

An AVI file can have all its pictures first and then all its sound. FFmpeg reads such a file
only through its index, so neither `KeyFrames` nor `Packets` finds what is behind the end of the
index.

### What it costs

These are generated films of two hours, with small pictures. Larger pictures make the file
larger, but not the index.

| File | Size | Key frames | Requests | Bytes read | Memory of the module |
| --- | --- | --- | --- | --- | --- |
| Matroska | 106 MB | 1,440 | 4 | 0.2 MB | 11 MiB |
| MP4 | 108 MB | 1,440 | 29 | 6.0 MB | 67 MiB |
| AVI | 117 MB | 1,560 | 32 | 6.8 MB | 27 MiB |
| MP4 in 1,440 fragments | 106 MB | 1,440 | 661 | 95 MB | 51 MiB |

The index of MP4 and AVI has every picture and every packet of sound, and FFmpeg reads all of
it.

**A file in fragments needs about one request for each fragment**, because each has a head of its
own. Such a request reads at least 64 KiB. The fragments in the table have only 74 KB, so nearly
the whole file is read, and one request often covers more than one of them. If a file
has a complete index of its fragments in front of them (`sidx`), FFmpeg does not read their heads
when it opens the file. The module then goes through the whole file.

## Files that are cut off

A picture whose data is not completely in the file cannot be decoded. In an MP4 file without
fragments, the header still describes it. It is then not in the list, and the run ends with the
reason `invalid` together with the key frames before it. `Packets` can end without an error for
the same file.

**A run without an error does not mean that the file is whole.** If the last fragment of an MP4
file is cut off, for example, `KeyFrames` can succeed where `Packets` ends with `invalid`. The key
frames are the same.

## Times

`Start` is relative to the start of the file, which is `Facts.Start`, like the times of the
facts. `Time` is the same as the file counts it, in units of `Stream.TimeBase`, and exact.

| Container | What the time is |
| --- | --- |
| MP4 and AVI | When the picture is decoded, because that is what their index has. It can be some pictures before the time when it is shown, and `Start` can be slightly below 0 |
| All others | When the picture is shown. If the file does not say that, when it is decoded |

A key frame without a time is left out, and `Report.Warnings` says so. Times can go back, because
the clock of a recording can start again. Two key frames can have the same time.

## Positions

`Position` is where FFmpeg starts to read to find the key frame again:

| Container | What the position is |
| --- | --- |
| MP4 | The data of the picture |
| Matroska and WebM | The cluster with the picture, which can begin with other packets |
| AVI | The head of the chunk with the picture |
| All others | The packet, as in `Packets` |

It is -1 if it is not known.

## Limits

Many files have to be read from start to end, so the defaults depend on the size of the file.
`DefaultKeyFrameLimits` returns them, and `KeyFrameOptions.Limits` changes single ones.

| Limit | Default |
| --- | --- |
| `Memory` | 256 MiB |
| `ReadBytes` | 64 MiB and twice the size of the file |
| `Requests` | One for each 64 KiB of `ReadBytes` |
| `Output` | 16 MiB, which is enough for nearly 700,000 key frames |
| `Work` | 30 seconds, and 10 more for each GiB |
| `Total` | 5 minutes, and 2 more for each GiB |

If a limit ends the run, or the file is damaged, `KeyFrames` returns the error together with the
first key frames of the list. It returns no list if the run ended before the module had compared
the index with the file. The module hands over what it has before each request for more of the
file. So only `Output`, `Memory` and the two times can lose key frames that it had already found, and
at most 128.

## Store a list

Store the list as a whole, together with `Report.Version.ModuleSHA256`, and make it again when
that has changed. `Version.Facts` is only about the facts of `Probe`. Another version of FFmpeg or
of mediabox can find other key frames, for example in a damaged file. So do not join parts of two
lists.
