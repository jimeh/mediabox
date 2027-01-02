# Test files

These are recipes for media files, and the tests that read them. Most files are
small, and each has one property that programs often handle wrongly. Real files have
these properties too.

The files themselves are not in Git. `make.sh` generates them, and `public.sh`
downloads files that others published:

```sh
testmedia/make.sh /some/folder              # the ordinary ones, 470 MB in all
testmedia/make.sh /some/folder long         # long files and files with fragments
testmedia/make.sh /some/folder hostile      # files that ask for much work or memory
testmedia/make.sh /some/folder keys         # files only for the tests of key frames
testmedia/make.sh /some/folder segments     # files only for the tests of segments
testmedia/make.sh /some/folder ts-encrypted # one of them
testmedia/public.sh /some/other/folder      # files that others published
```

`make.sh` needs Docker, and makes the files in a container without a network. Both
scripts check every download against its SHA-256.

These files make up the recipes:

- `make.py` has one function for each file, with the name of the file.
- `hostile.py` has the functions for the hostile files.
- `containers.py` reads and writes Matroska, MP4, MPEG transport streams, AVI and
  Ogg, as far as the recipes need it. It makes the changes that no program would write
  on purpose.
- `Dockerfile` has the programs that make the files. They include GPL parts, and
  nothing of them gets into mediabox.
- `ffmpeg.Dockerfile` builds the `ffprobe` that the facts are compared with, and the `ffmpeg` that
  decodes the segments and the original.

The packages from Debian have no fixed version, so files that are made at
another time may differ in their bytes. The recipes check the property of a file
where a new version of an encoder could lose it.

## Tests

`mise run test:media` tests with the generated files, and `mise run test:public`
with those that others published and that state a license. Both run
`scripts/test-media.sh`, which makes or downloads missing files, and only opens
them in containers without a network.

- `facts/` has the facts of each generated file that is ordinary or long. They were checked by
  hand.
- `faults.txt` lists the recorded facts that are wrong, with the right ones.
- `differences.txt` lists where mediabox says something else than `ffprobe`, and
  why.
- `segments.txt` lists where joined or single segments are not as the original, and why.
- `small.txt` names the files that are small enough for the other platforms, where
  CI has no Docker. The tests also run with a folder that has only these, given in
  `MEDIABOX_MEDIA`.

To add a recipe, write its function and run `scripts/test-media.sh -update`, which
writes its file in `facts/`. Check those facts by hand before you commit them.

## Licenses

The files that `make.sh` makes contain only generated pictures and sound. One of
them needs a download, which is under the Apache License 2.0.

The licenses of the public files are in `public.txt`. Twelve files there state no
license. `public.sh` leaves them out unless you ask for them with
`--without-license`. **Never commit, cache or publish them, or files made from
them.**

## What the files show

### Facts

| File | What is special | What a program should do |
| --- | --- | --- |
| `hlg-only-in-pictures.mkv` | HEVC in HLG. The header says BT.2020 with 10 bits, for old televisions, and only a message in each picture says HLG | Report `arib-std-b67` |
| `hdr10-details-only-in-pictures.mkv` | HDR10 and HDR10+ whose brightness values are not in the header | Look into the first picture |
| `hevc-sets-only-in-pictures.mkv` | HEVC whose parameter sets are not in the header | Find size and format in the stream |
| `frame-rate-not-stated.mkv` | The container does not state the frame rate | Report 24000/1001 and not the average of a few pictures |
| `pictures-not-evenly-spaced.mkv` | Pictures are 40 to 400 ms apart | Not claim a regular rate |
| `sound-goes-on.mkv` | 12 s of picture and 60 s of sound | Know both ends |
| `mp4-hidden-start.mp4` | The first 1.5 s must not be shown. They are only there because decoding starts at a key frame | Not count them |
| `mp4-turned.mp4` | A small MP4 with fragments, German sound and a picture that is turned by 90 degrees | Report the rotation |
| `m2ts-sound-starts-late.m2ts` | The second sound track of a Blu-ray starts after 10 s | Know that there is a track |
| `ts-two-programmes.ts` | A broadcast with two programmes, each with a clock of its own | List the tracks of both |
| `ts-encrypted.ts` | An encrypted broadcast | Say after reading it that it has no size and no key frame |
| `zlib-tracks.mkv` | Sound and subtitles are compressed with zlib | Unpack them |
| `chapter-listed-late.mkv` | Chapters that are not in the order of their times | List all four |
| `tags-damaged.mkv` | Tags that are not UTF-8, very long or too many | Repair, shorten and count them |
| `tags-large.mkv` | 390 tags of 4 KiB with control characters, which take 9.6 MB as JSON | Leave some out, and still give the facts |
| `light-level-too-high.mkv` | A maximum brightness of more than 2^31, which no picture can have | Leave it out, and keep the average |

### Order and times

| File | What is special |
| --- | --- |
| `hevc-reordered-pictures.mkv` | Many pictures that refer to later ones |
| `h264-444-old-x264.mkv` | H.264 in 4:4:4 from x264 build 148. Its first picture says so in a note, and decoders need this to correct a fault of old versions |
| `large-segment.mkv` | 233 MB with one key frame in 15 s |
| `sound-stored-early.mkv`, `sound-stored-late.mkv`, `sound-stored-very-late.mkv`, `mp4-sound-stored-far-away.mp4` | The sound is stored 0.9 s before, 0.9 s after, 5 s after and up to 2 s away from its picture |
| `m2ts-equal-decoding-times.m2ts` | Every third key frame has the decoding time of the picture before it, as where two clips were joined |
| `vob-clock-restarts.vob`, `vob-clock-jumps.vob` | A DVD whose clock starts again after 8 s, and one whose clock jumps from 14 s to 100 s |
| `vob-few-times.vob` | As on a DVD, only key frames have times |
| `avi-xvid.avi`, `avi-xvid-packed.avi` | B-frames in AVI. The second one has two pictures in one chunk and then an empty one |
| `ogm-ac3.ogm`, `ogm-vorbis.ogm` | OGM numbers its pictures in the order of decoding, and only the last one of a page |

### Indexes and key frames

| File | What is special |
| --- | --- |
| `index-stops-early.mkv`, `avi-index-stops-early.avi` | The index only has the first half of the film |
| `index-missing.mkv` | Matroska without an index |
| `index-wrong.mkv` | Each entry of the index has the place of the next key frame |
| `fragments-index-in-front.mp4` | An index of all fragments (`sidx`) comes before them |
| `fragments-after-samples.mp4` | The header has the pictures of the first 2 s, and fragments have the others |
| `mp4-cut-off.mp4` | The header describes 60 s, but the file ends 343 bytes into the 16th of 30 key frames |
| `many-key-frames.mkv` | 50,000 key frames. FFmpeg drops every second entry of an index with more than about 43,000, unless a program allows more |
| `sound-with-cover.m4a` | The only picture is a cover, so there is no film |

### Sound

| File | What is special |
| --- | --- |
| `truehd-packet-without-time.mkv` | Two units of TrueHD share a block, so the second one has no time |
| `dtshd-changes-its-form.mkv` | DTS-HD where some frames have only the lossy core, so the decoder changes between two formats and between 5.1 and 7.1 |
| `dts-several-packets-in-a-block.mkv` | 8 packets of DTS in a block, which has only one time |
| `flac-times-off.mkv` | Times that are rounded, up to 1 ms early or late |
| `small-gap-in-sound.mkv` | The sound pauses for 15 ms at 10.5 s |
| `sound-in-bursts.mkv`, `sound-with-breaks.mkv` | Signals that some encoders make much louder |

### Long files

| File | What is special |
| --- | --- |
| `fragments.mp4` | Two hours in 1,440 fragments without an index. Reading the head of each needs too many requests |
| `fragments-with-index.mp4` | The same with an index at the end |
| `fragments-with-index-in-front.mp4` | Two hours in 720 fragments of 379 KB, with an index (`sidx`) in front of them |
| `fragments-index-stops-early.mp4` | An index that names only the first half of the fragments |
| `fragments-sound-goes-on.mp4` | 20 s of picture and 120 s of sound, so the last fragments have no picture |
| `fragments-start-late.mp4` | The picture starts after 7 s and ends at 67 s. `ffprobe` says 60 s |
| `fragments-false-start.mp4` | The data of the last fragment contains bytes that look like the start of another one |
| `fragments-cut-off.mp4` | The file ends in the middle of the last fragment |
| `fragments-one-track-ends-early.mp4` | One of two sound tracks ends after 1 s, and more than 300 fragments with only the other one follow |
| `fragments-last-without-time.mp4` | The last fragment does not say its time. It follows the one before |
| `fragments-without-times.mp4` | No fragment says its time |
| `fragments-after-many-boxes.mp4` | 100 empty boxes come before the header |
| `long-mp4.mp4`, `long-matroska.mkv`, `long-avi.avi` | Two hours with a complete index, to see how little of the file is needed to list the key frames |
| `sound-goes-on-long.mkv` | 12 s of picture and 8 minutes of sound with 640 kbit/s |

### Hostile files

These files claim more than they have, such as a header of 1 GB, four billion
samples, or a block that unpacks to 512 MB. A program must end within its limits,
with an error or a result. Some are sparse files with a hole of up to 1.2 GB, which
takes no space on the disk.

### Files for the key frames

Most of these have an index that is wrong or cannot say what the film has, so using it would give
a wrong list. Their facts are not recorded.

| File | What is special |
| --- | --- |
| `cues-first-cluster.mkv`, `cues-one-cluster-early.mkv` | Every entry of the index has the place of the first cluster, or of the one before its own |
| `cues-last-one-early.mkv` | An index of the first half, where only the last entry has a wrong place |
| `cues-key-frame-not-marked.mkv` | The same, but the block of that key frame is also not marked as one, so only the picture shows it |
| `cues-in-seconds.mkv` | The times in the index are in seconds, and those of the file in milliseconds |
| `cues-clock-restarts.mkv`, `cues-clock-restarts-shifted.mkv` | The index is right, but the clock starts again after 30 s. In the second one, all times are 30 ms later then |
| `times-repeat.mkv`, `times-go-back.mkv` | A few key frames without an index, whose times repeat or go back |
| `avi-index-last-too-early.avi`, `avi-index-last-off-by-one.avi` | The last key frame has the place of the one before, or is off by a byte |
| `avi-index-last-too-late.avi` | The last key frame has the place of a later picture. FFmpeg has no parser for this codec, so it believes the index |
| `avi-index-off-by-pictures.avi` | From the middle on, each entry has the place of a later picture, and the last key frame has that of the one before |
| `fragments-unknown-box-in-front.mp4` | A box that is seldom the first one comes before everything else |
| `fragments-keys-inside.mp4`, `fragments-keys-inside-with-sound.mp4` | An index (`sidx`) in front of fragments of 5 s, with a key frame every 2 s, so most are in the middle of a fragment. The second one has sound, and an index for each track |
| `fragments-sound-in-iamf.mp4` | The sound has the format IAMF, which FFmpeg reads even if a program does not want it |
| `fragments-damaged-head-hidden.mp4`, `fragments-damaged-head-hidden-with-index.mp4` | The head of the 7th fragment is damaged, and FFmpeg gives a rest of the sound instead of the error. In the second one, it goes on behind the fragment, because of an index (`sidx`) in front |
| `fragments-cut-off-in-a-head.mp4` | The file ends in the head of a fragment, inside of the list of its pictures. So FFmpeg cannot open it with an index |
| `fragments-start-damaged.mp4` | The first fragment has a time of millions of years, so the start of the file is not known |
| `fragments-too-many-samples.mp4` | The head of a fragment says that it has 12 million samples of sound. FFmpeg does not have the memory for them |
| `fragments-times-reordered-later.mp4` | Only pictures, and some are shown before they are decoded, from the middle on by 6 pictures more. FFmpeg says another start of the file if it knows that when it opens it |
| `mp4-keys-not-listed.mp4`, `mp4-keys-listed-as-none.mp4` | The list of key frames is missing or empty, so only the pictures say which ones are |
| `mp4-keys-not-listed-cut-off.mp4` | The list is missing too, and the file ends inside of the 6th key frame, in bytes that only fill it up |
| `mp4-only-key-frames-cut-off.mp4` | MPEG-1, where every picture is a key frame and nothing lists them. The file ends inside of the 6th one |
| `mov-only-key-frames.mov`, `mov-only-key-frames-listed-as-none.mov` | Motion JPEG, where every picture is a key frame. The list of key frames is missing or empty |
| `mp4-samples-in-another-file.mp4` | The header says that the pictures and the sound are in another file |
| `mp4-cut-off-behind-the-keys.mp4` | The header describes 20 s, but the file ends in a picture behind the last key frame |

### Files for the segments

The tests of segments also use the files above. These have what the others do not. Their facts are
not recorded.

| File | What is special |
| --- | --- |
| `av1-opus.mkv`, `av1-opus.mp4`, `vp9-vorbis.webm` | Codecs that browsers play |
| `hevc-eac3.mkv`, `hevc-eac3.mp4`, `hevc-eac3-fragments.mp4` | Open groups of pictures in each container, and sound that the muxer can only describe from its packets |
| `h264-open-groups.mkv`, `h264-open-groups.mp4` | Open groups of pictures in H.264 |
| `h264-ac3-44100.mkv`, `h264-flac-96000.mkv`, `h264-mp3.mkv` | Packets whose length is no whole number of milliseconds, so Matroska rounds their times |
| `fine-times.mp4` | The unit of its times is 100 ns |
| `ac3-finer-clock.mp4` | The unit of time of its AC-3 is shorter than a sample |
| `av1-opus-starts-late.mkv` | The times start at 30 s |
| `sounds-stored-apart.mkv` | One sound is stored 0.8 s before its picture, and another one 2.6 s after it |
| `sound-with-a-long-gap.mkv` | The sound has a gap of 6 s with so many bytes of pictures that a segment gets several fragments |
| `sound-with-many-gaps.mkv` | The same, with a gap behind each packet of sound, so that there is one wherever a fragment ends |
| `film-not-for-mp4.mkv` | A film that MP4 cannot store, with a sound that it can |
| `h264-444-old-x264-short-groups.mkv` | As `h264-444-old-x264.mkv`, with a key frame each half a second and some of its sound in front of the first picture |
| `eac3-short-packets.mkv` | Packets of E-AC-3 with less than the 6 blocks that one in MP4 has to have |
| `sound-stored-very-late-and-ends.mkv` | Two sounds are stored 7 s after their pictures, and the second one ends after 20 s |
| `sound-stored-very-late-with-a-gap.mkv` | The sound is stored 7 s late and has a gap of 15 s |
| `sound-becomes-late.mkv` | The sound is beside its picture, and after 4 s it is stored 7 s behind it |
| `sounds-stored-early-and-very-late.mkv` | One sound is stored 0.9 s before its picture, and the other one starts at 5.8 s and is stored 29.5 s behind it |
| `mp4-hidden-for-long.mp4` | An edit list hides 70 s, because the film has only one key frame |
| `mp4-hidden-uneven.mp4` | As `mp4-hidden-start.mp4`, but two of the hidden pictures are decoded 1/24000 s apart |
| `mp4-hidden-start-of-film-and-sound.mp4` | As `mp4-hidden-start.mp4`, and the sound has an empty part and then also hides its start |
| `mp4-hidden-whole.mp4` | The edit list of the film only has an empty part, so nothing is shown |
| `mp4-hidden-fast.mp4` | 5 s are hidden of a film with 240 pictures in a second, so they have no room in front of the second one that is shown |
| `mp4-edit-list-with-a-gap.mp4` | Only key frames, and an edit list with two parts and 2 s of nothing between them |
| `mp4-edit-list-hides-between.mp4` | As the one before, but one picture is hidden between two others |
| `mp4-hidden-end.mp4` | An edit list hides the pictures from 5 s on, and one of them is needed to decode those before it |
| `mp4-edit-list-in-parts.mp4`, `mp4-edit-list-of-sound-in-parts.mp4` | An edit list leaves something out in the middle of the film, or shows a part of the sound twice |
| `sound-only-in-the-middle.mkv` | One sound exists for only a part of the film |
| `sound-ends-early.mkv` | 100 MB in which a sound ends at the start. A segment that waits for its packets holds all others |
| `compressed-tracks.mkv` | Pictures that are compressed with zlib, and sound without the bytes that all packets start with |
| `fragments-with-film-without-times.mp4` | The film has no time in any fragment (`tfdt`) |
| `fragments-offsets-below-zero.mp4` | Pictures are shown before the time at which they are decoded, as `negative_cts_offsets` makes them |
| `dolby-vision-two-layers.mkv` | Dolby Vision of profile 7: each picture has those of a second layer, and metadata. The metadata is only filling |

### Public files

`public.txt` has their addresses. They come from the tests of
[AndroidX Media](https://github.com/androidx/media) and from
[Jellyfin](https://repo.jellyfin.org/test-videos/), and those without a license
from [FFmpeg's samples](https://samples.ffmpeg.org/). They have edit lists,
HDR10, HDR10+, HLG and Dolby Vision, the kinds of DTS, and damaged files.
