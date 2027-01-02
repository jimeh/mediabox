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

The page lists all files. The tool makes the list of key frames and the headers when a film is chosen, and
each segment when the browser asks for it. For each, it prints how much was read, how long that took, and
what is missing. You can play a film from two seconds before any segment, to see and hear the joint.

## Choose how it plays

| Play | What the browser gets |
| --- | --- |
| A playlist for each sound | The picture and [each sound in segments of their own](../../docs/segments.md#a-playlist-for-each-sound). Another sound does not load the film again |
| Picture and sound in one file | Segments with the picture and one sound. Another sound loads the film again and goes on at the same place |
| The file itself | The original file. If it does the same with that, such as a click when you jump, the segments are not the reason. Few browsers play Matroska |

**Player** has hls.js and the one of the browser for HLS, as far as the browser has them. Safari and Chromium
have both, and Firefox only has hls.js. The own player of Chromium gives the page no list of the sounds, so
there another sound loads the film again.

**Sound** shows what plays, also after a change in the menu of the player. A sound is left out, and named in the
messages, if MP4 cannot have it. With a playlist for each sound, that is also so if the player does not know its
codec, because it could refuse the whole film then. A codec [without a name](../../docs/segments.md#codec-strings),
such as Vorbis, is tried. If that fails, choose the sound `none`.

The playlist marks the segments in front of a sound and behind it with `EXT-X-GAP`, if the file says where that is.
Matroska often does not. The browser then gets an empty answer. What players do if sound is missing
[is different in each](../../docs/segments.md#when-sound-is-missing), and some stop.

## Look for clicks

**Test all films** plays about a second around the first joints of each film, and records the sound that
the browser makes. Each sample of a sound follows from those before it, and where one does not, there is a
click. A hole of 1 ms in a tone is enough. The page lists the joints with a click, the films that do not
play, and what the browser says about it. **Copy the results** puts that into the clipboard.

The test plays as the menus say, and each result names that. **Test this film** takes the chosen sound, and
**Test all films** the first one of each.

It also reads the segments with the sound, and lists the joints where the sound does not end exactly when that
of the next segment starts. That works in every browser, and finds what can become a click.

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

One of the two players is [hls.js](https://github.com/video-dev/hls.js), which is under the
Apache License 2.0. It is not in this repository. The page loads version 1.7.5 from
[jsDelivr](https://www.jsdelivr.com/), and the browser compares it with the checksum in `page.html`. So
it needs the internet, and jsDelivr sees the address of your network, but nothing of the film.
