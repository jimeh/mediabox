"""make.py <folder for the files> <folder with the downloads> [--missing] [name or group...]: makes the test files. Start it with make.sh."""

import os
import random
import struct
import subprocess
import sys
import zlib
from functools import partial
from itertools import pairwise
from pathlib import Path

from containers import *

OUT, DOWNLOADS = sys.argv[1], sys.argv[2]
RATE = "24000/1001"
GROUPS = {"files": {}, "long": {}, "hostile": {}, "keys": {}, "segments": {}}
RECIPES = GROUPS["files"]


def recipe(f):
    RECIPES[f.__name__.replace("_", "-")] = f
    return f


def group(name):
    def add(f):
        GROUPS[name][f.__name__.replace("_", "-")] = f
        return f

    return add


def run(*a, **k):
    return subprocess.run([str(x) for x in a], check=True, capture_output=True, **k).stdout


def ff(*a):
    """Makes the same file on every computer. By default, encoders give other bytes with other instructions of
    the processor or another number of threads, and the order of packets depends on which encoder is faster if one
    stream ends early."""
    same = ["-threads", 2, "-max_interleave_delta", 0, "-flags", "+bitexact", "-fflags", "+bitexact"]
    if "libx264" in a:
        same += ["-x264opts", "asm=0"]
    run("ffmpeg", "-v", "error", "-nostdin", "-y", "-cpuflags", 0, "-fflags", "+bitexact", *a[:-1], *same, a[-1])
    return a[-1]


def probe(path, entries, *more):
    """What ffprobe says, as a list with the values of each line."""
    return [
        l.split(",")
        for l in run("ffprobe", "-v", "error", "-show_entries", entries, "-of", "csv=p=0", *more, path).decode().split()
    ]


def out(name):
    return os.path.join(OUT, name)


def tmp(name):
    return os.path.join("/tmp", name)


# --- What the files are made of ---


def picture(seconds, size="640x360", rate=RATE):
    """No two pictures are the same."""
    return ["-f", "lavfi", "-t", seconds, "-i", f"testsrc2=s={size}:r={rate}"]


def sound(seconds, channels=2, rate=48000, lowest=110):
    """A deep tone that rises slowly, in each channel another one, so that no two packets are the same. The
    fourth one stays below 120 Hz, because that is all that this channel can have."""
    layout = {1: "mono", 2: "stereo", 6: "5.1"}[channels]
    tones = "|".join(
        f"0.3*sin(2*PI*({50 if c == 3 else lowest + 40 * c}+{0.5 if c == 3 else 3}*t)*t)" for c in range(channels)
    )
    return ["-f", "lavfi", "-t", seconds, "-i", f"aevalsrc='{tones}':s={rate}:c={layout}"]


X264 = ["-c:v", "libx264", "-preset", "veryfast", "-g", 48, "-bf", 2]
LARGE_VIDEO = [*X264, "-sc_threshold", 0, "-b:v", "800k"]


def x265(params, keyint=48):
    return [
        "-c:v",
        "libx265",
        "-preset",
        "ultrafast",
        "-pix_fmt",
        "yuv420p10le",
        "-x265-params",
        f"log-level=none:pools=2:frame-threads=1:keyint={keyint}:{params}",
    ]


# --- Faults ---


@recipe
def truehd_packet_without_time():
    ff(*picture(20), *sound(20, 6), *X264, "-c:a", "truehd", "-strict", -2, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    units = m.of(2)
    for second in range(1, 20):  # two units in one block: only the first one gets the time
        i = next(i for i, b in enumerate(units) if b.time >= second * 1000 + 500 and not b.key)
        units[i].frames[0] += units[i + 1].frames[0]
        m.blocks.remove(units[i + 1])
    m.write(out("truehd-packet-without-time.mkv"))
    times = probe(
        out("truehd-packet-without-time.mkv"), "packet=pts_time", "-select_streams", "a", "-fflags", "+genpts"
    )
    assert sum(t[0] == "N/A" for t in times) == 19, times[:50]


@recipe
def hevc_sets_only_in_pictures():
    ff(*picture(20), *sound(20), *x265("repeat-headers=1:bframes=3"), "-c:a", "aac", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    v = m.track(1)
    v[:] = replaced(v, CODEC_PRIVATE, private(v)[:22] + b"\0")
    m.write(out("hevc-sets-only-in-pictures.mkv"))


@recipe
def h264_444_old_x264():
    old_x264("h264-444-old-x264.mkv", 20, 48)


def old_x264(name, seconds, keyint):
    run("ffmpeg", "-v", "error", "-y", *picture(seconds), "-pix_fmt", "yuv444p", "-strict", -1, tmp("t.y4m"))
    run(
        "x264-148",
        "--quiet",
        "--threads",
        2,
        "--preset",
        "veryfast",
        "--keyint",
        keyint,
        "--output-csp",
        "i444",
        "-o",
        tmp("t.mkv"),
        tmp("t.y4m"),
    )
    assert b"x264 - core 148" in Path(tmp("t.mkv")).read_bytes()
    ff("-i", tmp("t.mkv"), *sound(seconds), "-c:v", "copy", "-c:a", "aac", out(name))


@recipe
def hevc_reordered_pictures():
    ff(
        *picture(30),
        *x265("bframes=8:b-adapt=0:b-pyramid=1:open-gop=1:rc-lookahead=40", 240),
        out("hevc-reordered-pictures.mkv"),
    )


@recipe
def hlg_only_in_pictures():
    ff(
        *picture(4),
        *x265("repeat-headers=1:colorprim=bt2020:transfer=bt2020-10:colormatrix=bt2020nc:atc-sei=18"),
        out("hlg-only-in-pictures.mkv"),
    )


def escaped(unit):
    """Two zeros and a small byte would look like the start of a unit, so a 3 goes between them."""
    done = bytearray()
    for b in unit:
        if b < 4 and done[-2:] == b"\0\0":
            done.append(3)
        done.append(b)
    return bytes(done)


HDR10 = "repeat-headers=1:hdr10=1:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc:master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):max-cll=1000,400"


@recipe
def hdr10_details_only_in_pictures():
    ff(*picture(4), *x265(HDR10), tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.tracks = without(m.tracks, MASTERING, MAX_CLL, MAX_FALL)
    # HDR10+: a target of 400 cd/m2 for one window, whose brightest and average colours follow, and no curve.
    fields = [
        (1, 2),
        (400, 27),
        (0, 1),
        (50000, 17),
        (50000, 17),
        (50000, 17),
        (9000, 17),
        (0, 4),
        (100, 10),
        (0, 1),
        (0, 1),
        (0, 1),
    ]
    bits = "".join(f"{v:0{n}b}" for v, n in fields)
    body = b"\xb5\0\x3c\0\1\4\1" + int(bits.ljust(-(-len(bits) // 8) * 8, "0"), 2).to_bytes(-(-len(bits) // 8), "big")
    message = escaped(b"\x4e\1\4" + bytes([len(body)]) + body + b"\x80")
    for b in m.blocks:
        b.frames = [len(message).to_bytes(4, "big") + message + b.frames[0]]
    m.write(out("hdr10-details-only-in-pictures.mkv"))


@recipe
def frame_rate_not_stated():
    ff(*picture(20), *sound(20), *x265("bframes=3"), "-c:a", "aac", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.tracks = without(m.tracks, DEFAULT_DURATION)
    m.write(out("frame-rate-not-stated.mkv"))


@recipe
def pictures_not_evenly_spaced():
    drop = r"select=not(eq(mod(n\,7)\,3))*not(between(mod(n\,40)\,18\,23))*not(eq(mod(n\,11)\,5))"
    x = [
        "-c:v",
        "libx264",
        "-preset",
        "veryfast",
        "-bf",
        3,
        "-b_strategy",
        0,
        "-x264-params",
        "b-pyramid=normal",
        "-g",
        60,
    ]
    ff(
        *picture(40, rate=25),
        *sound(40),
        "-vf",
        drop,
        "-fps_mode",
        "vfr",
        *x,
        "-c:a",
        "aac",
        out("pictures-not-evenly-spaced.mkv"),
    )


@recipe
def large_segment():
    big = [
        "-c:v",
        "libx264",
        "-preset",
        "ultrafast",
        "-bf",
        2,
        "-g",
        360,
        "-b:v",
        "125M",
        "-maxrate",
        "125M",
        "-bufsize",
        "125M",
        "-x264-params",
        "nal-hrd=cbr",
    ]
    ff(*picture(15), *sound(15), *big, "-c:a", "aac", out("large-segment.mkv"))


def moved(name, *seconds, length=30):
    """Stores each sound so much later than its picture. The times stay right."""
    sounds = [x for i in range(len(seconds)) for x in sound(length, lowest=110 + 300 * i)]
    maps = [x for i in range(len(seconds) + 1) for x in ("-map", i)]
    ff(*picture(length), *sounds, *maps, *X264, "-c:a", "ac3", tmp("t.mkv"))
    store_apart(tmp("t.mkv"), name, *seconds)


def store_apart(path, name, *seconds):
    m = Matroska(path)
    pictures, latest = m.of(1), 0
    for b in pictures:  # they stay in their order, which is not that of their times
        b.place = latest = max(latest, b.time)
    for i, later in enumerate(seconds):
        for b in m.of(2 + i):
            b.place = b.time + (later(b.time) if callable(later) else later * 1000)
    m.blocks.sort(key=lambda b: b.place)
    m.write(out(name))


@recipe
def sound_stored_early():
    moved("sound-stored-early.mkv", -0.9)


@recipe
def sound_stored_late():
    moved("sound-stored-late.mkv", 0.9)


@recipe
def sound_stored_very_late():
    moved("sound-stored-very-late.mkv", 5)


@recipe
def sound_goes_on():
    ff(*picture(12), *sound(60), *X264, "-c:a", "ac3", out("sound-goes-on.mkv"))


@recipe
def small_gap_in_sound():
    ff(*picture(20), *sound(20), *X264, "-c:a", "ac3", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    for b in m.of(2):
        b.time += 15 if b.time > 10500 else 0
    m.write(out("small-gap-in-sound.mkv"))


@recipe
def dts_several_packets_in_a_block():
    ff(*picture(20), *sound(20, 6), *X264, "-c:a", "dca", "-strict", -2, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    units = m.of(2)
    for i in range(0, len(units) - 7, 8):
        for u in units[i + 1 : i + 8]:
            units[i].frames += u.frames
            m.blocks.remove(u)
    m.write(out("dts-several-packets-in-a-block.mkv"))


def dts_frames(d):
    """Each frame of a DTS-HD stream, as its lossy core and the rest, which makes it lossless."""
    o = d.index(b"\x7f\xfe\x80\x01")
    while d[o : o + 4] == b"\x7f\xfe\x80\x01":
        core = (int.from_bytes(d[o + 4 : o + 8], "big") >> 4 & 0x3FFF) + 1
        rest = o + (core + 3 & ~3)
        assert d[rest : rest + 4] == b"\x64\x58\x20\x25", "a frame without a second part"
        bits = int.from_bytes(d[rest + 4 : rest + 12], "big")
        header, size = (12, 20) if bits >> 53 & 1 else (8, 16)
        end = rest + (bits >> (64 - 11 - header - size) & (1 << size) - 1) + 1
        yield d[o:rest], d[rest:end]
        o = end


@recipe
def dtshd_changes_its_form():
    # No free encoder makes DTS-HD. But the second part of a frame only stores what the decoder adds to the core. That of
    # silence adds nothing, so with a core of our own it makes a lossless stream with our sound.
    ff("-i", os.path.join(DOWNLOADS, "sample_dts_hd_ma.mp4"), "-c", "copy", "-f", "dts", tmp("s.dts"))
    silence = [rest for _, rest in dts_frames(Path(tmp("s.dts")).read_bytes())]
    ff(*picture(20), *sound(20, 6), *X264, "-c:a", "dca", "-b:a", 1509000, "-strict", -2, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    for i, b in enumerate(m.of(2)):  # the first 0.5 s of every 2 s have only the lossy core
        core = b.frames[0] + bytes(-len(b.frames[0]) % 4)
        b.frames = [core if i * 512 % 96000 < 24000 else core + silence[i % len(silence)]]
    m.write(out("dtshd-changes-its-form.mkv"))
    forms = probe(out("dtshd-changes-its-form.mkv"), "frame=sample_fmt,channels", "-select_streams", "a")
    assert {tuple(f[:2]) for f in forms} == {("fltp", "6"), ("s32p", "8")}, forms[:9]


@recipe
def flac_times_off():
    ff(*picture(40), *sound(40), *X264, "-c:a", "flac", "-frame_size", 4096, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    for i, b in enumerate(m.of(2)):  # up to 1 ms early for 7 seconds, and then up to 1 ms late for 7 seconds
        exact = i * 4096 / 48
        b.time = int(exact - 0.9) + 1 if exact // 7000 % 2 else int(exact + 0.9)
    m.write(out("flac-times-off.mkv"))
    ends = [
        float(t) + float(d)
        for t, d in probe(out("flac-times-off.mkv"), "packet=pts_time,duration_time", "-select_streams", "a")
    ]
    assert 39.99 < ends[-1] < 40.01, f"the sound ends at {ends[-1]}"


@recipe
def sound_in_bursts():
    bursts = "aevalsrc='0.5*sgn(sin(2*PI*440*t))*lt(mod(t,0.043),0.02)|0.35*sgn(sin(2*PI*440*t+1))*lt(mod(t,0.043),0.02)':s=48000:c=stereo"
    ff(*picture(20), "-f", "lavfi", "-t", 20, "-i", bursts, *X264, "-c:a", "flac", out("sound-in-bursts.mkv"))


@recipe
def sound_with_breaks():
    tone = (
        "'" + "|".join(f"0.9*sin(2*PI*997*mod(n,3584)/48000+{p})" for p in (0.7, 2)) + "'"
    )  # it starts again every 75 ms
    ff(
        *picture(20),
        "-f",
        "lavfi",
        "-t",
        20,
        "-i",
        f"aevalsrc={tone}:s=48000:c=stereo",
        *X264,
        "-c:a",
        "flac",
        out("sound-with-breaks.mkv"),
    )


@recipe
def zlib_tracks():
    Path(tmp("s.srt")).write_text(
        "".join(f"{i + 1}\n00:00:{i:02},000 --> 00:00:{i:02},900\nLine {i}\n\n" for i in range(20))
    )
    ff(*picture(20), *sound(20), "-i", tmp("s.srt"), *X264, "-c:a", "ac3", "-c:s", "subrip", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    for n in (2, 3):
        m.track(n).append(
            (0x6D80, [(0x6240, [(0x5031, b"\0"), (0x5032, b"\1"), (0x5033, b"\0"), (0x5034, [(0x4254, b"\0")])])])
        )
        for b in m.of(n):
            b.frames = [zlib.compress(f) for f in b.frames]
    m.write(out("zlib-tracks.mkv"))


@recipe
def chapter_listed_late():
    ff(*picture(20), *X264, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    atom = lambda i, s: (
        0xB6,
        [
            (0x73C4, bytes([i])),
            (0x91, (s * 10**9).to_bytes(8, "big")),
            (0x80, [(0x85, b"At %d s" % s), (0x437C, b"eng")]),
        ],
    )
    m.chapters = [(0x45B9, [atom(1, 0), atom(2, 10), atom(3, 5), atom(4, 15)])]
    m.write(out("chapter-listed-late.mkv"))


@recipe
def light_level_too_high():
    ff(*picture(4), *x265(HDR10), tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.tracks = without(m.tracks, MAX_CLL, MAX_FALL)
    colour = dict(dict(m.track(1))[VIDEO])[COLOUR]
    colour += [(MAX_CLL, (2**31 + 5).to_bytes(8, "big")), (MAX_FALL, (400).to_bytes(8, "big"))]
    m.write(out("light-level-too-high.mkv"))


# --- Discs and broadcasts ---

VIDEO_PID, SOUND_PID = 0x1011, 0x1100  # of the muxer's Blu-ray mode


@recipe
def m2ts_equal_decoding_times():
    ff(*picture(30), *sound(30), *X264, "-c:a", "ac3", "-f", "mpegts", "-mpegts_m2ts_mode", 1, tmp("t.m2ts"))
    t = TransportStream(tmp("t.m2ts"))
    before = None
    for i, (p, pts, dts) in enumerate(t.starts(VIDEO_PID)):
        if i and i % 144 == 0:  # every third key frame, as where two clips of a disc were joined
            t.set_times(p, pts, before)
        before = dts
    t.write(out("m2ts-equal-decoding-times.m2ts"))


@recipe
def m2ts_sound_starts_late():
    big = [
        "-c:v",
        "libx264",
        "-preset",
        "ultrafast",
        "-g",
        48,
        "-b:v",
        "8M",
        "-maxrate",
        "8M",
        "-bufsize",
        "8M",
        "-x264-params",
        "nal-hrd=cbr",
    ]
    late = ["-map", "0", "-map", "1", "-map", "2", "-c:a:0", "ac3", "-c:a:1", "dca", "-strict", -2]
    ff(
        *picture(20),
        *sound(20),
        "-itsoffset",
        10,
        *sound(10, 6),
        *late,
        *big,
        "-f",
        "mpegts",
        "-mpegts_m2ts_mode",
        1,
        out("m2ts-sound-starts-late.m2ts"),
    )


@recipe
def ts_two_programmes():
    maps = [
        "-map",
        0,
        "-map",
        1,
        "-map",
        2,
        "-map",
        3,
        "-program",
        "title=One:program_num=1:st=0:st=1",
        "-program",
        "title=Two:program_num=2:st=2:st=3",
    ]
    ff(
        *picture(20),
        *sound(20),
        *picture(20, "480x270", 25),
        *sound(20, lowest=300),
        *maps,
        *X264,
        "-c:a",
        "mp2",
        "-f",
        "mpegts",
        tmp("t.ts"),
    )
    t = TransportStream(tmp("t.ts"))
    hour = 3600 * 90000
    for pid in (0x102, 0x103):  # the second one has a clock of its own
        for p, pts, dts in list(t.starts(pid)):
            t.set_times(p, pts + hour, dts + hour)
        t.move_clock(pid, hour)
    t.write(out("ts-two-programmes.ts"))


@recipe
def ts_encrypted():
    ff(*picture(20), *sound(20), *X264, "-c:a", "mp2", "-f", "mpegts", tmp("t.ts"))
    t = TransportStream(tmp("t.ts"))
    noise = random.Random(1)
    for p in t.packets:
        o = t.payload(p)
        if t.pid(p) in (0x100, 0x101) and o < 188:
            p[3] |= 0x80
            p[o:] = noise.randbytes(188 - o)
    t.write(out("ts-encrypted.ts"))


def dvd(seconds, name, start=0):
    video = ["-c:v", "mpeg2video", "-b:v", "3M", "-g", 15, "-bf", 2, "-output_ts_offset", start]
    ff(*picture(seconds, "720x480", "30000/1001"), *sound(seconds), *video, "-c:a", "ac3", "-f", "vob", tmp(name))
    return Path(tmp(name)).read_bytes()


@recipe
def vob_clock_restarts():
    Path(out("vob-clock-restarts.vob")).write_bytes(dvd(8, "a.vob") + dvd(16, "b.vob"))


@recipe
def vob_few_times():
    d = bytearray(dvd(30, "a.vob"))
    o, n = 0, 0
    while (o := d.find(b"\0\0\1\xe0", o + 1)) > 0:  # as on a DVD, only key frames have times
        size, end = d[o + 8], o + 6 + int.from_bytes(d[o + 4 : o + 6], "big")
        if d[o + 7] & 0xC0 and b"\0\0\1\xb3" not in d[o:end]:
            d[o + 7] &= 0x3F
            d[o + 9 : o + 9 + size] = b"\xff" * size
            n += 1
    # Of 899 pictures, every 15th one is a key frame, but in the order of decoding the second one comes after 13.
    assert n > 700 and d.count(b"\0\0\1\xb3") == 1 + 60
    Path(out("vob-few-times.vob")).write_bytes(d)
    times = [
        t[0] for t in probe(out("vob-few-times.vob"), "packet=pts_time", "-select_streams", "a", "-fflags", "+genpts")
    ]
    assert any(a == b for a, b in pairwise(times)), "no two packets of sound have the same time"


@recipe
def vob_clock_jumps():
    Path(out("vob-clock-jumps.vob")).write_bytes(dvd(14, "a.vob") + dvd(16, "b.vob", 100))


# --- Old files ---


@recipe
def mp4_hidden_start():
    ff(*picture(30), *sound(30), *X264, "-c:a", "aac", tmp("t.mp4"))
    ff("-ss", 3.5, "-i", tmp("t.mp4"), "-c", "copy", out("mp4-hidden-start.mp4"))


@recipe
def mp4_turned():
    ff(*picture(4, "320x180"), *sound(4), *X264, "-c:a", "aac", tmp("t.mp4"))
    fragments = ["-metadata:s:a", "language=deu", "-movflags", "frag_keyframe+" + FRAGMENTS + "+skip_trailer"]
    ff("-display_rotation", 90, "-i", tmp("t.mp4"), "-c", "copy", *fragments, out("mp4-turned.mp4"))


@recipe
def mp4_sound_stored_far_away():
    ff(
        *picture(30),
        *sound(30),
        *X264,
        "-c:a",
        "ac3",
        "-chunk_duration",
        2000000000,
        out("mp4-sound-stored-far-away.mp4"),
    )
    places = {
        s: [
            (int(at), float(t))
            for t, at, *_ in probe(out("mp4-sound-stored-far-away.mp4"), "packet=pts_time,pos", "-select_streams", s)
        ]
        for s in "va"
    }
    away = max(abs(t - max(u for p, u in places["v"] if p < at)) for at, t in places["a"] if at > places["v"][0][0])
    assert away > 1.5, f"the sound is at most {away} s from the picture that is stored next to it"


OLD_VIDEO = ["-c:v", "mpeg4", "-vtag", "XVID", "-q:v", 4, "-g", 48, "-bf", 2]


def noted(name, notes, *more):
    """Notes of the encoder in every key frame. Decoders choose their corrections for faulty encoders by them."""
    ff(*picture(30), *sound(30), *OLD_VIDEO, *more, "-c:a", "ac3", tmp(name))
    a = Avi(tmp(name))
    pictures = [c for c, key in zip(a.chunks, a.keys) if c[0] == b"00dc"]
    for c in pictures:
        at = c[1].index(PICTURE)
        if at:  # the headers come before it
            c[1] = c[1][:at] + b"".join(b"\0\0\1\xb2" + n for n in notes) + c[1][at:]
    return a, pictures


PICTURE = b"\0\0\1\xb6"


@recipe
def avi_xvid():
    noted("t.avi", [b"XviD0046"])[0].write(out("avi-xvid.avi"))


@recipe
def avi_xvid_packed():
    a, pictures = noted("t.avi", [b"DivX503b1393p", b"XviD0046"], "-bf", 1)
    kind = lambda d: d[d.index(PICTURE) + 4] >> 6  # 0, 1 and 2 are I, P and B
    empty = PICTURE + (0b01_0_1 << 20 | 1 << 4).to_bytes(3, "big")
    for one, two in pairwise(pictures):
        if kind(two[1]) == 2 and kind(one[1]) != 2:  # both pictures in one chunk, and then an empty one
            one[1], two[1] = one[1] + two[1], empty
    a.write(out("avi-xvid-packed.avi"))


OGM_VIDEO = b"\1video\0\0\0XVID" + struct.pack("<IqqIIHxxII", 56, 417083, 1, 1, 1 << 16, 16, 640, 360)
OGM_AC3 = b"\1audio\0\0\0" + b"2000" + struct.pack("<IqqIIHxxHHI", 52, 10**7, 48000, 1, 1 << 16, 16, 2, 1, 24000)
OGM_COMMENT = b"\3vorbis" + struct.pack("<II", 0, 0) + b"\1"


def ogm(name, heads, sound):
    """Pages with one or several pictures. The number of a page is that of its last picture. They are counted from 0 in
    the order of the file, which is that of decoding. The header has the number 0 too."""
    _, pictures = noted("v.avi", [b"XviD0046"])
    og = Ogg()
    og.page(1, 0, [OGM_VIDEO], 2)
    og.out += heads
    og.page(1, 0, [OGM_COMMENT])
    pages, i = [], 0
    while i < len(
        pictures
    ):  # 7 pictures on the first page, then two on each for 2 seconds, and one on each for 2 seconds
        n = 7 if not i else 1 if i // 48 % 2 else 2
        packets = [(b"\x08" if PICTURE in c[1][4:] else b"\0") + c[1] for c in pictures[i : i + n]]
        pages.append((i / 23.976, og.page_of(1, i + len(packets) - 1, packets)))
        i += n
    Path(out(name)).write_bytes(og.out + b"".join(p for _, p in sorted(pages + sound)))


@recipe
def ogm_ac3():
    ff(*sound(30), "-c:a", "ac3", tmp("a.mka"))
    og = Ogg()
    og.page(2, 0, [OGM_AC3], 2)
    og.page(2, 0, [OGM_COMMENT])
    units = [u.frames[0] for u in Matroska(tmp("a.mka")).of(1)]
    packets, pages, end = [], [], 0
    while units:  # packets of 2, 1 and 1 frames in turn, each with its length in samples
        n = min(len(units), 1 if len(packets) % 3 else 2)
        packets.append((n * 1536, b"\x88" + struct.pack("<H", n * 1536) + b"".join(units[:n])))
        del units[:n]
    for i in range(0, len(packets), 4):  # the number of a page says where its last packet ends
        start, end = end, end + sum(n for n, _ in packets[i : i + 4])
        pages.append((start / 48000, og.page_of(2, end, [p for _, p in packets[i : i + 4]])))
    ogm("ogm-ac3.ogm", og.out, pages)


@recipe
def ogm_vorbis():
    clicks = "aevalsrc='0.2*sin(2*PI*(110+3*t)*t)+0.7*sin(2*PI*3000*t)*lt(mod(t,0.37),0.002)|0.2*sin(2*PI*(170+3*t)*t)':s=48000:c=stereo"
    ff("-f", "lavfi", "-t", 30, "-i", clicks, "-c:a", "libvorbis", "-serial_offset", 5, tmp("a.ogg"))
    pages = [b"OggS" + p for p in Path(tmp("a.ogg")).read_bytes().split(b"OggS")[1:]]
    at = [struct.unpack("<q", p[6:14])[0] / 48000 for p in pages]
    n = next(i for i, t in enumerate(at) if t > 0)
    ogm("ogm-vorbis.ogm", b"".join(pages[:n]), [(b, p) for b, p in zip([0] + at[n:], pages[n:])])


# --- Indexes ---


def key_every_2s(name, seconds=60, *more):
    """A key frame every 48 pictures, and nowhere else."""
    ff(*picture(seconds, "320x180"), *sound(seconds), *X264, "-sc_threshold", 0, "-c:a", "ac3", *more, tmp(name))
    return tmp(name)


def matroska_with_cues(name, cues, **more):
    m = Matroska(key_every_2s("t.mkv"))
    assert sum(b.key for b in m.of(1)) == 30
    m.write(out(name), cues=cues, **more)


@recipe
def index_stops_early():
    matroska_with_cues("index-stops-early.mkv", lambda rows: rows[:15])


@recipe
def index_missing():
    matroska_with_cues("index-missing.mkv", lambda rows: [])


@recipe
def index_wrong():
    """Each entry has the place of the key frame after it."""
    matroska_with_cues("index-wrong.mkv", lambda rows: [(t, i) for (t, _), (_, i) in pairwise(rows)])


@recipe
def avi_index_stops_early():
    ff(*picture(60, "320x180"), *sound(60), *OLD_VIDEO, "-sc_threshold", 1000000000, "-c:a", "ac3", tmp("t.avi"))
    a = Avi(tmp("t.avi"))
    assert sum(c[0] == b"00dc" and key == 0x10 for c, key in zip(a.chunks, a.keys)) == 31
    a.write(out("avi-index-stops-early.avi"), listed=len(a.chunks) // 2)


@recipe
def fragments_index_in_front():
    d = fragmented(flags="+global_sidx+skip_trailer")
    kinds = [x[0] for x in boxes(d)]
    assert b"sidx" in kinds[: kinds.index(b"moof")] and b"mfra" not in kinds, kinds[:9]
    store("fragments-index-in-front.mp4", d)


@recipe
def fragments_after_samples():
    """The header has the samples of the first 2 seconds, and fragments the others."""
    d = fragmented(kind="default_base_moof")
    moov = next(x for x in boxes(d) if x[0] == b"moov")
    assert d[moov[2] : moov[3]].count(b"stss") == 1 and any(x[0] == b"moof" for x in boxes(d))
    store("fragments-after-samples.mp4", d)


@recipe
def mp4_cut_off():
    """The header comes first and has all samples, but the file ends inside of the 16th key frame."""
    d = Path(key_every_2s("t.mp4", 60, "-movflags", "faststart")).read_bytes()
    packets = probe(tmp("t.mp4"), "packet=size,pos,flags", "-select_streams", "v")
    size, at = [(int(size), int(at)) for size, at, flags, *_ in packets if "K" in flags][15]
    assert size > 343
    store("mp4-cut-off.mp4", d[: at + 343])


@recipe
def sound_with_cover():
    """Its only picture is a cover, which is no film."""
    cover = [*picture(0.04), "-c:v", "mjpeg", "-q:v", 4, "-pix_fmt", "yuvj420p"]
    ff(
        *sound(4),
        *cover,
        "-map",
        0,
        "-map",
        1,
        "-c:a",
        "aac",
        "-disposition:v",
        "attached_pic",
        out("sound-with-cover.m4a"),
    )


@recipe
def many_key_frames():
    """More than 43,690, where FFmpeg drops every second entry of its index by default. They are all the same."""
    ff(*picture(1, "32x32", 25), *X264[:4], "-g", 1, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    first = m.blocks[0]
    m.blocks = [Block(1, 40 * i, True, first.frames) for i in range(50_000)]
    m.info = [(k, struct.pack(">d", 2_000_000) if k == 0x4489 else x) for k, x in m.info]  # the duration
    m.write(out("many-key-frames.mkv"), cues_first=True)


# --- Damaged tags ---


def tagged(name, pairs):
    ff(*picture(4), *X264, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.tags = [(0x7373, [(0x63C0, []), *((0x67C8, [(0x45A3, k), (0x4487, v)]) for k, v in pairs)])]
    m.write(out(name))


@recipe
def tags_large():
    """In JSON, each character takes six. So the tags take 9.6 MB there, which is more than the default limit."""
    tagged("tags-large.mkv", [(b"TAG%d" % i, b"\1" * 4096) for i in range(390)])


@recipe
def tags_damaged():
    pairs = [
        (b"TITLE", b"caf\xe9 \xff\xfe"),
        (b"COMMENT", b"long " * 200_000),
        (b"N" * 1000, b"a name of 1,000 bytes"),
        (b"EMPTY", b""),
    ]
    pairs += [(b"TAG%d" % i, b"%d" % i) for i in range(5000)]
    tagged("tags-damaged.mkv", pairs)


# --- Long files ---


@group("long")
def sound_goes_on_long():
    ff(*picture(12), *sound(480), *X264, "-c:a", "ac3", "-b:a", "640k", out("sound-goes-on-long.mkv"))


FRAGMENTS = "empty_moov+default_base_moof"


def repeated_120_times(name, *more, video=("libx264", "-preset", "veryfast"), audio="aac", minute="t.mkv"):
    small = ["-c:v", *video, "-g", 120, "-bf", 2, "-b:v", "80k", "-c:a", audio, "-b:a", "32k"]
    ff(*picture(60, "320x180"), *sound(60, 1), *small, tmp(minute))
    ff("-stream_loop", 119, "-i", tmp(minute), "-c", "copy", *more, out(name))


def two_hours(name, flags):
    repeated_120_times(name, "-movflags", f"frag_keyframe+{FRAGMENTS}{flags}")


@group("long")
def long_mp4():
    repeated_120_times("long-mp4.mp4")


@group("long")
def long_matroska():
    repeated_120_times("long-matroska.mkv")


@group("long")
def long_avi():
    # From another format, it would get the clock of that, and an empty chunk for each millisecond.
    xvid = ("mpeg4", "-vtag", "XVID")
    repeated_120_times("long-avi.avi", video=xvid, audio="ac3", minute="t.avi")
    a = Avi(out("long-avi.avi"))
    film = [(data, key) for (kind, data), key in zip(a.chunks, a.keys, strict=True) if kind == b"00dc"]
    # Each minute has 1439 pictures. The encoder counts to 120 in the order of decoding, where the second key frame
    # comes after 118, so there is a 13th one.
    assert len(film) < 121 * 1439 and sum(key == 0x10 for _, key in film) == 13 * 120, len(film)


@group("long")
def fragments():
    two_hours("fragments.mp4", "+skip_trailer")


@group("long")
def fragments_with_index():
    two_hours("fragments-with-index.mp4", "")


def index_in_front(seconds_per_fragment, *more, name, more_flags=""):
    """Gives the boxes. The data of a fragment is large, and it has other key frames than its first picture."""
    flags = f"{FRAGMENTS}+global_sidx+skip_trailer{more_flags}"
    ff(*more, "-frag_duration", seconds_per_fragment * 1000000, "-movflags", flags, out(name))
    with open(out(name), "rb") as f:
        found = list(boxes_of_file(f))
    kinds = [kind for kind, _ in found]
    assert b"sidx" in kinds[: kinds.index(b"moof")] and b"mfra" not in kinds, kinds[:9]
    return found


@group("long")
def fragments_with_index_in_front():
    film = ["-c:v", "libx264", "-preset", "veryfast", "-g", 120, "-bf", 2, "-b:v", "300k"]
    ff(*picture(60, "320x180"), *film, tmp("t.mkv"))
    copies = ("-stream_loop", 119, "-i", tmp("t.mkv"), "-c", "copy")
    found = index_in_front(10, *copies, name="fragments-with-index-in-front.mp4")
    assert 700 < sum(kind == b"moof" for kind, _ in found) < 740


def fragmented(*more, seconds=60, sound_seconds=60, kind=None, flags="+skip_trailer"):
    """A file of one minute with fragments of 2 seconds."""
    ff(
        *more,
        *picture(seconds, "320x180"),
        *sound(sound_seconds),
        *X264,
        "-c:a",
        "aac",
        "-frag_duration",
        2000000,
        "-movflags",
        (kind or FRAGMENTS) + flags,
        tmp("t.mp4"),
    )
    return bytearray(Path(tmp("t.mp4")).read_bytes())


def store(name, d):
    with open(out(name), "wb") as f:
        f.write(d)


@group("long")
def fragments_sound_goes_on():
    store("fragments-sound-goes-on.mp4", fragmented(seconds=20, sound_seconds=120))


@group("long")
def fragments_start_late():
    store("fragments-start-late.mp4", fragmented("-itsoffset", 7, flags="+delay_moov+skip_trailer"))


@group("long")
def fragments_false_start():
    d = fragmented()
    _, _, a, b = [x for x in boxes(d) if x[0] == b"mdat"][-1]
    middle = (a + b) // 2
    d[middle : middle + 16] = struct.pack(">I4sI4s", 256, b"moof", 16, b"mfhd")  # a box that is none
    d[b - 40 : b - 32] = struct.pack(">I4s", 40, b"moof")  # one that ends where the data ends
    store("fragments-false-start.mp4", d)


@group("long")
def fragments_cut_off():
    d = fragmented()
    _, _, a, b = [x for x in boxes(d) if x[0] == b"mdat"][-1]
    store("fragments-cut-off.mp4", d[: (a + b) // 2])


@group("long")
def fragments_index_stops_early():
    d = fragmented(flags="")
    _, start, a, b = next(x for x in boxes(d) if x[0] == b"mfra")
    index = b""
    for k, _, p, q in boxes(d, a, b):
        if k == b"tfra":
            count = int.from_bytes(d[p + 12 : p + 16], "big")
            size, keep = (q - p - 16) // count, count // 2
            index += box(k, d[p : p + 12], struct.pack(">I", keep), d[p + 16 : p + 16 + keep * size])
    index = box(b"mfra", index, box(b"mfro", struct.pack(">II", 0, len(index) + 24)))
    store("fragments-index-stops-early.mp4", d[:start] + index)


def pcm_fragments(*sounds, milliseconds):
    """Only sound without compression, so that every sample has the same length, with fragments of this length."""
    maps = [x for i in range(len(sounds)) for x in ("-map", i)]
    inputs = [x for s in sounds for x in s]
    ff(
        *inputs,
        *maps,
        "-c:a",
        "pcm_s16le",
        "-frag_duration",
        milliseconds * 1000,
        "-movflags",
        FRAGMENTS + "+skip_trailer",
        tmp("t.mp4"),
    )
    return bytearray(Path(tmp("t.mp4")).read_bytes())


@group("long")
def fragments_one_track_ends_early():
    d = pcm_fragments(sound(1, 1), sound(34, 1), milliseconds=100)
    assert sum(k == b"moof" for k, *_ in boxes(d)) > 300
    store("fragments-one-track-ends-early.mp4", d)


def without_times(d, first):
    """Turns the box with the time of a fragment into an empty one, from this fragment on."""
    for _, _, a, b in [x for x in boxes(d) if x[0] == b"moof"][first:]:
        assert d[a:b].count(b"tfdt") == 1
        d[a:b] = d[a:b].replace(b"tfdt", b"free")
    return d


@group("long")
def fragments_last_without_time():
    store("fragments-last-without-time.mp4", without_times(pcm_fragments(sound(4, 1), milliseconds=1000), -1))


@group("long")
def fragments_without_times():
    store("fragments-without-times.mp4", without_times(pcm_fragments(sound(4, 1), milliseconds=1000), 0))


@group("long")
def fragments_after_many_boxes():
    d = fragmented()
    end = next(x[3] for x in boxes(d) if x[0] == b"ftyp")
    store("fragments-after-many-boxes.mp4", d[:end] + box(b"free", bytes(8)) * 100 + d[end:])


# --- For the key frames alone ---


def last_early(rows):
    """Only the first half, and its last entry has the cluster before its own."""
    return [*rows[:14], (rows[14][0], rows[14][1] - 1)]


for name, cues, in_front in [
    ("cues-first-cluster", lambda rows: [(t, 0) for t, _ in rows], False),
    ("cues-one-cluster-early", lambda rows: [(t, max(i - 1, 0)) for t, i in rows], True),
    ("cues-last-one-early", last_early, False),
]:
    GROUPS["keys"][name] = partial(matroska_with_cues, name + ".mkv", cues, cues_first=in_front)


def clock_restarts(name, first):
    """The clock starts again at the 16th key frame, with this time. The index is right."""
    m = Matroska(key_every_2s("t.mkv"))
    at = [i for i, b in enumerate(m.blocks) if b.track == 1 and b.key][15]
    before = m.blocks[at].time
    for b in m.blocks[at:]:
        b.time = max(b.time - before + first, 0)
    m.write(out(name))


@group("keys")
def cues_clock_restarts():
    clock_restarts("cues-clock-restarts.mkv", 0)


@group("keys")
def cues_clock_restarts_shifted():
    """No key frame has the time of another one."""
    clock_restarts("cues-clock-restarts-shifted.mkv", 30)


@group("keys")
def cues_key_frame_not_marked():
    """An index of the first half. The block of its last key frame is not marked as one, and the index has the cluster
    before its own for it."""
    m = Matroska(key_every_2s("t.mkv"))
    last = [b for b in m.of(1) if b.key][14]
    last.key = False
    m.write(out("cues-key-frame-not-marked.mkv"), cues=lambda rows: [*rows[:14], (last.time, rows[13][1])])


def only_key_frames(name, times, size="32x32", **more):
    """A few key frames with these times, so that FFmpeg reads all of them when it opens the file."""
    ff(*picture(1, size, 25), *X264[:4], "-g", 1, tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.blocks = [Block(1, t, True, b.frames) for t, b in zip(times, m.blocks)]
    m.write(out(name), **more)


@group("keys")
def times_repeat():
    only_key_frames("times-repeat.mkv", [0, 40, 40, 120], cues=lambda rows: [])


@group("keys")
def times_go_back():
    only_key_frames("times-go-back.mkv", [0, 40, 80, 5, 45, 85], cues=lambda rows: [])


@group("keys")
def cues_in_seconds():
    only_key_frames("cues-in-seconds.mkv", range(0, 12000, 2000), cues=lambda rows: [(t // 1000, i) for t, i in rows])


def avi_with_index(name, change):
    """change() gets the entries of the index, and the numbers of those that are key frames of the film."""
    ff(*picture(60, "320x180"), *sound(60), *OLD_VIDEO, "-sc_threshold", 1000000000, "-c:a", "ac3", tmp("t.avi"))
    Avi(tmp("t.avi")).write(out(name), change=change)


@group("keys")
def avi_index_last_too_early():
    def change(entries, keys):
        entries[keys[-1]][2] = entries[keys[-2]][2]

    avi_with_index("avi-index-last-too-early.avi", change)


@group("keys")
def avi_index_last_off_by_one():
    def change(entries, keys):
        entries[keys[-1]][2] += 1

    avi_with_index("avi-index-last-off-by-one.avi", change)


@group("keys")
def avi_index_off_by_pictures():
    """From the middle on, each picture has the place of the one that is 3 later."""

    def change(entries, keys):
        film = [i for i, e in enumerate(entries) if e[0] == b"00dc"]
        places = [entries[i][2] for i in film]
        half = len(film) // 2
        for i, place in zip(film[half:], places[half + 3 :]):
            entries[i][2] = place
        entries[keys[-1]][2] = entries[keys[-2]][2]

    avi_with_index("avi-index-off-by-pictures.avi", change)


@group("keys")
def avi_index_last_too_late():
    """The last key frame has the place of a later picture. FFmpeg has no parser for this codec, so it takes that
    picture for a key frame."""
    ff(*picture(20, "320x180"), "-c:v", "msmpeg4", "-vtag", "DIV3", "-g", 48, "-sc_threshold", 1000000000, tmp("t.avi"))

    def change(entries, keys):
        assert len(keys) == 10
        entries[keys[-1]][2] = entries[keys[-1] + 5][2]

    Avi(tmp("t.avi")).write(out("avi-index-last-too-late.avi"), change=change)


@group("keys")
def fragments_unknown_box_in_front():
    d = fragmented(flags="+global_sidx+skip_trailer")
    store("fragments-unknown-box-in-front.mp4", box(b"pdin", bytes(4)) + d)


@group("keys")
def fragments_keys_inside():
    """A key frame every 2 seconds, and a fragment every 5."""
    found = index_in_front(5, *picture(60, "320x180"), *LARGE_VIDEO, name="fragments-keys-inside.mp4")
    assert sum(kind == b"moof" for kind, _ in found) == 12 and [k for k, _ in found].count(b"sidx") == 1


@group("keys")
def fragments_keys_inside_with_sound():
    """The same with sound, so there are two indexes."""
    name = "fragments-keys-inside-with-sound.mp4"
    found = index_in_front(5, *picture(60, "320x180"), *sound(60), *LARGE_VIDEO, "-c:a", "aac", name=name)
    assert sum(kind == b"moof" for kind, _ in found) == 13 and [k for k, _ in found].count(b"sidx") == 2


def film_runs(d):
    """Of each fragment, where the content of its list of pictures starts and ends."""
    for kind, _, a, b in boxes(d):
        if kind == b"moof":
            _, _, a, b = next(x for x in boxes(d, a, b) if x[0] == b"traf")
            _, _, a, b = next(x for x in boxes(d, a, b) if x[0] == b"trun")
            yield a, b


@group("keys")
def fragments_sound_in_iamf():
    """FFmpeg reads the sound of this format also if a program does not want it."""
    element = "type=iamf_audio_element:id=1:st=1,layer=ch_layout=stereo"
    gain = "parameter_id=100:parameter_rate=48000:default_mix_gain=0.0"
    layout = "layout_type=loudspeakers:sound_system=stereo:integrated_loudness=0.0:digital_peak=0.0"
    mix = f"type=iamf_mix_presentation:id=3:stg=0,submix={gain}|element=stg=0:{gain}|layout={layout}"
    groups = ["-stream_group", element, "-stream_group", mix, "-c:a", "libopus", "-b:a", "256k"]
    flags = [*groups, "-frag_duration", 5000000, "-movflags", FRAGMENTS + "+skip_trailer"]
    ff(*picture(60, "320x180"), *sound(60), *LARGE_VIDEO, *flags, out("fragments-sound-in-iamf.mp4"))
    with open(out("fragments-sound-in-iamf.mp4"), "rb") as f:
        assert b"iamf" in f.read(6000)


def damaged_head_hidden(name):
    """The head of the 7th fragment has no valid track. FFmpeg still has a part of the sound then, and gives that instead
    of the error."""
    sound_in_parts = ["-c:a", "eac3", "-b:a", "192k"]
    index_in_front(
        5, *picture(60, "320x180"), *sound(60), *LARGE_VIDEO, *sound_in_parts, name=name, more_flags="+delay_moov"
    )
    d = bytearray(Path(out(name)).read_bytes())
    at = [a for kind, _, a, _ in boxes(d) if kind == b"moof"][6]
    at = d.index(b"tfhd", at) + 8
    assert d[at : at + 4] == b"\0\0\0\1"
    d[at + 3] = 0
    return d


@group("keys")
def fragments_damaged_head_hidden():
    d = damaged_head_hidden("fragments-damaged-head-hidden.mp4")
    for kind, start, a, _ in boxes(d):
        if kind == b"sidx":
            d[start + 4 : a] = b"free"
    store("fragments-damaged-head-hidden.mp4", d)


@group("keys")
def fragments_damaged_head_hidden_with_index():
    """FFmpeg goes on behind the fragment, because of the index in front."""
    name = "fragments-damaged-head-hidden-with-index.mp4"
    store(name, damaged_head_hidden(name))


@group("keys")
def fragments_cut_off_in_a_head():
    """The file ends inside of the list of pictures in the head of a fragment with a key frame."""
    d = fragmented()
    a, b = list(film_runs(d))[29]
    assert b - a > 48 * 4
    store("fragments-cut-off-in-a-head.mp4", d[: (a + b) // 2])


@group("keys")
def fragments_times_reordered_later():
    """Pictures can be shown before they are decoded, so some offsets are below 0. From the middle on, they are 6 pictures
    lower, as in a part with more pictures that refer to later ones. Sound would hide what that does to the start of the
    file, which is that of the first stream."""
    flags = FRAGMENTS + "+negative_cts_offsets+skip_trailer"
    ff(*picture(60, "320x180"), *X264, "-frag_duration", 2000000, "-movflags", flags, tmp("t.mp4"))
    d = bytearray(Path(tmp("t.mp4")).read_bytes())
    runs = list(film_runs(d))
    for a, b in runs[15:30]:
        flags, count = struct.unpack_from(">II", d, a)
        assert flags == 0x01000A05 and b - a == 16 + 8 * count  # version 1, and a size and an offset for each picture
        for at in range(a + 20, b, 8):
            struct.pack_into(">i", d, at, struct.unpack_from(">i", d, at)[0] - 6 * 1001)
    store("fragments-times-reordered-later.mp4", d)


@group("keys")
def fragments_start_damaged():
    """The first fragment has a time of millions of years, which no fact can hold. All later ones are right."""
    flags = FRAGMENTS + "+skip_trailer"
    ff(*picture(60, "320x180"), *X264, "-frag_duration", 2000000, "-movflags", flags, tmp("t.mp4"))
    d = bytearray(Path(tmp("t.mp4")).read_bytes())
    at = d.index(b"tfdt") + 4
    assert d[at] == 1  # the version whose time has 8 bytes
    d[at + 4] = 1
    store("fragments-start-damaged.mp4", d)


@group("keys")
def fragments_too_many_samples():
    """The sound has no compression, so the head of a fragment only says how many samples it has. In the 16th one, that
    is a number for which FFmpeg wants more memory than there is, but fewer than the file has bytes."""
    many = 12_000_000
    ff(
        *picture(60, "320x180"),
        *sound(60, 1, 8000),
        *X264,
        "-c:a",
        "pcm_s16le",
        "-frag_duration",
        2000000,
        "-movflags",
        FRAGMENTS + "+skip_trailer",
        tmp("t.mp4"),
    )
    d = bytearray(Path(tmp("t.mp4")).read_bytes())
    _, _, a, b = [x for x in boxes(d) if x[0] == b"moof"][15]
    _, _, a, b = [x for x in boxes(d, a, b) if x[0] == b"traf"][1]
    _, _, a, b = next(x for x in boxes(d, a, b) if x[0] == b"trun")
    assert int.from_bytes(d[a + 1 : a + 4], "big") & 0xF00 == 0  # nothing for each sample
    d[a + 4 : a + 8] = struct.pack(">I", many)
    store("fragments-too-many-samples.mp4", d + box(b"free", bytes(many)))


def mp4_samples(*more):
    d = Path(key_every_2s("t.mp4", 20, *more)).read_bytes()
    assert d.count(b"stss") == 1
    return d


@group("keys")
def mp4_keys_not_listed():
    store("mp4-keys-not-listed.mp4", mp4_samples().replace(b"stss", b"free"))


@group("keys")
def mp4_keys_listed_as_none():
    empty = lambda content: bytes(8)
    store("mp4-keys-listed-as-none.mp4", replaced_boxes(mp4_samples(), b"stss", empty))


@group("keys")
def mp4_keys_not_listed_cut_off():
    """The file ends inside of the 6th key frame, but behind its picture, in bytes that only fill it up. So FFmpeg still
    finds out that it is a key frame."""
    rate = ["-b:v", "3M", "-maxrate", "3M", "-bufsize", "3M", "-x264-params", "nal-hrd=cbr"]
    d = mp4_samples("-movflags", "faststart", *rate).replace(b"stss", b"free")
    packets = probe(tmp("t.mp4"), "packet=size,pos,flags", "-select_streams", "v")
    size, at = [(int(size), int(at)) for size, at, flags, *_ in packets if "K" in flags][5]
    end = at + size - 20
    assert d[end - 20 : end] == b"\xff" * 20
    store("mp4-keys-not-listed-cut-off.mp4", d[:end])
    *_, last = probe(out("mp4-keys-not-listed-cut-off.mp4"), "packet=flags", "-select_streams", "v")
    assert "K" in last[0] and "C" in last[0], last


@group("keys")
def mp4_only_key_frames_cut_off():
    """MPEG-1 with only key frames, so nothing lists them. The file ends inside of the 6th one."""
    video = ["-c:v", "mpeg1video", "-g", 1, "-b:v", "500k"]
    ff(*picture(4, "320x180", 25), *sound(4), *video, "-c:a", "aac", "-movflags", "faststart", tmp("t.mp4"))
    d = Path(tmp("t.mp4")).read_bytes()
    assert b"stss" not in d
    packets = probe(tmp("t.mp4"), "packet=size,pos,flags", "-select_streams", "v")
    assert all("K" in flags for _, _, flags, *_ in packets)
    size, at, *_ = packets[5]
    store("mp4-only-key-frames-cut-off.mp4", d[: int(at) + int(size) // 2])


def only_key_frames_in_mov():
    """Every picture of this codec is a key frame, so nothing lists them."""
    ff(*picture(4, "320x180"), *sound(4), "-c:v", "mjpeg", "-pix_fmt", "yuvj420p", "-c:a", "aac", tmp("t.mov"))
    d = Path(tmp("t.mov")).read_bytes()
    assert b"stss" not in d
    return d


@group("keys")
def mov_only_key_frames():
    store("mov-only-key-frames.mov", only_key_frames_in_mov())


@group("keys")
def mov_only_key_frames_listed_as_none():
    d = only_key_frames_in_mov()
    assert d.index(b"mdat") < d.index(b"moov")  # so the samples stay where they are
    add = lambda content: content + box(b"stss", bytes(8))
    store("mov-only-key-frames-listed-as-none.mov", replaced_boxes(d, b"stbl", add))


@group("keys")
def mp4_samples_in_another_file():
    fixed = bytes(4 + 10 + 1 + 27 + 12 + 1 + 63 + 16 + 2 + 2 + 16)
    alias = box(b"alis", fixed, struct.pack(">HH4s", 2, 4, b"/f.m"), struct.pack(">hH", -1, 0))
    reference = box(b"dref", struct.pack(">II", 0, 1), alias)
    store("mp4-samples-in-another-file.mp4", replaced_boxes(mp4_samples(), b"dinf", lambda content: reference))


@group("keys")
def mp4_cut_off_behind_the_keys():
    """The header comes first and has all samples, but the file ends inside of a picture behind the last key frame."""
    d = mp4_samples("-movflags", "faststart")
    packets = [p[:3] for p in probe(tmp("t.mp4"), "packet=size,pos,flags", "-select_streams", "v")]
    last = max(i for i, (_, _, flags) in enumerate(packets) if "K" in flags)
    size, at, _ = packets[last + 5]
    store("mp4-cut-off-behind-the-keys.mp4", d[: int(at) + int(size) // 2])


# --- Segments: what the other groups do not have ---

OPEN_GROUPS = x265("bframes=3:open-gop=1")


@group("segments")
def av1_opus():
    """The same packets in both containers."""
    video = ["-c:v", "libsvtav1", "-preset", 12, "-crf", 40, "-g", 48, "-svtav1-params", "lp=1:asm=c"]
    ff(*picture(20, "320x180"), *sound(20, 6), *video, "-c:a", "libopus", "-b:a", "256k", out("av1-opus.mkv"))
    ff("-i", out("av1-opus.mkv"), "-c", "copy", out("av1-opus.mp4"))
    ff("-i", out("av1-opus.mkv"), "-c", "copy", "-output_ts_offset", 30, out("av1-opus-starts-late.mkv"))


@group("segments")
def vp9_vorbis():
    video = ["-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", 8, "-b:v", "300k", "-g", 48]
    ff(*picture(20, "320x180"), *sound(20), *video, "-c:a", "libvorbis", out("vp9-vorbis.webm"))


@group("segments")
def hevc_eac3():
    """Open groups of pictures in each container, and sound whose header FFmpeg makes from its packets."""
    audio = ["-c:a", "eac3", "-b:a", "448k"]
    ff(*picture(20), *sound(20, 6), *OPEN_GROUPS, *audio, out("hevc-eac3.mkv"))
    ff("-i", out("hevc-eac3.mkv"), "-c", "copy", "-tag:v", "hvc1", out("hevc-eac3.mp4"))
    flags = ["-movflags", "frag_keyframe+delay_moov+default_base_moof+skip_trailer"]
    ff("-i", out("hevc-eac3.mkv"), "-c", "copy", "-tag:v", "hvc1", *flags, out("hevc-eac3-fragments.mp4"))


@group("segments")
def h264_open_groups():
    ff(*picture(20), *X264, "-bf", 3, "-x264-params", "open-gop=1:scenecut=0", out("h264-open-groups.mkv"))
    ff("-i", out("h264-open-groups.mkv"), "-c", "copy", out("h264-open-groups.mp4"))


def other_sound(name, rate, codec):
    ff(*picture(20), *sound(20, rate=rate), *X264, "-c:a", codec, out(name + ".mkv"))


# The length of a packet of the first two is not a whole number of milliseconds, which is the unit of Matroska.
for name, rate, codec in [
    ("h264-ac3-44100", 44100, "ac3"),
    ("h264-flac-96000", 96000, "flac"),
    ("h264-mp3", 48000, "libmp3lame"),
]:
    GROUPS["segments"][name] = partial(other_sound, name, rate, codec)


@group("segments")
def film_not_for_mp4():
    """MP4 has no name for the codec of the film, and can store its sound."""
    ff(*picture(6, "320x180"), *sound(6), "-c:v", "msmpeg4", "-g", 48, "-c:a", "aac", out("film-not-for-mp4.mkv"))


@group("hostile")
def flac_without_description():
    """The muxer stops in the middle of the header, and does not say so."""
    ff(*picture(4), *sound(4), *X264, "-c:a", "flac", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.track(2)[:] = replaced(m.track(2), CODEC_PRIVATE, b"no description")
    m.write(out("flac-without-description.mkv"))


@group("segments")
def fine_times():
    """Its unit of time is 100 ns."""
    ff(*picture(20), *sound(20), *X264, "-c:a", "aac", "-f", "ismv", out("fine-times.mp4"))


@group("segments")
def ac3_finer_clock():
    """The unit of time of its sound is shorter than a sample."""
    ff(*picture(10), *sound(10), *X264, "-c:a", "ac3", tmp("t.mp4"))
    d = bytearray(Path(tmp("t.mp4")).read_bytes())
    sound_at = d.index(b"soun")
    old, new = 48000, 90000

    def convert(at):
        value = int.from_bytes(d[at : at + 4], "big") * new
        assert value % old == 0
        d[at : at + 4] = (value // old).to_bytes(4, "big")

    header = d.rindex(b"mdhd", 0, sound_at) + 4
    assert d[header] == 0 and int.from_bytes(d[header + 12 : header + 16], "big") == old
    convert(header + 12)
    convert(header + 16)
    times = d.index(b"stts", sound_at) + 4
    for i in range(int.from_bytes(d[times + 4 : times + 8], "big")):
        convert(times + 12 + 8 * i)
    store("ac3-finer-clock.mp4", bytes(d))


@group("segments")
def sounds_stored_apart():
    """One sound is stored early and the other one late, so the first says little about how far the second is."""
    moved("sounds-stored-apart.mkv", -0.8, 2.6, length=16)


@group("segments")
def sound_with_a_long_gap():
    """The pictures in the gap are more than a fragment has."""
    large = ["-c:v", "libx264", "-preset", "ultrafast", "-g", 240, "-b:v", "24M", "-maxrate", "24M", "-bufsize", "24M"]
    ff(*picture(10), *sound(10), *large, "-x264-params", "nal-hrd=cbr", "-c:a", "ac3", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.blocks = [b for b in m.blocks if b not in m.of(2) or not 2000 < b.time < 8000]
    m.write(out("sound-with-a-long-gap.mkv"))


@group("segments")
def sound_with_many_gaps():
    """A segment has several fragments, and wherever one ends, a gap follows the last packet of its sound."""
    large = ["-c:v", "libx264", "-preset", "ultrafast", "-g", 120, "-b:v", "24M", "-maxrate", "24M", "-bufsize", "24M"]
    ff(*picture(5), *sound(5), *large, "-x264-params", "nal-hrd=cbr", "-c:a", "ac3", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    kept = m.of(2)[::3]
    m.blocks = [b for b in m.blocks if b not in m.of(2) or b in kept]
    m.write(out("sound-with-many-gaps.mkv"))


@group("segments")
def sound_stored_a_second_early():
    """That is the most. A packet is in front of the key frame that is shown exactly 1 second before it."""
    ff(*picture(10, rate=24), *sound(10), *X264, "-g", 24, "-c:a", "ac3", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    for i, b in enumerate(m.of(2)):
        # So that packets have the time of the key frames at 4 and 8 seconds. Readers take 5 ms away, in which the
        # decoder starts.
        b.time = 32 * i + 5
    m.write(tmp("t.mkv"))
    store_apart(tmp("t.mkv"), "sound-stored-a-second-early.mkv", -1.0055)  # before, and not behind


@group("segments")
def time_comes_again():
    """The key frames at 2 and 4 seconds are in the list twice, and not next to each other."""
    only_key_frames("time-comes-again.mkv", [0, 2000, 4000, 6000, 2000, 4000], "320x180", cues=lambda rows: [])


@group("segments")
def cue_points_too_late():
    """One key frame has the place of the next one in the index. Its time says which one it is."""

    def change(rows):
        middle = len(rows) // 2
        return [(t, rows[middle + 1][1] if i == middle else at) for i, (t, at) in enumerate(rows)]

    ff(*picture(30), *sound(30), *X264, "-g", 48, "-b:v", "2M", "-c:a", "ac3", tmp("t.mkv"))
    Matroska(tmp("t.mkv")).write(out("cue-points-too-late.mkv"), cues=change)


def long_fragments(name, seconds, key_frames, flags, *more, film="5M"):
    """The pictures and both sounds of a fragment are so far apart that no read has two of them."""
    large = ["-c:v", "libx264", "-preset", "ultrafast", "-g", 1000, "-sc_threshold", 0, "-force_key_frames", key_frames]
    large += ["-b:v", film, "-maxrate", film, "-bufsize", film, "-x264-params", "nal-hrd=cbr"]
    sounds = [*sound(seconds), *sound(seconds, lowest=500)]
    ff(
        *picture(seconds),
        *sounds,
        *["-map", 0, "-map", 1, "-map", 2],
        *large,
        *["-c:a", "ac3", "-b:a", "640k", "-movflags", FRAGMENTS + "+delay_moov+skip_trailer" + flags, *more],
        out(name),
    )


@group("segments")
def fragments_short_then_long():
    """FFmpeg takes the distances in the first fragment for those of all others."""
    long_fragments("fragments-short-then-long.mp4", 16, "0.25,8", "+frag_keyframe")


@group("segments")
def fragments_with_many_key_frames():
    """A segment begins far behind the start of its fragment."""
    name = "fragments-with-many-key-frames.mp4"
    long_fragments(name, 20, "expr:gte(t,n_forced*2)", "", "-frag_duration", 10000000, film="2M")


@group("segments")
def fragments_with_many_tracks():
    """FFmpeg reads some of all 31 tracks when it opens the file, also if only one sound is wanted."""
    ff(*picture(16), *sound(16), *X264, "-b:v", "2M", "-c:a", "ac3", "-b:a", "192k", tmp("t.mkv"))
    sounds = ["-map", "0:a"] * 30
    flags = ["-movflags", FRAGMENTS + "+delay_moov+skip_trailer", "-frag_duration", 8000000]
    ff("-i", tmp("t.mkv"), "-map", "0:v", *sounds, "-c", "copy", *flags, out("fragments-with-many-tracks.mp4"))


@group("segments")
def many_large_tables():
    """The header has more places that the module looks at than it keeps at first, and FFmpeg reads all of it again."""
    small = ["-c:v", "libx264", "-preset", "ultrafast", "-b:v", "20k"]
    small += ["-g", 600, "-keyint_min", 600, "-sc_threshold", 0]
    ff(*picture(480, "64x36", 10), *sound(480), *small, "-c:a", "aac", "-b:a", "16k", "-ac", 1, tmp("t.mp4"))
    ff("-i", tmp("t.mp4"), "-map", "0:v", *["-map", "0:a"] * 18, "-c", "copy", out("many-large-tables.mp4"))


@group("segments")
def fragments_with_long_sizes():
    """The sizes of their heads have 64 bits. FFmpeg can only read that if each track says where its data is."""
    ff(
        *picture(20),
        *sound(20),
        *X264,
        "-c:a",
        "aac",
        "-movflags",
        "frag_keyframe+empty_moov+skip_trailer",
        tmp("t.mp4"),
    )
    d, done, count = Path(tmp("t.mp4")).read_bytes(), b"", 0
    for kind, start, a, b in boxes(d):
        if kind != b"moof":
            done += d[start:b]
            continue
        head = bytearray(d[a:b])
        for k, _, p, q in boxes(d, a, b):
            for kk, _, pp, qq in boxes(d, p, q) if k == b"traf" else []:
                if kk == b"tfhd":
                    assert d[pp + 3] & 1 and int.from_bytes(d[pp + 8 : pp + 16], "big") == start
                    # The data is as far from there as before.
                    head[pp + 8 - a : pp + 16 - a] = (len(done) + 8).to_bytes(8, "big")
        done += struct.pack(">I4sQ", 1, b"moof", len(head) + 16) + head
        count += 1
    assert count > 5
    store("fragments-with-long-sizes.mp4", done)


@group("segments")
def h264_444_old_x264_short_groups():
    """The second key frame comes after half a second, and some of its sound is stored before the first picture."""
    name = "h264-444-old-x264-short-groups.mkv"
    old_x264(name, 4, 12)
    store_apart(out(name), name, -0.8)


@group("segments")
def eac3_short_packets():
    """At this rate a packet has only some of the 6 blocks that one in MP4 has to have."""
    ff(*picture(20), *sound(20, 6), *X264, "-c:a", "eac3", "-b:a", "3000k", out("eac3-short-packets.mkv"))


def brief_sounds(name, start, seconds, video):
    """FFmpeg makes the header of AC-3, E-AC-3 and AAC from their packets. Here they only have some in 2 seconds."""
    brief = [x for _ in range(3) for x in ("-itsoffset", start, *sound(2))]
    maps = [x for i in range(5) for x in ("-map", i)]
    codecs = ["-c:a:0", "flac", "-c:a:1", "ac3", "-c:a:2", "eac3", "-c:a:3", "aac"]
    ff(*picture(seconds), *sound(seconds), *brief, *maps, *video, *codecs, out(name))


@group("segments")
def sound_only_in_the_middle():
    brief_sounds("sound-only-in-the-middle.mkv", 13, 30, X264)


@group("segments")
def sound_ends_early():
    """A segment behind that sound is so large that one which waits for a packet of it needs much memory."""
    large = ["-c:v", "libx264", "-preset", "ultrafast", "-g", 96, "-sc_threshold", 0, "-b:v", "50M", "-maxrate", "50M"]
    brief_sounds("sound-ends-early.mkv", 0, 16, [*large, "-bufsize", "50M", "-x264-params", "nal-hrd=cbr"])


@group("segments")
def compressed_tracks():
    """The pictures are compressed with zlib. The sound has the other method, which leaves out the bytes that all packets
    start with."""
    ff(*picture(20), *sound(20), *X264, "-c:a", "ac3", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    encoded = lambda *method: (
        0x6D80,
        [(0x6240, [(0x5031, b"\0"), (0x5032, b"\1"), (0x5033, b"\0"), (0x5034, [*method])])],
    )
    m.track(1).append(encoded((0x4254, b"\0")))
    m.track(2).append(encoded((0x4254, b"\3"), (0x4255, b"\x0b\x77")))
    for b in m.of(1):
        b.frames = [zlib.compress(f) for f in b.frames]
    for b in m.of(2):
        assert b.frames[0][:2] == b"\x0b\x77"
        b.frames = [b.frames[0][2:]]
    m.write(out("compressed-tracks.mkv"))


@group("segments")
def fragments_with_film_without_times():
    """Only the order of the fragments says when their pictures are shown."""
    d = fragmented(seconds=20, sound_seconds=20)
    for _, _, a, b in [x for x in boxes(d) if x[0] == b"moof"]:
        d[a:b] = d[a:b].replace(b"tfdt", b"free")
    store("fragments-with-film-without-times.mp4", d)


@group("segments")
def fragments_offsets_below_zero():
    flags = FRAGMENTS + "+negative_cts_offsets"
    store("fragments-offsets-below-zero.mp4", fragmented(seconds=20, sound_seconds=20, kind=flags))


def units(d):
    """The NAL units of a picture, each with a length in front."""
    at = 0
    while at < len(d):
        size = int.from_bytes(d[at : at + 4], "big")
        yield d[at + 4 : at + 4 + size]
        at += 4 + size


@group("segments")
def dolby_vision_two_layers():
    """Profile 7: each picture also has those of a second, smaller film and metadata, in units of two kinds that HEVC
    leaves to others. The metadata here is only filling, because a copy does not read it."""
    hdr = "bframes=3:repeat-headers=1:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc"
    hdr += ":master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,1):max-cll=1000,400"
    ff(*picture(20), *sound(20), *x265(hdr), "-c:a", "ac3", tmp("base.mkv"))
    ff(*picture(20, "320x180"), *x265(hdr), tmp("more.mkv"))
    m, more = Matroska(tmp("base.mkv")), Matroska(tmp("more.mkv"))
    film, second = m.of(1), more.of(1)
    assert [b.time for b in film] == [b.time for b in second]
    wrapped = lambda unit: struct.pack(">I", len(unit)) + unit
    for i, (b, e) in enumerate(zip(film, second)):
        b.frames = [
            b.frames[0]
            + b"".join(wrapped(b"\x7e\x01" + u) for u in units(e.frames[0]))
            + wrapped(b"\x7c\x01\x19" + bytes([1 + i % 255]) * 60)
        ]
    # Version 1.0, profile 7, level 1, with metadata, a second layer and a base, which is that of a Blu-ray disc.
    settings = bytes([1, 0, 7 << 1, 1 << 3 | 0b111, 6 << 4]) + bytes(19)
    mapping = lambda kind, body: (0x41E4, [(0x41E7, kind), (0x41ED, body)])
    m.track(1).extend([mapping(b"dvcC", settings), mapping(b"hvcE", private(more.track(1)))])
    m.write(out("dolby-vision-two-layers.mkv"))


def with_edits(name, *parts, track=0, end=None, only_keys=False):
    """20 s whose film or sound has another edit list, of parts with a start and an end in seconds. The start is None for
    a part with nothing. End is for a film that is cut before its end, and gets the packets in their order."""
    order = ["-g", 1, "-bf", 0] if only_keys else []
    ff(*picture(20), *sound(20), *X264, *order, "-sc_threshold", 0, "-c:a", "aac", tmp("t.mp4"))
    if end:
        times = probe(tmp("t.mp4"), "packet=pts_time", "-select_streams", "v")
        parts = [(0, end([float(t) for t, *_ in times]))]
    lists = iter(range(2))

    def change(old):
        if next(lists) != track:
            return old
        scale, lead = (24000, 0 if only_keys else 2002) if track == 0 else (48000, 1024)
        assert old[:8] == hostile.words(0, 1) and hostile.words(lead) == old[12:16], "the list of FFmpeg is another one"
        rows = [
            hostile.words(round((b - (a or 0)) * 1000), 0xFFFFFFFF if a is None else lead + round(a * scale), 0x10000)
            for a, b in parts
        ]
        return hostile.words(0, len(rows)) + b"".join(rows)

    Path(out(name)).write_bytes(replaced_boxes(Path(tmp("t.mp4")).read_bytes(), b"elst", change))


@group("segments")
def mp4_hidden_end():
    """The last picture that is decoded before the end is shown behind it, and two that are shown need it. More are behind
    these."""

    def end(times):
        return next(t for t, later in pairwise(times) if t > 5 and later < t)

    with_edits("mp4-hidden-end.mp4", end=end)
    flags = [
        ("D" in f, float(t))
        for t, f, *_ in probe(out("mp4-hidden-end.mp4"), "packet=pts_time,flags", "-select_streams", "v")
    ]
    first = [hidden for hidden, _ in flags].index(True)
    assert [hidden for hidden, _ in flags[first : first + 4]] == [True, False, False, True], flags[first : first + 9]


@group("segments")
def mp4_edit_list_in_parts():
    with_edits("mp4-edit-list-in-parts.mp4", (0, 5), (10, 15))


@group("segments")
def mp4_edit_list_of_sound_in_parts():
    with_edits("mp4-edit-list-of-sound-in-parts.mp4", (0, 5), (2, 17), track=1)


@group("segments")
def mp4_edit_list_with_a_gap():
    """Each picture is a key frame, so nothing is hidden."""
    with_edits("mp4-edit-list-with-a-gap.mp4", (0, 4.004), (None, 2), (8.008, 14.014), only_keys=True)


@group("segments")
def mp4_edit_list_hides_between():
    """As above, but the second part begins in the middle of a picture, which is then hidden between two others."""
    with_edits("mp4-edit-list-hides-between.mp4", (0, 4.004), (None, 2), (96596 / 24000, 14.014), only_keys=True)


@group("segments")
def mp4_hidden_for_long():
    """More than a minute is hidden, because there is only one key frame."""
    long = ["-c:v", "libx264", "-preset", "veryfast", "-g", 9999, "-keyint_min", 9999, "-sc_threshold", 0]
    ff(*picture(75, size="320x180"), *long, tmp("t.mp4"))
    ff("-ss", 70, "-i", tmp("t.mp4"), "-c", "copy", out("mp4-hidden-for-long.mp4"))


@group("segments")
def mp4_hidden_uneven():
    """Two hidden pictures are decoded 1/24000 s apart, as in a copy with a time that was repaired."""
    ff(*picture(30), *sound(30), *X264, "-c:a", "aac", tmp("t.mp4"))
    ff("-ss", 3.5, "-i", tmp("t.mp4"), "-c", "copy", tmp("cut.mp4"))
    tables = iter(range(2))

    def change(old):
        if next(tables):
            return old
        count, length = struct.unpack(">II", old[8:16])
        rows = (10, length, 1, 1, 1, 2 * length - 1, count - 12, length)
        return hostile.words(0, 4 + (len(old) - 16) // 8, *rows) + old[16:]

    Path(out("mp4-hidden-uneven.mp4")).write_bytes(replaced_boxes(Path(tmp("cut.mp4")).read_bytes(), b"stts", change))


@group("segments")
def mp4_hidden_start_of_film_and_sound():
    """The list of the sound has an empty part, and then hides the first 1.6 s."""
    ff(*picture(30), *sound(30), *X264, "-c:a", "aac", tmp("t.mp4"))
    ff("-ss", 3.5, "-i", tmp("t.mp4"), "-c", "copy", tmp("cut.mp4"))
    lists = iter(range(2))

    def change(old):
        if not next(lists):
            return old
        return hostile.words(0, 2, 1, 0xFFFFFFFF, 0x10000, 20000, 76864, 0x10000)

    name = out("mp4-hidden-start-of-film-and-sound.mp4")
    Path(name).write_bytes(replaced_boxes(Path(tmp("cut.mp4")).read_bytes(), b"elst", change))


@group("segments")
def mp4_hidden_whole():
    """The edit list only has an empty part."""
    with_edits("mp4-hidden-whole.mp4", (None, 20))


@group("segments")
def mp4_hidden_fast():
    """More pictures are hidden than have room in front of the second one that is shown."""
    long = ["-c:v", "libx264", "-preset", "veryfast", "-g", 9999, "-keyint_min", 9999, "-sc_threshold", 0]
    ff(*picture(7, size="320x180", rate=240), *long, tmp("t.mp4"))
    ff("-ss", 5, "-i", tmp("t.mp4"), "-c", "copy", out("mp4-hidden-fast.mp4"))


@group("segments")
def sound_becomes_late():
    """The sound is beside its picture, and after 4 s it is stored 7 s behind it."""
    ff(*picture(40), *sound(40), *X264, "-c:a", "aac", tmp("t.mkv"))
    store_apart(tmp("t.mkv"), "sound-becomes-late.mkv", lambda time: 7000 if time >= 4000 else 0)


@group("segments")
def sounds_stored_early_and_very_late():
    """One sound is stored 0.9 s before its picture, and the other one starts late and is stored 29.5 s behind it."""
    both = ["-map", "0:v", "-map", "1:a", "-map", "1:a"]
    ff(*picture(60), *sound(60), *both, *X264, "-c:a", "aac", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.blocks = [b for b in m.blocks if b not in m.of(3) or b.time >= 5800]
    m.write(tmp("starts-late.mkv"))
    store_apart(tmp("starts-late.mkv"), "sounds-stored-early-and-very-late.mkv", -0.9, 29.5)


@group("segments")
def sound_stored_very_late_with_a_gap():
    """The sound is 7 s late, and a segment in the gap of 15 s does not see how late."""
    ff(*picture(80), *sound(80), *X264, "-c:a", "aac", tmp("t.mkv"))
    m = Matroska(tmp("t.mkv"))
    m.blocks = [b for b in m.blocks if b not in m.of(2) or not 30000 < b.time < 45500]
    m.write(tmp("gap.mkv"))
    store_apart(tmp("gap.mkv"), "sound-stored-very-late-with-a-gap.mkv", 7)


@group("segments")
def sound_stored_very_late_and_ends():
    """Both sounds are 7 s late, and the second one ends after 20 s."""
    sounds = [*sound(80), *sound(20, lowest=410)]
    ff(*picture(80), *sounds, "-map", 0, "-map", 1, "-map", 2, *X264, "-c:a", "aac", tmp("t.mkv"))
    store_apart(tmp("t.mkv"), "sound-stored-very-late-and-ends.mkv", 7, 7)


import hostile  # here, because its recipes need the helpers above

hostile.add(group("hostile"), ff, picture, tmp, out)

if __name__ == "__main__":
    everything = {n: f for g in GROUPS.values() for n, f in g.items()}
    there = {os.path.splitext(f)[0] for f in os.listdir(OUT)} if "--missing" in sys.argv else set()
    for wanted in [a for a in sys.argv[3:] if a != "--missing"] or ["files"]:
        for name, make in GROUPS.get(wanted, {}).items() or [(wanted, everything[wanted])]:
            if name not in there:
                make()
                print(name, flush=True)
