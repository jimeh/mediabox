# Key frames

`Engine.KeyFrames` lists the key frames of a film, which are the places where decoding can
start. For each one it says when it comes and where it is in the file. With that you can
plan parts of a film, and `Engine.WriteSegment` makes [segments for streaming](segments.md) from them.

```go
list, _, err := engine.KeyFrames(ctx, source, mediabox.KeyFrameOptions{})
if err != nil {
	return err
}
for _, frame := range list.Frames {
	fmt.Println(frame.Start, frame.Position)
}
```

If no key frame came from an index, these are the packets of the film that have `PacketKey` in the
list of `Packets`, in the same order. That includes those with `PacketDiscard`, which are decoded
but not shown. With an index that is right, the list is the same, but `KeyFrames` often needs only
a small part of the file. [What an index can hide](#what-an-index-can-hide) has the cases in which
the two differ. Without one, they are the same, except that:

- a key frame [without a time that can be used](#times) is left out,
- [something wrong with the sound](#sound-that-ends-packets) can end `Packets` earlier,
- if the heads of several fragments of an MP4 file are damaged, `Packets` can go on behind more of
  them, because FFmpeg can give a rest of the sound instead of the error, and
- the two need different amounts of memory and of the other limits, so a limit can end them at
  different places. What both have is the same.

`KeyFrameOptions.Stream` chooses the film. Without it, FFmpeg decides which one is the best,
and a cover never counts as a film. If the file has no film, or the chosen stream is none, the
run ends with the reason `no-stream`.

## Where the key frames come from

| Container | Without an index that can be used | With an index |
| --- | --- | --- |
| MP4 | The whole film, if the header does not say which pictures are key frames | The header describes every picture, so nothing else is read |
| MP4 in fragments | The whole file | The heads of the fragments, and from the last known key frame to the end |
| Matroska and WebM | The whole file | The index, and from its last key frame to the end |
| AVI | The whole file | The index, and from its last key frame to the end |
| All others, such as MPEG-TS, MPEG-PS and Ogg | The whole file | FFmpeg has no index of the file for them, so the whole file is read |

An index can stop early, for example if a recording was interrupted. So the module looks up
one key frame of the index in the file, and reads everything behind it. That is the last one whose
data is in the file. Later ones are behind the end of the file, and are left out. They do not make
the index wrong, because otherwise a file that is cut off would have to be read as a whole. The
module ignores the index and reads the whole film if:

- the key frame that it looks up is not there, or has another time or place,
- the index of a Matroska file has another place for a key frame that the module read while it
  opened the file, or
- the places in the index of a Matroska or AVI file do not grow with the times, also those of
  pictures that are no key frames. Then the clock of the film went back, or the index is wrong.

An MP4 file in fragments has its index in the heads of the fragments. If FFmpeg cannot read one of
them, because it is damaged or the file ends inside it, the module goes through the packets, and
the list is one without an index. The error is then also that of `Packets`, unless a limit ends one
of the two earlier. If the damage is in the part that FFmpeg reads to find the facts, the module does
not notice it. The list is then the same, but `FromIndex` can be `true`.

Such a file can also have an index of its fragments (`sidx`), mostly in front of them. The module
takes no key frame from it. It can be wrong, and it does not say where the key frames in the middle
of a fragment are. The module goes from head to head with and without it, and the list is the same.
There are two exceptions, in which FFmpeg itself uses that index, for `Packets` too:

- If a fragment does not say its time (`tfdt`), its time comes from the index, also if that is wrong.
- If the head of a fragment is damaged, FFmpeg can find the next one with the index, and go on there.
  Without the index, the list ends at the damage.

FFmpeg does not open a file if such an index in front of the fragments is for one of the tracks, and
points to other indexes or has no entries. Then no job of mediabox returns anything, and the run ends
with `unsupported` or `invalid`.

The header of an MP4 file can lack the list of key frames. If the codec has nothing but key frames,
such as ProRes, that is right, and all pictures are listed. For any other codec, or if the list is
there and empty, the module reads the whole film. The pictures of an MP4 file can also be in another
file. mediabox never opens that, so the list is empty.

### What an index can hide

`FromIndex` is `true` if some key frames came from the index. **Only the last one whose data is in
the file was looked up there.** So the list can be wrong without an error:

- If an index lacks key frames in the middle, the list lacks them too. If the time or the place of
  one in the middle is wrong, it is also wrong in the list. If its data would end behind the end of
  the file, it is not in the list.
- An index can name pictures that are no key frames. They are then in the list.
- If the file is damaged in the middle, `Packets` can end there, also without an error. The list from
  the index goes on, so it can have key frames that `Packets` does not reach.
- For codecs such as H.264, FFmpeg finds some key frames in the pictures themselves, although the
  file does not mark them. That happens in MP4, Matroska and AVI. The index does not have them, so
  `Packets` can have more.
- The clock of a Matroska file can go back, so that later key frames have exactly the times of
  earlier ones. FFmpeg keeps only the later ones of an index, so the list can lack the earlier
  ones. The module notices that if it has read one of the earlier ones and not the later one with
  the same time when the file is open. In a film of a few seconds, it can have read both.
- That clock can also go back within one cluster. The index does not say in which order the key
  frames of a cluster come. So the list has them in the order of their times, and it can have those
  of the last cluster of the index twice.
- An AVI file has no times, so FFmpeg counts the entries of its index. If an index lacks a picture
  in the middle, or all its places are off by the same number of pictures from there on, the
  later key frames have wrong times. The module cannot see that, because the last one is where the
  index says.
- In an MP4 file without fragments, the list is what its header says, and not even the last key
  frame is looked up.

An AVI file can have all its pictures first and then all its sound. FFmpeg reads such a file
only through its index, so neither `KeyFrames` nor `Packets` finds what is behind the end of the
index.

### Sound that ends Packets

`KeyFrames` leaves out the data of the sound and of the other streams, so it can go on where an error
in them ends `Packets`. What the heads of the file say about them is still read, and can end both.
The list can have more key frames than `Packets`, also if `FromIndex` is `false`, and either of them
can end without an error:

- The sound of an MP4 file is damaged, or is not in the file. `Packets` ends there.
- The sound of an AVI file is more than 2 seconds away from its pictures. `Packets` then finds
  nothing behind the end of the index, as for a file that has all its sound at the end.

### What it costs

These are generated films of two hours, with small pictures. Larger pictures make the file
larger, but not the index.

| File | Size | Key frames | Requests | Bytes read | Memory of the module |
| --- | --- | --- | --- | --- | --- |
| Matroska | 106 MB | 1,440 | 4 | 0.2 MB | 11 MiB |
| MP4 | 108 MB | 1,440 | 29 | 6.0 MB | 67 MiB |
| AVI | 117 MB | 1,560 | 32 | 6.8 MB | 27 MiB |
| MP4 in 1,440 fragments | 106 MB | 1,440 | 660 | 94 MB | 41 MiB |
| MP4 in 720 fragments, with a `sidx` | 273 MB | 1,440 | 722 | 47 MB | 21 MiB |

The index of MP4 and AVI has every picture and every packet of sound, and FFmpeg reads all of
it.

**A file in fragments needs about one request for each fragment**, because each has a head of its
own. Such a request reads at least 64 KiB. The first film in fragments has only 74 KB in each, so
nearly the whole file is read, and one request often covers more than one of them. The second one
has 379 KB in each, and only 17% of the file is read. Larger fragments make that part smaller.

### What reads the whole file

If the file is on a remote storage, all of it is transferred in these cases:

- The format has no index that FFmpeg gives to the module, such as MPEG-TS, MPEG-PS and Ogg.
- The index is missing, or the module has found out that it is wrong. The header of an MP4 file is
  no index either if it does not say which pictures are key frames.
- FFmpeg cannot read the head of a fragment of an MP4 file, because it is damaged or the file ends
  inside it.

In the second and third case, the module can have read nearly the whole file before that. So up to
about twice the size is transferred.

The module reads the file in parts of at most 256 KiB, and never keeps it in memory as a whole.
`Limits.ReadBytes` caps what is transferred. If it ends the run, the key frames that were found
until then are returned with the error.

## Files that are cut off

A picture whose data is not completely in the file cannot be decoded. In an MP4 file without
fragments, the header still describes it. It is then not in the list. The run ends with the reason
`invalid` together with the other key frames, also if only pictures are missing that are no key
frames. `Packets` can end without an error for the same file. If the header does not list the key
frames, the picture that is cut off can be in the list, as in `Packets`.

**A run without an error does not mean that the file is whole.** If an MP4 file ends inside the data
of its last fragment, for example, `KeyFrames` can succeed where `Packets` ends with `invalid`. The
key frames are the same. If it ends inside the head of a fragment, both have the same key frames with
a time that can be used, and the same reason. That is mostly `invalid`, but FFmpeg takes some of
these places for the end of the file, and then there is no error.

## Times

`Start` is relative to the start of the file, which is `Facts.Start`, or 0 if that is not known,
like the times of the facts. `Time` is the same as the file counts it, in units of
`Stream.TimeBase`, and exact.

| Container | What the time is |
| --- | --- |
| MP4 and AVI | When the picture is decoded, because that is what their index has. It can be some pictures before the time when it is shown, and `Start` can be slightly below 0 |
| All others | When the picture is shown. If the file does not say that, when it is decoded |

A key frame is left out if it has no time, or one more than about 146 years from the start, and
`Report.Warnings` says so. Times can go back, because the clock of a recording can start again. Two
key frames can have the same time.

## Positions

`Position` is where FFmpeg starts to read to find the key frame again:

| Container | What the position is |
| --- | --- |
| MP4 | The data of the picture |
| Matroska and WebM | The cluster with the picture, which can begin with other packets. If the file does not mark the picture as a key frame, it can be an earlier cluster with one that has the same time. Reading on from there still comes to the picture |
| AVI | The head of the chunk with the picture |
| All others | The packet, as in `Packets` |

It is -1 if it is not known. In Matroska, that also happens for a key frame that the file does not
mark as one, and if FFmpeg has already read a later one with the same time.

`Fragment` is where the head (`moof`) of the fragment with the key frame is, in an MP4 file in fragments.
It is -1 in all other files, and for a key frame that the header of such a file describes.
`WriteSegment` goes there, and so does not have to read the heads of all fragments again.

## Limits

Many files have to be read from start to end, so the defaults depend on the size of the file.
`DefaultKeyFrameLimits` returns them, and `KeyFrameOptions.Limits` changes single ones.

| Limit | Default |
| --- | --- |
| `Memory` | 256 MiB |
| `ReadBytes` | 64 MiB and twice the size of the file |
| `Requests` | One for each 64 KiB of `ReadBytes` |
| `Output` | 22 MiB, which is enough for about 720,000 key frames |
| `Work` | 30 seconds, and 10 more for each GiB |
| `Total` | 5 minutes, and 2 more for each GiB |

If a limit ends the run, or the file is damaged, `KeyFrames` returns the error together with the
first key frames of the list. It returns no list if the run ended before the module had compared
the index with the file. The module hands over what it has before each request for more of the
file. So only `Output`, `Memory` and the two times can lose key frames that it had already found, and
at most 128.

## Store a list

Store the list as a whole, with every field, together with `Report.Version.ModuleSHA256`, and make it
again when that has changed. `WriteSegment` needs all of it, also the entries in front of a segment. `Version.Facts` is only about the facts of `Probe`. Another version of FFmpeg or
of mediabox can find other key frames, for example in a damaged file. So do not join parts of two
lists.
