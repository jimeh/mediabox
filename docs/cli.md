# The command line program

`mediabox` prints the technical facts of a media file, or lists its packets. It uses
the Go package of the same name, so FFmpeg reads the file in isolation and within
limits, as the [design](design.md) describes.

```sh
mediabox probe film.mkv                  # a summary for people
mediabox probe --json film.mkv           # the same facts and more, for scripts
mediabox packets --json film.mkv         # every packet of the file
```

It reads one local file, and never writes to it. It does not read addresses, pipes or
the standard input.

## Install

There are programs for Linux, macOS and Windows, each on amd64 and arm64. They
contain FFmpeg, so nothing else has to be installed.

With [mise](https://mise.jdx.dev):

```sh
mise use github:jimeh/mediabox
```

By default, mise only takes releases that are at least a day old. To get a newer one,
name its version:

```sh
mise use github:jimeh/mediabox@<version>
```

Or download the archive for your system from the
[releases](https://github.com/jimeh/mediabox/releases/latest), and unpack it. This
shows that the workflow of this repository has built the archive:

```sh
gh attestation verify mediabox_<version>_linux_amd64.tar.gz --repo jimeh/mediabox
```

The programs for macOS are signed with a Developer ID, and Apple has notarized them. macOS
asks Apple about that when it starts the program for the first time, so the Mac should be
online then. You can also check it yourself:

```sh
codesign --verify --check-notarization -R=notarized mediabox
```

Version 0.3.0 is not signed, and macOS may refuse to start it if a browser has downloaded
it. `xattr -d com.apple.quarantine mediabox` allows it.

**`go install` does not give you a program that works.** The WebAssembly module and
the native program are built files that are not in Git, so Go cannot embed them.
`go install` and a plain `go build` succeed, but the program then says that these files
are missing, and only works with [`--program`](#use-another-native-program).
`mise run build:program` in a checkout builds a complete one.

## Commands and flags

```text
mediabox probe [flags] FILE
mediabox packets --json [flags] FILE
```

Flags can be before or after the file. After `--`, everything is a file name, also if it
begins with `-`.

| Flag | Commands | Meaning |
| --- | --- | --- |
| `--json` | both | Prints [JSON](#json) on the standard output. `packets` has no other form, so it needs this flag |
| `--tags` | `probe` | Also prints the text that people wrote into the file, such as titles. See [untrusted text](#untrusted-text) |
| `--limit NAME=VALUE` | both | Sets a [limit](#limits). Can be repeated |
| `--backend NAME` | both | `native` runs the native program, and `wazero` runs the module inside of `mediabox`, which is slower. `auto` is the default. It uses `wazero` if the native program does not work on this system, and says so |
| `--program PATH` | both | Runs [another native program](#use-another-native-program). Not with `wazero` |

`mediabox help`, `mediabox --help` and `mediabox <command> --help` describe the
commands. `mediabox --version` prints `mediabox <version>` in its first line. Below that
is the release that has the built files and the source of FFmpeg.

The summary of `probe` can change with every version. Scripts should use `--json`.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | There is a result |
| 1 | There is no result, or `packets` only has a part of it. Also if the standard output cannot be written |
| 2 | The arguments are wrong, or a limit is impossible |
| 129, 130, 143 | SIGHUP, SIGINT (Ctrl-C) or SIGTERM ended the run |

Errors are on the standard error, as `mediabox: <file>: <text>`.

A signal ends the run, and the program then removes its temporary files. A second
signal ends the program at once, and can leave a folder `mediabox-*` in the folder for
temporary files. With `wazero`, it can take some seconds until the first one has an
effect, because the start cannot be interrupted. A signal that comes while the result
is already being printed does not stop that, but a second one does.

## Limits

A run ends when it reaches a limit. The error then has the name of that limit as its
reason, and says how to raise it.

| Name | Value | What it covers | Default of `probe` | Default of `packets` |
| --- | --- | --- | --- | --- |
| `memory` | size | The memory of the module, at most 1 GiB | 256 MiB | 256 MiB |
| `bytes` | size | What is read from the file. Bytes that are read twice count twice | 64 MiB | 64 MiB and twice the size of the file |
| `requests` | number | How often the file is read | 1,000 | 1,000 and one for each 4 KiB of the file |
| `output` | size | What the module returns, before it becomes JSON | 8 MiB | 256 MiB |
| `work` | time | The time without waiting for the file | 30 seconds | 10 minutes |
| `time` | time | The whole time | 5 minutes | 1 hour |

A size is a whole number of bytes, or has `KiB`, `MiB` or `GiB` after it. A time has
units, such as `90s` or `1h30m`. Every value has to be above 0, and no limit can be
turned off.

```sh
mediabox probe --limit bytes=1GiB --limit time=10m film.mkv
```

A damaged file can also end with the reason `memory`. A higher limit does not help then.

### Memory of `packets`

`packets` reads the whole file and keeps the list in memory until the run ends. Each
packet counts as 48 bytes for `output`, so the default is enough for about 5.5 million
packets.

A list of 5 million packets needed about 1.1 GiB of memory in a test on Linux, took 7
seconds, and gave 560 MiB of JSON. The memory is that of `mediabox` itself, which
`--limit memory` does not cover. If you raise `output`, expect the memory to grow
with it.

## JSON

`--json` prints exactly one document if the exit code is 0 or 1, or that of a signal.
That is also so if the file could not be opened. With the exit code 2, there is none. A
document can only be missing or cut off if the standard output or the standard error
cannot be written, or if a second signal ended the program.

- **Every field is always there.** `null` means that something is not known or not
  there. A 0, an empty text or `false` never stands for "not known". Where that could
  be unclear, the tables below say what they mean.
- **Times** in fields that end in `_seconds` are numbers in seconds, with up to six
  digits after the point.
- **Sizes** in fields that end in `_bytes` are in bytes.
- **Fractions** are exact, as `{"num": 24000, "den": 1001}`.
- **Names** of formats, codecs, colours and the like are those of FFmpeg.

[What the facts mean](probing.md) describes how mediabox finds the facts, and which
can be wrong.

### How the format can change

`schema_version` is 1. New fields, and new values of a field such as `reason` or `kind`,
can come with every version and do not change it. So ignore what you do not know. The
number grows if a field is removed or renamed, or means something else.

### `probe --json`

| Field | Meaning | `null` |
| --- | --- | --- |
| `schema_version` | The version of this format | never |
| `error` | Why there is no result, see [`error`](#error) | There is a result |
| `facts` | The facts of the file, see [`facts`](#facts) | There is an error |
| `tags` | What people wrote into the file, see [`tags`](#tags) | There is an error, or no `--tags` |
| `report` | How the run went, see [`report`](#report) | No run started, such as for a file that cannot be opened |

### `packets --json`

| Field | Meaning | `null` |
| --- | --- | --- |
| `schema_version` | The version of this format | never |
| `error` | Why there is no result, or only a part, see [`error`](#error) | The whole file was read |
| `streams` | The streams that have packets in this list, in the order of `index` | There is no list |
| `packets` | The packets in the order of the file | There is no list |
| `report` | How the run went, see [`report`](#report) | No run started |

As in `probe`, only the first 256 streams count. The packets of any others are left out,
and that is no error. `report.warnings` says so once the run comes to such a packet, so
there is no warning if the other streams have none. It can also be one of the
`dropped_warnings`.

**`error` and `packets` can both be set.** If a limit ended the run, or if the file is damaged or
cut off, the list has the packets up to there, which can be none. Other errors give no list.

Each packet is on a line of its own, so tools that work with lines can read a long list. A
line ends with a comma, except for the last one.

A stream has these fields:

| Field | Meaning | `null` |
| --- | --- | --- |
| `index` | The number of the stream, from 0, as in `facts.streams` | never |
| `time_base` | The unit of the times of its packets, as a fraction of a second | never |

A packet has these fields. Its times are whole numbers in units of the `time_base` of its
stream, as the file counts. A packet with the `pts` 180000 in a stream with the
`time_base` 1/90000 is shown at 2 seconds.

| Field | Meaning | `null` |
| --- | --- | --- |
| `stream` | The number of the stream | never |
| `pts` | When the packet is shown or played | Not known |
| `dts` | When the packet has to be decoded | Not known |
| `duration` | How long it is shown or played | Not known |
| `position` | Where the packet is in the file, in bytes from the start | Not known |
| `size_bytes` | The size, after a compression by the container was undone | never |
| `flags` | Any of `key`, `corrupt`, `discard` and `disposable`, or an empty list | never |

`key` means that decoding can start here, and `corrupt` that FFmpeg knows that the packet
is damaged. A `discard` packet is decoded but not shown, and no other packet needs a
`disposable` one.

**These numbers can have up to 64 bits.** Tools that keep every number as a 64-bit float,
such as JavaScript, lose digits above 2^53.

### `error`

| Field | Meaning | `null` |
| --- | --- | --- |
| `reason` | One of the names below | never |
| `message` | A text for people. It can change with every version, so a script must not depend on it | never |
| `ffmpeg_code` | The negative error code of FFmpeg. The numbers of system errors are those of Linux | FFmpeg returned none |

| `reason` | Meaning |
| --- | --- |
| `open` | The file could not be opened, or is not a regular file |
| `storage` | The file could not be read, or became shorter |
| `invalid` | The file is damaged or not a media file |
| `no-stream` | The file has no film. Not used by this program |
| `unsupported` | FFmpeg, or this build of it, cannot read this kind of file |
| `failed` | FFmpeg returned any other error |
| `memory`, `bytes`, `requests`, `output`, `work`, `time` | The run reached this [limit](#limits) |
| `canceled` | A signal ended the run |
| `start` | The module or the native program did not start, or is missing |
| `crash` | The native program ended by itself |
| `trap` | The module was stopped by a fault of its own |
| `outside`, `protocol` | The module or the native program did something that is not allowed |
| `closed` | Not used by this program |

### `facts`

Facts have no text that a person wrote. Times are relative to the start of the file,
except for `facts.start_seconds`.

| Field | Meaning | `null` |
| --- | --- | --- |
| `format` | The container, such as `matroska,webm` | never |
| `start_seconds` | The first time in the file, as the file itself counts | Not known. The other times then count from zero |
| `duration_seconds` | How long the file plays | Not known |
| `duration_from` | Where the duration comes from: `container`, `index`, `tail` (the end of the file), or `estimate`, which is only a guess | Not known |
| `bit_rate` | Bits per second | Not known |
| `read_to_end` | `true` if every packet was looked at. `false` means that there can be more in the file than was seen | never |
| `streams` | The streams, so that the first has the `index` 0. At most 256 | never |
| `streams_left_out` | How many more streams were found than `streams` has, or 0. FFmpeg stops at 1000 in all, so 744 can mean that the file has even more | never |
| `chapters` | The chapters in the order of the file. At most 4096 | never |

If a file has more streams or chapters, `report.warnings` also says that some were left
out, unless that is one of the `dropped_warnings`. How many chapters are missing is not
known.

#### A stream

| Field | Meaning | `null` |
| --- | --- | --- |
| `index` | The number of the stream, from 0 | never |
| `kind` | `video`, `audio`, `subtitle`, `data`, `attachment`, or `unknown` for one that FFmpeg does not know. A cover is a `video` too | never |
| `codec` | The codec, such as `hevc` | Not known |
| `profile` | The profile of the codec, such as `Main 10` | Not known |
| `level` | The number that the codec uses, such as 41 for level 4.1 of H.264 | Not known |
| `language` | A code as the file has it, such as `eng` | There is none, or it is no code |
| `dispositions` | Names such as `default`, `forced` or `attached_pic`, or an empty list | never |
| `start_seconds` | When the stream starts. It can be negative | Not known |
| `end_seconds` | The end of what the stream shows or plays | Not known |
| `duration_seconds` | What the container says about this stream alone | Not known |
| `bit_rate` | Bits per second | Not known |
| `time_base` | The unit of the times of its packets, as a fraction of a second | Not known |
| `video` | See below | The `kind` is not `video` |
| `audio` | See below | The `kind` is not `audio` |

#### `video`

| Field | Meaning | `null` |
| --- | --- | --- |
| `width`, `height` | The size in pixels | Not known |
| `sample_aspect_ratio` | The shape of a pixel, as a fraction | Not known |
| `frame_rate` | Pictures per second, as a fraction | Not known |
| `pixel_format` | Such as `yuv420p10le` | Not known |
| `bit_depth` | Bits of each colour of a pixel | Not known |
| `field_order` | `progressive`, or for interlaced video `tt`, `bb`, `tb` or `bt`: the field that is stored first and the one that is shown first, top or bottom | Not known |
| `rotation` | By how many degrees a player has to turn the picture against the clock, from 0 to 359. 0 if the file does not ask for that | never |
| `color_range` | `tv` for limited or `pc` for full range | Not known |
| `color_primaries`, `color_transfer`, `color_matrix` | Such as `bt2020`, `smpte2084` and `bt2020nc` | Not known |
| `mastering_display` | The display on which the video was made, see below | The file does not describe it |
| `content_light` | How bright the pictures are, see below | The file does not describe it |
| `hdr10_plus` | `true` if metadata of HDR10+ was seen, `false` if not | never |
| `dolby_vision` | The configuration of Dolby Vision, see below | There is none |
| `key_frame_found` | `true` if a key frame was seen. `false` only means that the video has none if `read_to_end` is `true` | never |

`mastering_display`:

| Field | Meaning | `null` |
| --- | --- | --- |
| `red`, `green`, `blue`, `white` | Colours in the CIE 1931 diagram, with a fraction for each of `x` and `y` | never, but `x` and `y` are if they are not known |
| `min_luminance`, `max_luminance` | Candela per square metre, as a fraction | Not known |

`content_light`:

| Field | Meaning | `null` |
| --- | --- | --- |
| `max_cll` | The brightest pixel, in candela per square metre | Not known |
| `max_fall` | The largest average of a picture, in candela per square metre | Not known |

`dolby_vision`, in which nothing is ever `null`:

| Field | Meaning |
| --- | --- |
| `profile` | A number such as 5, 7 or 8 |
| `level` | Stands for the largest size and frame rate |
| `compatibility` | What other players can show: 0 nothing, 1 HDR10, 2 SDR, 4 HLG |
| `rpu`, `enhancement_layer`, `base_layer` | `true` if this part is there |

#### `audio`

| Field | Meaning | `null` |
| --- | --- | --- |
| `sample_rate` | Samples per second | Not known |
| `channels` | The number of channels | Not known |
| `channel_layout` | Which channels these are, such as `stereo` or `5.1(side)`. [Some have no name](probing.md#channel-layouts) | Not known, as for many WAV files |
| `bit_depth` | Bits of a sample before it was compressed | Not known, as for codecs that do not keep it |

#### A chapter

| Field | Meaning | `null` |
| --- | --- | --- |
| `start_seconds`, `end_seconds` | Where the chapter starts and ends. Its title is in `tags` | Not known |

### `tags`

| Field | Meaning |
| --- | --- |
| `file` | The tags of the whole file |
| `streams` | A list of tags for each of `facts.streams`, in the same order |
| `chapters` | A list of tags for each of `facts.chapters`, in the same order |

A list without tags is empty. A tag is `{"key": "title", "value": "Low Tide"}`. It is not
an object with the name as a field, because a name can come more than once.

### `report`

| Field | Meaning | `null` |
| --- | --- | --- |
| `versions.mediabox` | The version of this program. It begins with `development` if it is not from a release | never |
| `versions.ffmpeg` | The version of FFmpeg | never |
| `versions.module_sha256` | The checksum of the WebAssembly module | never |
| `versions.facts` | A number that grows when the same file can give other facts than before | never |
| `backend` | `native` or `wazero` | never |
| `read_bytes` | How much was asked for from the file. Bytes that were asked for twice count twice, and those of a read that failed count too | never |
| `requests` | How often the file was read | never |
| `output_bytes` | What counted for the limit `output` | never |
| `peak_memory_bytes` | The largest memory of the module | Not known, as after a run that was stopped |
| `work_seconds` | The time without waiting for the file | never |
| `total_seconds` | The whole time of the run, without the start of the program | never |
| `warnings` | The different warnings of FFmpeg, or an empty list | never |
| `dropped_warnings` | How many warnings are not in the list | never |

A warning has these fields:

| Field | Meaning | `null` |
| --- | --- | --- |
| `level` | `panic`, `fatal`, `error` or `warning` | never |
| `component` | The part of FFmpeg that wrote it | Not known |
| `message` | The text in the source code of FFmpeg, such as `Packet corrupt (stream = %d)`, without the values | never |
| `count` | How often it came | never |

## Untrusted text

Whoever made a file can have written anything into its tags. A tag could try to change
your terminal, or to look like something else.

- The output never has a control character except for line breaks, nor any other
  character that cannot be seen, such as those that change the direction of the text.
- **In the summary and in errors**, text with such characters is in quotes and has
  escapes such as `\x1b` for them. This also goes for file names. The summary cuts a
  tag after 200 characters.
- **In JSON**, they are escapes such as `\u001b`, so the text keeps its meaning. A program
  that reads the JSON gets the original characters back, and `jq -r` prints them as
  they are. Do not send that to a terminal, and treat the text as untrusted wherever you
  use it.

Only `tags` has such text. `facts` and `report` have none, within what
[the design](design.md#the-boundary) can promise for a file that takes over the module.
With [`--program`](#use-another-native-program), `report.warnings` can have some too.

## Use another native program

`--program` runs another native program instead of the one inside of `mediabox`, for
example one with a changed FFmpeg. [Build and delivery](build.md#use-a-changed-ffmpeg)
describes how to build one.

```sh
mediabox probe --program ./my-mediabox-native film.mkv
```

This is the path of a file, which is not looked up in `PATH`. mediabox trusts this
program, so only name one that you trust too.

mediabox cannot compare the texts of that program's warnings with its own module. If a
file takes over the module in that program, `report.warnings` can have text from the
file. It still only has printable ASCII characters.
