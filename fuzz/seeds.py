"""Writes the inputs that the fuzzers start with: seeds.py <folder>. Each fuzzer has a folder in it."""

import struct
import sys
from pathlib import Path

# --- host.c: a byte of flags, the frame that starts the run, and the answers ---

SEND_EARLY, CLOSE_EARLY, FILL_LAST = 1, 2, 4
VERSION = 4  # of the protocol


def frame(kind, payload, size=None):
    return kind + struct.pack("<I", len(payload) if size is None else size) + payload


def start(size, version=VERSION, job=1, pages=64, more=b""):
    return frame(b"S", struct.pack("<HBBIQQQQ", version, job, 0, pages, size, 0, 1 << 30, 1000) + more)


def run(script, *answers, flags=0, **changes):
    """A run whose file has the commands of internal/testbed/testbed.go."""
    return bytes([flags]) + start(len(script), **changes) + frame(b"D", script) + b"".join(answers)


def text(command, first, data, size=None):
    return command + struct.pack("<BI", first, len(data) if size is None else size) + data


def read(offset, length):
    return b"r" + struct.pack("<QI", offset, length)


RECORD = text(b"o", 1, b'{"format":"avi"}')

HOST = {
    "check": bytes(1) + start(0, job=0),
    "all-kinds": run(RECORD + text(b"w", 24, b"a\0b") + read(3, 10) + b"c\xd0\xff\xff\xff", frame(b"D", b"0123456789")),
    "several-reads": run(
        read(0, 4) + read(4, 262144) + read(9, 0),
        frame(b"D", b"0123"),
        frame(b"D", b"01"),
        frame(b"D", b""),
    ),
    "answer-in-parts": bytes(1) + start(6) + frame(b"D", b"cc\1") + frame(b"D", b"\0\0\0"),
    "largest-answer": run(read(0, 262144), frame(b"D", b"x", 262144), flags=FILL_LAST),
    "answer-too-large": run(read(0, 262144), frame(b"D", b"x", 262145), flags=FILL_LAST),
    "answer-too-large-but-asked-for": run(b"g" + read(0, 262145) + RECORD, frame(b"D", b"x", 262145), flags=FILL_LAST),
    "answer-longer-than-asked": run(read(0, 4), frame(b"D", b"012345")),
    "answer-cut-off": run(read(0, 10), frame(b"D", b"0123", 10)),
    "answers-early": run(b"l", frame(b"D", b"01"), flags=SEND_EARLY),
    "wrong-kind": run(read(0, 1), frame(b"S", b"0")),
    "parent-ends-while-it-computes": run(b"l", flags=CLOSE_EARLY),
    "parent-ends-while-it-writes": run(RECORD + b"a"),
    "grows": run(b"g" + RECORD),
    "large-record": run(b"g" + text(b"o", 1, b"", 0x90000)),
    "depth": run(b"d"),
    "trap": run(b"t"),
    "read-outside": run(b"R"),
    "record-outside": run(b"O"),
    "warning-outside": run(b"W"),
    "parameters": bytes(1) + start(6, job=3, more=struct.pack("<2q", 5, -1)) + frame(b"D", text(b"p", 10, b"", 256)),
    "all-parameters": bytes(1) + start(6, more=bytes(range(256))) + frame(b"D", text(b"p", 10, b"", 256)),
    "too-many-parameters": bytes(1) + start(1, more=bytes(264)),
    "half-a-parameter": bytes(1) + start(1, more=bytes(12)),
    "too-little-memory": bytes(1) + start(1, pages=1),
    "other-version": bytes(1) + start(1, version=1, more=bytes(100)),
    "start-too-long": bytes(1) + start(1, more=b"0"),
    "start-far-too-long": bytes([FILL_LAST]) + frame(b"S", bytes([VERSION, 0]), 1025),
    "start-filled-from-the-version-on": bytes([FILL_LAST]) + frame(b"S", bytes([VERSION]), 256),
    "start-too-short": bytes(1) + frame(b"S", bytes([VERSION])),
    "start-cut-off": bytes(1) + start(1)[:20],
    "no-start": bytes(1),
}

# --- fragments.c: an MP4 file, and its Options ---

NOT_MOV, HAS_DEFAULTS, NO_TIMES, LAST_TIMES, KEYS_FAIL, READS_HEADS, OPEN_AGAIN, ENDS = 1, 2, 4, 8, 32, 64, 128, 256


def options(
    streams=2,
    sounds=2,
    flags=0,
    requests=0,
    blocks=0,
    last_answer=0,
    missing=0,
    hole_bits=0,
    hole_at=0,
    jump=700,
    answer_max=0,
    go_to=0,
):
    return struct.pack(
        "<6BHBHIHI",
        requests,
        blocks,
        last_answer,
        missing,
        streams,
        sounds,
        flags,
        hole_bits,
        hole_at,
        jump,
        answer_max,
        go_to,
    )


def box(kind, *body):
    body = b"".join(body)
    return struct.pack(">I", len(body) + 8) + kind + body


def wide_box(kind, body, size=None):
    return struct.pack(">I4sQ", 1, kind, (len(body) if size is None else size) + 16) + body


def words(*numbers):
    return b"".join(struct.pack(">I", n & 0xFFFFFFFF) for n in numbers)


def full(version, flags=0):
    return words(version << 24 | flags)


def longs(version, *numbers):
    """Times, which are longer in version 1."""
    return b"".join(struct.pack(">Q" if version else ">I", n & (1 << (64 if version else 32)) - 1) for n in numbers)


def track(number, scale, version=0, edits=()):
    rows = b"".join(longs(version, length, begin) + words(0x10000) for length, begin in edits)
    return box(
        b"trak",
        box(b"tkhd", full(version), longs(version, 0, 0), words(number, 0), longs(version, 0), bytes(60)),
        box(b"edts", box(b"elst", full(version), words(len(edits)), rows)) if edits else b"",
        box(
            b"mdia",
            box(b"mdhd", full(version), longs(version, 0, 0), words(scale), longs(version, 0), bytes(4)),
            box(b"minf", box(b"stbl")),
        ),
    )


def header(*tracks, version=0, defaults=(1, 2)):
    trex = [box(b"trex", full(0), words(n, 1, 1024, 0, 0)) for n in defaults]
    return box(
        b"moov",
        box(b"mvhd", full(version), longs(version, 0, 0), words(1000), longs(version, 0), bytes(80)),
        *tracks,
        box(b"mvex", *trex) if defaults else b"",
    )


FTYP = box(b"ftyp", b"isom\0\0\2\0isommp42")
TRACKS = track(1, 12800), track(2, 48000)
HEADER = header(*TRACKS)
WIDE = header(track(1, 12800, 1, [(500, -1), (0, 1024)]), track(2, 48000, 1, [(0, 64)]), version=1)
DATA = box(b"mdat", bytes(range(40)))


def times(version, time):
    return box(b"tfdt", full(version), longs(version, time))


def part(number, *boxes, flags=0x020000, more=b""):
    return box(b"traf", box(b"tfhd", full(0, flags), words(number), more), *boxes)


def samples(flags, count, *rows):
    return box(b"trun", full(1, flags), words(count), words(*rows))


def fragment(number, *parts):
    return box(b"moof", box(b"mfhd", full(0), words(number)), *parts)


FILM = samples(0x000E01, 2, 100, 10, 0, 1024, 10, 0, -512)  # sizes, flags and offsets of the time
FILM_LONG = samples(0x000F05, 2, 100, 0, 512, 10, 0, 0, 512, 10, 0, 512)  # and each has its duration
SOUND = samples(0x000201, 3, 100, 10, 10, 10)  # only sizes
SHORT = samples(0, 50)  # nothing for each sample


def fragments(count, version=0, timed=lambda n: True, film=FILM, sound=SOUND, data=DATA):
    result = []
    for n in range(count):
        result.append(
            fragment(
                n + 1,
                part(1, times(version, 2048 * n) if timed(n) else b"", film),
                part(2, times(version, 3072 * n) if timed(n) else b"", sound, sound),
            )
        )
        result.append(data)
    return result


def with_index(start_of_file, parts, version=0, lengths=0, entries=None):
    """Adds the box at the end that says where the fragments are."""
    at, rows = len(start_of_file), []
    for p in parts:
        if p[4:8] == b"moof":
            numbers = bytes((lengths >> 4 & 3) + (lengths >> 2 & 3) + (lengths & 3) + 3)
            rows.append(longs(version, 0, at) + numbers)
        at += len(p)
    rows = rows[:entries]
    lists = [box(b"tfra", full(version), words(n, lengths, len(rows)), *rows) for n in (1, 2)]
    size = sum(map(len, lists)) + 24
    return start_of_file + b"".join(parts) + box(b"mfra", *lists, box(b"mfro", full(0), words(size)))


START = FTYP + HEADER
THREE = START + b"".join(fragments(3))
LAST = len(START + b"".join(fragments(2)))  # where the third one starts
FALSE = box(b"mdat", bytes(20), words(256), b"moof", words(16), b"mfhd", bytes(30))
HOLE = 33
FAR = START + b"".join(fragments(1)) + wide_box(b"mdat", b"", 1 << HOLE)

FRAGMENTS = {
    "three": THREE + options(),
    "wide": FTYP + WIDE + b"".join(fragments(2, 1, film=FILM_LONG, sound=SHORT)) + options(),
    "index": with_index(START, fragments(4)) + options(),
    "index-wide": with_index(FTYP + WIDE, fragments(3, 1), 1, 0x3F) + options(),
    "index-stops-early": with_index(START, fragments(5), entries=2) + options(),
    "index-empty": with_index(START, fragments(2), entries=0) + options(),
    "no-times": START + b"".join(fragments(3, timed=lambda n: False)) + options(),
    "time-only-first": START + b"".join(fragments(4, timed=lambda n: n == 0)) + options(),
    "time-only-without-samples": START
    + fragment(1, part(1, times(0, 7)), part(2, SHORT))
    + DATA
    + fragment(2, part(1, FILM), part(2, times(0, 9), samples(0, 0)))
    + options(),
    "false-start": START + b"".join(fragments(2, data=FALSE)) + options(),
    "false-start-at-the-end": START + b"".join(fragments(2)) + FALSE + options(),
    "cut-off": THREE[:-20] + options(),
    "cut-off-in-a-head": THREE + b"\0\0\0" + options(),
    "last-to-the-end": THREE + words(0) + b"mdat" + bytes(30) + options(),
    "one-track-ends-early": START
    + b"".join(fragments(1))
    + b"".join(fragment(n, part(2, times(0, 3072 * n), SOUND)) + DATA for n in range(1, 4))
    + options(),
    "defaults-of-the-fragment": START
    + fragment(1, part(1, times(0, 5), SHORT, flags=0x3B, more=bytes(8) + words(1, 99, 10, 0)))
    + options(streams=1),
    "duration-too-large": START
    + fragment(1, part(1, times(1, (1 << 63) - 1), samples(0x100, 2, -1, -480001), samples(0, -1)))
    + options(streams=1, sounds=0),
    "too-many-tracks": FTYP + header(*TRACKS, defaults=range(1, 260)) + b"".join(fragments(1)) + options(),
    "too-many-boxes": FTYP + box(b"moov", box(b"free") * 513, HEADER[8:]) + b"".join(fragments(1)) + options(),
    "unknown-track": START + fragment(1, part(3, SHORT)) + options(),
    "no-defaults": FTYP + header(*TRACKS, defaults=(2, 3)) + b"".join(fragments(2)) + options(),
    "no-fragments": FTYP + header(*TRACKS, defaults=()) + DATA + options(),
    "no-fragments-yet": START + DATA + options(),
    "no-fragments-longest": START + options(flags=LAST_TIMES),
    "no-fragments-no-times": START + options(flags=NO_TIMES),
    "many-boxes": FTYP + box(b"free", bytes(8)) * 100 + THREE[len(FTYP) :] + options(jump=0),
    "far-boxes": FTYP
    + wide_box(b"free", b"", 1 << 20)
    + THREE[len(FTYP) :]
    + options(hole_bits=20, hole_at=len(FTYP) + 16),
    "header-behind": FTYP + DATA + HEADER + b"".join(fragments(2)) + options(),
    "header-damaged": FTYP
    + box(b"moov", box(b"mvhd", bytes(100)), words(4) + b"trak")
    + b"".join(fragments(2))
    + options(flags=HAS_DEFAULTS),
    "header-damaged-not-mov": FTYP + box(b"moov", words(4)) + options(flags=NOT_MOV),
    "not-mp4": b"\x1a\x45\xdf\xa3" + bytes(60) + options(flags=NOT_MOV),
    "far-end": FAR + b"".join(fragments(2)) + options(hole_bits=HOLE, hole_at=len(FAR)),
    "far-end-no-fragments": FAR + options(hole_bits=HOLE, hole_at=len(FAR)),
    # The end of the file does not limit the second range, which also needs several answers.
    "far-search-in-parts": FAR + options(hole_bits=HOLE, hole_at=len(FAR), answer_max=60000),
    "far-search-answers-too-short": FAR + options(hole_bits=HOLE, hole_at=len(FAR), missing=255, requests=20),
    # Large numbers where the program calculates with them. That of the index only fits without a sign.
    "large-count-in-the-index": START
    + b"".join(fragments(1))
    + box(b"mfra", box(b"tfra", full(0), words(1, 0, 1 << 31), bytes(11)), box(b"mfro", full(0), words(59)))
    + options(),
    "largest-count-of-samples": START + fragment(1, part(1, samples(0x000F00, -1))) + options(),
    "largest-count-of-short-samples": START + fragment(1, part(1, samples(0, -1), samples(0, -1))) + options(),
    "largest-time-after-relative-ones": START
    + fragment(1, part(1, FILM_LONG), part(1, times(1, (1 << 63) - 1), FILM_LONG))
    + options(),
    "largest-edits": FTYP
    + header(track(1, -1, 1, [(-1, -1), (-1, (1 << 63) - 1)]), track(2, 1, 1, [(-1, -1)]), version=1)
    + b"".join(fragments(1, 1))
    + options(),
    "largest-box": START + wide_box(b"mdat", b"", (1 << 64) - 17) + options(),
    "largest-file": START + b"".join(fragments(1)) + options(hole_bits=62, hole_at=len(START)),
    "answers-too-short": THREE + options(missing=255),
    "few-requests": THREE + options(requests=2),
    "few-bytes": THREE + options(blocks=1),
    "far-search-few-requests": FAR + options(hole_bits=HOLE, hole_at=len(FAR), requests=12),
    "far-search-few-bytes": FAR + options(hole_bits=HOLE, hole_at=len(FAR), blocks=50),
    "header-needs-too-many-requests": FTYP
    + box(b"free", bytes(8)) * 100
    + THREE[len(FTYP) :]
    + options(answer_max=16, jump=0, flags=HAS_DEFAULTS),
    "too-many-streams": THREE + options(streams=255),
    "run-ends": THREE + options(last_answer=1),
    "opened-again": THREE + options(flags=OPEN_AGAIN),
    "heads-read": THREE + options(flags=READS_HEADS, jump=LAST << 6 | 25),
    "end-in-front-of-another-fragment": THREE + options(flags=READS_HEADS, jump=LAST << 6 | 41),
    "heads-read-and-samples-left": THREE + options(flags=READS_HEADS, jump=LAST << 6 | 8),
    "heads-read-up-to-the-cut": THREE[:-3] + options(flags=READS_HEADS, jump=LAST << 6 | 39),
    "last-head-cut-off": THREE[: LAST + 40] + options(flags=READS_HEADS, jump=LAST << 6 | 8),
    "last-head-too-long": THREE[: LAST + 3]
    + bytes([THREE[LAST + 3] + 8])
    + THREE[LAST + 4 :]
    + options(flags=READS_HEADS, jump=LAST << 6 | 8),
    "last-head-damaged": THREE + options(flags=READS_HEADS, jump=LAST << 6 | 37),
    "opened-again-far-end": FAR + b"".join(fragments(2)) + options(hole_bits=HOLE, hole_at=len(FAR), flags=OPEN_AGAIN),
    "opened-again-after-an-error": THREE + options(jump=32),
    "samples-elsewhere": START + options(jump=0),
    "samples-not-marked": START + options(jump=3),
    "samples-only-key-frames": START + options(jump=11),
    "samples-only-key-frames-empty-list": START + options(jump=27),
    "samples-marked-and-empty-list": START + options(jump=23),
    "key-frames-not-sent": THREE + options(flags=KEYS_FAIL),
    "goes-to-a-fragment": THREE + options(go_to=LAST),
    "goes-to-a-fragment-without-a-time": START
    + b"".join(fragments(3, timed=lambda n: n == 0))
    + options(go_to=len(START + b"".join(fragments(1)))),
    "goes-to-a-fragment-that-was-read": THREE + options(go_to=500),
    "ends": THREE + options(flags=ENDS, go_to=LAST, jump=LAST << 6),
    "ends-behind-the-last-sample": THREE + options(flags=ENDS, go_to=LAST - 1, jump=LAST << 6),
    "ends-in-a-head": THREE[: LAST + 40] + options(flags=ENDS, go_to=LAST - 1, jump=LAST << 6),
    "ends-in-a-sample": THREE + options(flags=ENDS, go_to=LAST, jump=LAST << 6 | 1000),
    "goes-to-no-fragment": THREE + options(go_to=LAST + 1),
    "goes-behind-the-end": THREE + options(go_to=1 << 30),
    "goes-in-front-of-the-start": THREE + options(go_to=1 << 31),
    "goes-to-a-far-place": FAR + options(hole_bits=HOLE, hole_at=len(FAR), go_to=1 << 20),
    "nothing": options(streams=0),
}

# --- keys.c: its Options, and then the packets of the film with what the index says about them ---

MATROSKA, MP4, AVI, OTHER = range(4)
START_UNKNOWN, SPLIT, ANY_TIMES, BEHIND, SEEK_FAILS, SEEK_REFUSED = 1, 2, 4, 8, 16, 32
NO_MEMORY, TYPES_CHANGE, NO_FACTS, NO_OPEN, ODD_CLOCK, CUT_OFF = 64, 128, 256, 512, 1024, 2048
ELSEWHERE, UNMARKED, PARSED, HEADS_FAIL = 4096, 8192, 16384, 32768
STORAGE = 4  # in the error
KEY, OTHER_STREAM, NO_PTS, NO_DTS, NO_PACKET, SET_TIME, SAME_CLUSTER, PARSED_KEY = 1, 2, 4, 8, 16, 32, 64, 128
BOTH = KEY | PARSED_KEY
OF_ITEM, BYTES_OFF, TIME_OFF, MISSING = 1, 2, 3, 4
NOT_SET = 255


def film(
    format,
    items=None,
    streams=2,
    films=1,
    wanted=NOT_SET,
    best=0,
    probed=2,
    listed=0,
    back=0,
    records=0,
    fails_at=0,
    error=0,
    flags=0,
    start=0,
    size=1 << 20,
):
    head = (format, streams, films, wanted, best, probed, listed, back, records, fails_at, error)
    return struct.pack("<11BIiI", *head, flags, start, size) + (pictures() if items is None else items)


def item(flags, time=40, position=100, length=50, fault=(0, 0)):
    return struct.pack("<BqqIBb", flags, time, position, length, *fault)


def pictures(faults=None, changes=None, key=KEY):
    """8 key frames, each with 2 other pictures and some sound behind it. An entry of the index can have a fault, and
    a picture another time or some flags the other way round."""
    done = b""
    for i, flags in enumerate((key, 0, OTHER_STREAM | KEY, 0) * 8):
        other, time = (changes or {}).get(i, (0, 40))
        done += item(flags ^ other, time, fault=(faults or {}).get(i, (0, 0)))
    return done


def at_times(*times):
    """Only key frames, each with this time."""
    return b"".join(item(KEY | SET_TIME, t) for t in times)


ALL_EARLY = {4 * i: (OF_ITEM, -4) for i in range(8)}
MANY = item(KEY) * 140  # more than fit into one record
LARGE = (1 << 63) - 1
AT = 12 * 159 + 101  # where the 13th picture starts, which is the 4th key frame

KEYS = {
    "cues-in-front": film(MATROSKA, listed=8),
    "cues-behind": film(MATROSKA, listed=8, flags=BEHIND),
    "cues-stop-early": film(MATROSKA, listed=4, flags=BEHIND),
    "cues-missing": film(MATROSKA),
    "cues-missing-nothing-seen": film(MATROSKA, probed=0),
    "cues-early": film(MATROSKA, pictures(ALL_EARLY), probed=9, listed=8),
    "cues-early-behind": film(MATROSKA, pictures(ALL_EARLY), probed=9, listed=8, flags=BEHIND),
    "cues-last-early": film(MATROSKA, pictures({16: (OF_ITEM, -4)}), listed=5),
    "cues-last-late": film(MATROSKA, pictures({16: (OF_ITEM, 4)}), listed=5),
    "cues-last-off-by-one": film(MATROSKA, pictures({16: (BYTES_OFF, -1)}), listed=5),
    "cues-last-time-wrong": film(MATROSKA, pictures({16: (TIME_OFF, 1)}), listed=5, flags=BEHIND),
    "cues-lack-one": film(MATROSKA, pictures({8: (MISSING, 0)}), listed=5),
    "cues-share-a-cluster": film(MATROSKA, pictures(changes={4: (SAME_CLUSTER, 40)}), listed=5),
    "cues-last-not-marked": film(MATROSKA, pictures(changes={16: (KEY, 40)}, key=BOTH), listed=5, flags=PARSED),
    "cues-last-not-marked-and-early": film(
        MATROSKA, pictures({16: (OF_ITEM, -4)}, {16: (KEY, 40)}, BOTH), listed=5, flags=PARSED
    ),
    "cues-last-is-no-key-frame": film(
        MATROSKA, pictures(changes={16: (PARSED_KEY, 40)}, key=BOTH), listed=5, flags=PARSED | BEHIND
    ),
    "cues-missing-not-marked": film(MATROSKA, pictures(changes={16: (KEY, 40)}, key=BOTH), flags=PARSED),
    "cues-missing-not-marked-same-time": film(
        MATROSKA, item(BOTH | SET_TIME, 40) + item(0) + item(PARSED_KEY | SET_TIME, 40), flags=PARSED
    ),
    "cues-last-without-a-packet": film(MATROSKA, pictures(changes={16: (NO_PACKET, 40)}), listed=5),
    "cues-last-confirmed-by-one-without-a-packet": film(
        MATROSKA,
        item(BOTH) + item(BOTH | NO_PACKET | SET_TIME, 80) + item(PARSED_KEY | SET_TIME, 80) + item(BOTH),
        listed=2,
        flags=PARSED,
    ),
    "cues-lack-one-with-the-same-time": film(
        MATROSKA, item(PARSED_KEY) + item(BOTH | SAME_CLUSTER, 0), listed=5, flags=PARSED
    ),
    "clock-restarts": film(MATROSKA, at_times(0, 40, 80, 120, 0, 40, 80, 120), listed=8, flags=BEHIND),
    "clock-restarts-shifted": film(MATROSKA, at_times(0, 40, 80, 5, 45, 85), probed=1, listed=6),
    "clock-restarts-behind-the-cues": film(MATROSKA, at_times(0, 40, 80, 0, 40, 80), listed=3),
    "times-repeat": film(MATROSKA, at_times(0, 40, 40, 120), probed=4),
    "times-go-back": film(MATROSKA, at_times(0, 40, 80, 5, 45, 85), probed=6),
    "samples": film(MP4, listed=8),
    "samples-elsewhere": film(MP4, listed=8, flags=ELSEWHERE),
    "samples-not-marked": film(MP4, listed=8, flags=UNMARKED),
    "samples-not-marked-cut-off": film(MP4, listed=8, flags=UNMARKED | CUT_OFF, size=AT + 49),
    "samples-with-another-key-frame": film(
        MP4, pictures(changes={16: (KEY, 40), 29: (PARSED_KEY, 40)}, key=BOTH), listed=8, flags=PARSED
    ),
    "samples-cut-off": film(MP4, listed=8, flags=CUT_OFF, size=2700),
    "samples-cut-off-in-a-picture": film(MP4, listed=8, flags=CUT_OFF, size=AT + 49),
    "samples-cut-off-behind-a-picture": film(MP4, listed=8, flags=CUT_OFF, size=AT + 50),
    "samples-cut-off-behind-the-keys": film(MP4, listed=8, flags=CUT_OFF, size=30 * 159 + 101),
    "fragments": film(MP4, listed=8, flags=SPLIT),
    "fragments-index-stops-early": film(MP4, listed=2, back=3, flags=SPLIT),
    "fragments-not-marked": film(MP4, listed=2, flags=SPLIT | UNMARKED),
    "fragments-last-refused": film(MP4, listed=8, start=-40, flags=SPLIT | SEEK_REFUSED),
    "fragments-start-unknown": film(MP4, listed=8, start=99, flags=SPLIT | START_UNKNOWN),
    "fragments-cut-off-in-a-head": film(MP4, listed=8, start=-40, error=2, flags=SPLIT | HEADS_FAIL),
    "fragments-cut-off-like-an-end": film(MP4, listed=8, error=3, flags=SPLIT | HEADS_FAIL),
    "fragments-no-memory-for-the-heads": film(MP4, listed=8, error=1, flags=SPLIT | HEADS_FAIL),
    "fragments-heads-not-read": film(MP4, listed=8, error=2 | STORAGE, flags=SPLIT | HEADS_FAIL),
    "fragments-heads-not-read-like-an-end": film(MP4, listed=8, error=3 | STORAGE, flags=SPLIT | HEADS_FAIL),
    "fragments-without-key-frames": film(MP4, pictures(key=PARSED_KEY), listed=8, flags=SPLIT | PARSED),
    "fragments-with-the-same-time": film(MP4, pictures(changes={8: (0, 0), 9: (0, 0)}), listed=3, flags=SPLIT),
    "chunks": film(AVI, listed=8),
    "chunks-index-stops-early": film(AVI, listed=3, back=4),
    "chunks-index-missing": film(AVI),
    "chunks-last-early": film(AVI, pictures({16: (OF_ITEM, -4)}), listed=6),
    "chunks-last-late": film(AVI, pictures({16: (OF_ITEM, 3)}), listed=5),
    "chunks-last-next": film(AVI, pictures({16: (OF_ITEM, 1)}), listed=5),
    "chunks-parsed": film(AVI, pictures(changes={29: (PARSED_KEY, 40)}, key=BOTH), listed=5, flags=PARSED),
    "chunks-last-off-by-one": film(AVI, pictures({16: (BYTES_OFF, 1)}), listed=5),
    "chunks-cut-off-and-one-too-late": film(
        AVI, item(KEY) + item(KEY, fault=(BYTES_OFF, 120)) + item(KEY, length=1), listed=3, flags=CUT_OFF, size=430
    ),
    "chunks-lack-one": film(AVI, pictures({9: (MISSING, 0)}), listed=5),
    "chunks-not-in-order": film(AVI, pictures({8: (OF_ITEM, 8)}), listed=5),
    "chunks-cut-off-in-a-picture": film(AVI, listed=8, flags=CUT_OFF, size=AT + 57),
    "chunks-cut-off-behind-a-picture": film(AVI, listed=8, flags=CUT_OFF, size=AT + 59),
    "clusters-cut-off": film(MATROSKA, listed=8, flags=CUT_OFF, size=AT + 19),
    "no-index": film(OTHER, start=-40, flags=START_UNKNOWN),
    "many": film(OTHER, MANY),
    "many-listed": film(AVI, MANY, listed=135),
    "chosen": film(OTHER, streams=4, films=6, wanted=2, best=1),
    "chosen-with-an-index": film(AVI, streams=4, films=6, wanted=2, best=1, listed=8),
    "chosen-sound": film(OTHER, wanted=1),
    "chosen-too-high": film(OTHER, wanted=9),
    "best-is-a-cover": film(OTHER, streams=3, films=4, best=1),
    "no-film": film(OTHER, films=0),
    "nothing": film(OTHER, b"", streams=0),
    "too-many-streams": film(OTHER, streams=255),
    "seek-fails": film(MATROSKA, listed=4, flags=SEEK_FAILS | BEHIND),
    "seek-refused": film(MATROSKA, listed=4, flags=SEEK_REFUSED),
    "last-not-read": film(AVI, listed=8, back=3, fails_at=30),
    "last-not-read-storage": film(AVI, listed=8, back=3, fails_at=30, error=6),
    "last-damaged": film(AVI, listed=8, back=3, fails_at=30, error=2),
    "end-not-read": film(AVI, listed=3, fails_at=20, error=1),
    "run-ends-at-once": film(OTHER, MANY, records=1),
    "run-ends-in-the-index": film(AVI, MANY, listed=135, records=1),
    "no-memory": film(AVI, listed=3, flags=NO_MEMORY),
    "other-streams-afterwards": film(MATROSKA, films=1, flags=TYPES_CHANGE),
    "no-facts": film(OTHER, flags=NO_FACTS),
    "no-file": film(OTHER, flags=NO_OPEN),
    "large-times": film(OTHER, item(KEY, LARGE) + item(KEY, -LARGE) + item(KEY, 5), flags=ANY_TIMES, start=-1 << 31),
    "large-units": film(OTHER, item(KEY, 1 << 40) + item(KEY, 5), flags=ANY_TIMES | ODD_CLOCK, start=99),
    "late-entry": film(
        MATROSKA,
        item(KEY) + item(KEY | NO_PACKET, LARGE // 2) + item(KEY | NO_PACKET, 9),
        listed=9,
        flags=ANY_TIMES,
    ),
    "positions-outside": film(
        MP4,
        item(KEY, 1, -5) + item(KEY, 2, 50) + item(KEY, 3, LARGE),
        listed=9,
        flags=ANY_TIMES,
        size=100,
    ),
    "positions-outside-in-chunks": film(
        AVI, item(KEY, 1, -LARGE) + item(KEY, 3, LARGE), listed=9, flags=ANY_TIMES, size=100
    ),
    "lengths-outside": film(
        MP4,
        item(KEY, 1, 50, 50) + item(KEY, 2, 50, 51) + item(KEY, 3, 0, 1 << 29) + item(KEY, 4, LARGE, 9),
        listed=9,
        flags=ANY_TIMES,
        size=100,
    ),
    "empty-picture-at-the-end": film(MP4, item(KEY, length=0), listed=1, flags=CUT_OFF, size=101),
    "times-unknown": film(
        OTHER, item(KEY | NO_PTS) + item(KEY | NO_DTS) + item(KEY | NO_PTS | NO_DTS), flags=ANY_TIMES
    ),
}

# --- segment.c: its Options, its Items, and then the header of the film and its first picture ---

WILD, UNEVEN, HIGH_444, DAMAGED_END, NOT_FOUND, ENDS_EARLY, HDR, HIDDEN_SOUND = (1 << i for i in range(8))
CHANGES, ONE_EARLY, FAST, JOINED, NO_FILM, DOLBY = (1 << i for i in range(8, 14))
IN_MATROSKA, IN_SAMPLES, IN_FRAGMENTS, IN_ANOTHER = range(4)
H264, HEVC, AV1, VP9 = range(4)
AAC, AC3, EAC3, FLAC, TRUEHD, MP3, OPUS = range(7)
KEY_PICTURE, EARLIER_ONES, SAME_BLOCK = 4, 8, 32


def part(
    format=IN_MATROSKA, codecs=(H264, AAC, AC3, EAC3), film=0, streams=4, wanted=15, cuts=(2, 5), flags=0, records=0,
    fails_at=0, error=0, special=0, start=0, items=None, head=b"", picture=b"",
    hidden=(0, 0), edits=0, late=0,
):  # fmt: skip
    values = [flags, format, streams - 1, film, *codecs, wanted, *cuts, records, fails_at, error, special]
    values += [len(head), len(picture), start, hidden[0] | hidden[1] << 4, edits, late]
    return struct.pack("<H15BHi3B", *values) + (film_and_sound() if items is None else items) + head + picture


def thing(kind, length=0, offset=0, size=20):
    return struct.pack("<BBhH", kind, length, offset, size)


def film_and_sound(groups=10, size=20, first=0, offset=300, later=None):
    """Key frames with 2 pictures that are shown before them, a few more behind them, and sound."""
    done = b""
    for _ in range(groups):
        done += thing(first | KEY_PICTURE | 2 * EARLIER_ONES, 9, size=size)
        for stream in range(4):
            if stream != first:
                done += (
                    thing(stream, 0, offset)
                    + thing(stream | SAME_BLOCK, 0, offset)
                    + thing(stream, 0, -(later or offset))
                )
        done += thing(first | EARLIER_ONES, 3, size=size) * 7
    return done


def unit(data):
    return struct.pack(">I", len(data)) + data


HEVC_HEAD = b"\1" + bytes(20) + b"\3\0"
HEVC_MAIN_10 = b"\1\2\x20\0\0\0\x90\0\0\0\0\0\x96" + bytes(8) + b"\3\0"
HEVC_SETS = b"".join(unit(bytes([kind << 1, 1]) + b"set") for kind in (32, 33, 34, 39, 1))
AVC_HEAD = b"\1\xf4\0\x1f\3\0\0"
X264_NOTE = unit(b"\6\5\xff\x10" + b"u" * 16 + b"x264 - core 148") + unit(b"\x65picture")

SEGMENT = {
    "matroska": part(),
    "samples": part(IN_SAMPLES),
    "fragments": part(IN_FRAGMENTS),
    "another-format": part(IN_ANOTHER),
    "starts-late": part(start=7000),
    "starts-early": part(start=-5000),
    "film-behind-the-sound": part(film=2, codecs=(AC3, AAC, HEVC, FLAC), items=film_and_sound(first=2)),
    "without-sound": part(wanted=0),
    "sound-that-is-left-out": part(codecs=(AV1, TRUEHD, AAC, FLAC)),
    "sound-stored-early": part(items=film_and_sound(offset=899)),
    "sounds-stored-apart": part(
        items=b"".join(
            thing(KEY_PICTURE) + thing(1, 0, 850) + thing(2, 0, -2800) + thing(3, 0, -10) + thing(0) * 7
            for _ in range(20)
        )
    ),
    "sound-stored-very-late": part(late=70, items=thing(KEY_PICTURE) * 90),
    "sound-stored-very-late-in-fragments": part(IN_FRAGMENTS, late=250, items=thing(KEY_PICTURE) * 90),
    "sound-stored-very-late-with-a-gap": part(
        flags=UNEVEN,
        late=200,
        cuts=(44, 45),
        streams=2,
        items=(thing(KEY_PICTURE, 255) + thing(0, 255) * 3) * 30
        + thing(1)
        + (thing(KEY_PICTURE, 255) + thing(0, 255) * 3) * 14
        + thing(1)
        + (thing(KEY_PICTURE, 255) + thing(0, 255) * 3) * 20,
    ),
    "sound-becomes-late": part(late=200, flags=CHANGES, items=(thing(KEY_PICTURE) + thing(0) * 7) * 40),
    "sound-stored-early-and-very-late": part(
        late=250, flags=ONE_EARLY, cuts=(1, 2), items=(thing(KEY_PICTURE) + thing(0) * 60) * 6
    ),
    "hidden-start-uneven": part(IN_SAMPLES, hidden=(9, 0), edits=1, flags=UNEVEN),
    "hidden-start-of-a-fast-film": part(IN_SAMPLES, hidden=(9, 9), edits=1, flags=FAST, late=3),
    "hidden-start": part(IN_SAMPLES, hidden=(9, 0), edits=1),
    "hidden-start-of-film-and-sound": part(IN_SAMPLES, hidden=(9, 0), edits=2, flags=HIDDEN_SOUND),
    "hidden-start-of-sound-without-lengths": part(
        IN_SAMPLES,
        hidden=(9, 0),
        edits=2,
        flags=HIDDEN_SOUND,
        streams=2,
        items=(thing(KEY_PICTURE) + (thing(1, size=3) + thing(0)) * 7) * 10,
    ),
    "hidden-end": part(IN_SAMPLES, hidden=(0, 9), edits=1, flags=HIDDEN_SOUND),
    "hidden-at-both-ends": part(IN_SAMPLES, hidden=(15, 15), edits=2, cuts=(1, 9), start=-1),
    "edit-list-in-parts": part(IN_SAMPLES, hidden=(3, 2), edits=3),
    "edit-list-hides-between": part(IN_SAMPLES, hidden=(3, 0), edits=3, flags=JOINED),
    "edit-list-in-parts-that-follow": part(IN_SAMPLES, edits=3, flags=JOINED | HIDDEN_SOUND),
    "edit-list-of-sound-in-parts": part(IN_SAMPLES, edits=3, flags=HIDDEN_SOUND),
    "file-ends-early": part(flags=ENDS_EARLY),
    "hdr": part(codecs=(HEVC, AAC, AC3, EAC3), flags=HDR),
    "sound-without-a-packet": part(items=thing(KEY_PICTURE) * 90),
    "uneven": part(flags=UNEVEN),
    "large": part(items=film_and_sound(size=30000)),
    "sets-in-the-picture": part(codecs=(HEVC, AAC, AC3, EAC3), head=HEVC_HEAD, picture=HEVC_SETS),
    "sets-missing": part(codecs=(HEVC, AAC, AC3, EAC3), head=HEVC_HEAD, picture=unit(b"\2picture")),
    "sets-cut-off": part(codecs=(HEVC, AAC, AC3, EAC3), head=HEVC_HEAD, picture=HEVC_SETS[:-30]),
    "note-of-x264": part(flags=HIGH_444, head=AVC_HEAD, picture=X264_NOTE),
    "note-behind-sound": part(
        flags=HIGH_444,
        head=AVC_HEAD,
        picture=X264_NOTE,
        cuts=(1, 3),
        items=b"".join(thing(1, 0, 850) + thing(2, 0, 700) + thing(KEY_PICTURE) + thing(0) * 7 for _ in range(12)),
    ),
    "note-cut-off": part(flags=HIGH_444, head=AVC_HEAD, picture=X264_NOTE[:20]),
    "encrypted": part(special=40),
    "muxer-refuses": part(fails_at=20),
    "muxer-fails": part(fails_at=20, error=1),
    "muxer-has-no-memory": part(fails_at=20, error=2),
    "run-ends": part(records=1),
    "run-ends-at-the-end": part(records=2),
    "run-ends-at-the-end-of-the-header": part(records=3),
    "damaged-end": part(flags=DAMAGED_END),
    "another-place": part(flags=NOT_FOUND),
    "no-film": part(flags=NO_FILM, codecs=(H264, AAC, MP3, OPUS)),
    "no-film-in-samples": part(IN_SAMPLES, flags=NO_FILM | HIDDEN_SOUND, hidden=(9, 3), edits=2),
    "no-film-in-fragments": part(IN_FRAGMENTS, flags=NO_FILM, late=250, items=thing(KEY_PICTURE) * 90),
    "no-film-and-no-sound": part(flags=NO_FILM, wanted=0),
    "no-film-and-large": part(flags=NO_FILM | UNEVEN, items=film_and_sound(size=30000)),
    "no-film-and-a-gap-where-a-fragment-ends": part(
        flags=NO_FILM,
        cuts=(0, 0),
        streams=2,
        items=thing(KEY_PICTURE, size=30000)
        + (thing(0, size=30000) + thing(1)) * 16
        + thing(0, size=30000) * 9
        + (thing(0, size=30000) + thing(1)) * 16,
    ),
    "no-film-with-a-note": part(flags=NO_FILM | HIGH_444, head=AVC_HEAD, picture=X264_NOTE),
    "no-film-encrypted": part(flags=NO_FILM, special=40),
    "no-film-and-the-file-ends-early": part(flags=NO_FILM | ENDS_EARLY),
    "no-film-in-anything": part(
        flags=WILD | NO_FILM, items=b"".join(thing(i * 29 % 256, i * 7 % 64, i * 997 - 9999) for i in range(40))
    ),
    "name-of-hevc": part(codecs=(HEVC, AAC, AC3, EAC3), head=HEVC_MAIN_10, picture=HEVC_SETS),
    "name-of-dolby-vision": part(
        codecs=(HEVC, AAC, AC3, EAC3), head=HEVC_MAIN_10, picture=HEVC_SETS, flags=DOLBY, start=8 | 7 << 4 | 1 << 10
    ),
    "name-of-dolby-vision-alone": part(
        codecs=(HEVC, AAC, AC3, EAC3), head=HEVC_MAIN_10, picture=HEVC_SETS, flags=DOLBY, start=5 | 7 << 4
    ),
    "name-of-vp9": part(codecs=(VP9, AAC, AC3, EAC3)),
    "name-of-vp9-without-a-profile": part(codecs=(VP9, AAC, AC3, EAC3), error=1),
    "anything": part(flags=WILD, items=b"".join(thing(i * 29 % 256, i * 7 % 64, i * 997 - 9999) for i in range(40))),
    "nothing": part(items=b""),
}

for fuzzer, seeds in {"host": HOST, "fragments": FRAGMENTS, "keys": KEYS, "segment": SEGMENT}.items():
    folder = Path(sys.argv[1], fuzzer)
    folder.mkdir(parents=True, exist_ok=True)
    for name, seed in seeds.items():
        (folder / name).write_bytes(seed)
