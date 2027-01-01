# Player for tests

This plays one local file in a browser, from segments that `WriteHeader` and `WriteSegment` make. It
is a tool to test these two by hand. It is not a part of the package or of the program `mediabox`, has
no promise of any kind, and is not made for the internet.

```sh
mise run build                           # the built files, once. Needs Docker
mise run player film.mkv                 # then open http://localhost:8080/
mise run player -sound 2 film.mkv        # with another sound
mise run player -listen 192.168.1.5:8080 film.mkv
```

The last one lets another device in your network play it, such as an iPhone. **Everybody who reaches
that address can then watch the film.**

| Flag | Meaning |
| --- | --- |
| `-listen` | The address, `localhost:8080` by default |
| `-length` | The shortest time of a segment, `6s` by default |
| `-sound` | The number of the stream with the sound, or `none`. The first sound by default |
| `-files` | The folder with the built files, `internal/embedded/files` by default |

The tool makes the list of key frames and the header when it starts, and each segment when the browser
asks for it. For each, it prints how much was read, how long that took, and what is missing. On the page
you can play a film from two seconds before any segment, to see and hear the joint.

## What a browser plays

Nothing is converted, so the browser has to know the codecs, also in MP4. Most play H.264 with AAC, MP3,
FLAC or Opus, and AV1. Chromium does not play Vorbis or MP3 in MP4, and not AC-3 or DTS. After a jump,
it stops with an error in H.264 with [open groups of pictures](../../docs/segments.md#key-frames-that-later-pictures-jump-over). HEVC and Dolby Vision
depend on the device, and Safari on Apple devices plays the most of them. Start the tool with `-sound none`
if only the sound is the problem.

## The library

Browsers other than Safari need [hls.js](https://github.com/video-dev/hls.js), which is under the
Apache License 2.0. It is not in this repository. The page loads version 1.7.5 from
[jsDelivr](https://www.jsdelivr.com/), and the browser compares it with the checksum in `page.html`. So
it needs the internet, and jsDelivr sees the address of your network, but nothing of the film.
