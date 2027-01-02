# Player for tests

This plays local files in a browser, from segments that `WriteHeader` and `WriteSegment` make. It is a
tool to test these two by hand. It is not a part of the package or of the program `mediabox`, has no
promise of any kind, and is not made for the internet.

```sh
mise run build                           # the built files, once. Needs Docker
mise run test:media                      # makes the test files, once. Needs Docker
mise run player .build/media/long .build/media/segments
mise run player film.mkv                 # or any other files and folders
mise run player -listen 192.168.1.5:8080 film.mkv
```

Then open http://localhost:8080/. The last one lets another device in your network play the films, such as
an iPhone. **Everybody who reaches that address can then watch them.**

| Flag | Meaning |
| --- | --- |
| `-listen` | The address, `localhost:8080` by default |
| `-length` | The shortest time of a segment, `6s` by default |
| `-files` | The folder with the built files, `internal/embedded/files` by default |

The page lists all files. The tool makes the list of key frames and the header when a film is chosen, and
each segment when the browser asks for it. For each, it prints how much was read, how long that took, and
what is missing. On the page you can choose another sound, and play a film from two seconds before any
segment, to see and hear the joint.

**Play the file itself** gives the browser the original file instead of segments. If it does the same with
that, such as a click when you jump, the segments are not the reason. Few browsers play Matroska.

## Look for clicks

**Test all films** plays about a second around the first joints of each film, and records the sound that
the browser makes. Each sample of a sound follows from those before it, and where one does not, there is a
click. A hole of 1 ms in a tone is enough. The page lists the joints with a click, the films that do not
play, and what the browser says about it. **Copy the results** puts that into the clipboard.

It also reads the segments, and lists the joints where the sound does not end exactly when that of the next
segment starts. That works in every browser, and finds what can become a click.

- Each browser treats small gaps in its own way, so test in each. Safari made a click of 1 ms where
  Chromium did not.
- Keep the page visible, and the computer not too busy. A click only counts if it is there twice.
- A film can have clicks of its own. The long test files repeat one minute, so their tone jumps after each
  one, which is joint 6, 12 and so on.
- **Safari does not give the sound of such a film to the page**, so there is nothing to listen to. The page
  says so, and only the gaps in the segments are checked. You hear the test there, and can listen yourself.
- That each packet of sound lasts until the next one starts is also a part of `mise run test:media`, which
  needs no browser.

## What a browser plays

Nothing is converted, so the browser has to know the codecs, also in MP4. Most play H.264 with AAC, MP3,
FLAC or Opus, and AV1. Chromium does not play Vorbis or MP3 in MP4, and not AC-3 or DTS. After a jump,
it stops with an error in H.264 with [open groups of pictures](../../docs/segments.md#key-frames-that-later-pictures-jump-over). HEVC and Dolby Vision
depend on the device, and Safari on Apple devices plays the most of them. Choose the sound `none` if only
the sound is the problem.

## The library

Browsers other than Safari need [hls.js](https://github.com/video-dev/hls.js), which is under the
Apache License 2.0. It is not in this repository. The page loads version 1.7.5 from
[jsDelivr](https://www.jsdelivr.com/), and the browser compares it with the checksum in `page.html`. So
it needs the internet, and jsDelivr sees the address of your network, but nothing of the film.
