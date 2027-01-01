"""Reads and writes just enough of Matroska, Ogg, MPEG-TS and MP4 to make files that ordinary programs do not make."""

import struct
from pathlib import Path

# --- Matroska ---

EBML, SEGMENT, SEEKHEAD, SEEK, INFO, TRACKS, CLUSTER, CUES = (
    0x1A45DFA3,
    0x18538067,
    0x114D9B74,
    0x4DBB,
    0x1549A966,
    0x1654AE6B,
    0x1F43B675,
    0x1C53BB6B,
)
CHAPTERS, TAGS = 0x1043A770, 0x1254C367
TRACK, VIDEO, COLOUR = 0xAE, 0xE0, 0x55B0
CODEC_PRIVATE, DEFAULT_DURATION, MASTERING, MAX_CLL, MAX_FALL = 0x63A2, 0x23E383, 0x55D0, 0x55BC, 0x55BD
NESTED = {TRACKS, TRACK, VIDEO, COLOUR}


def _id(d, o):
    n = next(i for i in range(4) if d[o] & 0x80 >> i) + 1
    return int.from_bytes(d[o : o + n], "big"), o + n


def _size(d, o):
    n = next(i for i in range(8) if d[o] & 0x80 >> i) + 1
    return int.from_bytes(d[o : o + n], "big") & (1 << 7 * n) - 1, o + n


def _elements(d, o=0, end=None):
    end = len(d) if end is None else end
    while o < end:
        kind, o = _id(d, o)
        size, o = _size(d, o)
        if kind not in (0xBF, 0xEC):  # a checksum, which would be wrong afterwards, and empty space
            yield kind, o, o + size
        o += size


def element(kind, body):
    """An element with its content, which can be a list of elements. Its size always takes 8 bytes."""
    if isinstance(body, list):
        body = b"".join(element(k, b) for k, b in body)
    return kind.to_bytes((kind.bit_length() + 7) // 8, "big") + (1 << 56 | len(body)).to_bytes(8, "big") + body


def _tree(d, kind, o, end):
    return [(k, _tree(d, k, a, b)) for k, a, b in _elements(d, o, end)] if kind in NESTED else d[o:end]


def _uint(n):
    return n.to_bytes(8, "big")


class Block:
    """One block. It has more than one frame if it uses lacing."""

    def __init__(self, track, time, key, frames):
        self.track, self.time, self.key, self.frames = track, time, key, frames


class Matroska:
    """A file with 1 ms as the unit of its times. The blocks can be changed and moved before it is written again."""

    def __init__(self, path):
        d = Path(path).read_bytes()
        self.blocks, self.chapters, self.tags = [], None, None
        for kind, o, end in _elements(d):
            if kind == EBML:
                self.head = d[o:end]
            if kind != SEGMENT:
                continue
            for k, a, b in _elements(d, o, end):
                if k == INFO:
                    self.info = [(i, d[p:q]) for i, p, q in _elements(d, a, b)]
                elif k == TRACKS:
                    self.tracks = _tree(d, k, a, b)
                elif k == CHAPTERS:
                    self.chapters = d[a:b]
                elif k == CLUSTER:
                    self._cluster(d, a, b)

    def _cluster(self, d, o, end):
        base = 0
        for k, a, b in _elements(d, o, end):
            if k == 0xE7:
                base = int.from_bytes(d[a:b], "big")
            elif k == 0xA3:
                self._block(d, a, b, base, None)
            elif k == 0xA0:  # a group, whose block is a key frame if it refers to no other
                inside = list(_elements(d, a, b))
                x = next((p, q) for i, p, q in inside if i == 0xA1)
                self._block(d, *x, base, all(i != 0xFB for i, _, _ in inside))

    def _block(self, d, o, end, base, key):
        track, o = _size(d, o)
        time, flags = struct.unpack(">hB", d[o : o + 3])
        assert not flags & 6, "the source uses lacing"
        self.blocks.append(Block(track, base + time, bool(flags & 0x80) if key is None else key, [d[o + 3 : end]]))

    def track(self, n):
        """The elements of track n, counted from 1, as a list that can be changed."""
        return self.tracks[n - 1][1]

    def of(self, n):
        return [b for b in self.blocks if b.track == n]

    def write(self, path, seconds_per_cluster=2, cues=lambda rows: rows, cues_first=False):
        """The index has the time and the cluster of each key frame of track 1, or what cues() makes of that list. An
        empty one is left out. It comes after the clusters unless cues_first is set."""
        clusters, rows = [], []
        for b in self.blocks:
            c = clusters[-1] if clusters else None
            if not c or (b.track == 1 and b.key) or abs(b.time - c[0].time) > seconds_per_cluster * 1000:
                clusters.append([b])
            else:
                c.append(b)
        body = []
        for c in clusters:
            base = min(b.time for b in c)
            body.append(element(CLUSTER, element(0xE7, _uint(base)) + b"".join(self._simple(b, base) for b in c)))
            rows += [(b.time, len(body) - 1) for b in c if b.track == 1 and b.key]
        parts = [(INFO, element(INFO, self.info)), (TRACKS, element(TRACKS, self.tracks))]
        if self.chapters:
            parts.append((CHAPTERS, element(CHAPTERS, self.chapters)))
        if self.tags:
            parts.append((TAGS, element(TAGS, self.tags)))
        seek = lambda places: element(
            SEEKHEAD, [(SEEK, [(0x53AB, k.to_bytes(4, "big")), (0x53AC, _uint(at))]) for k, at in places]
        )
        rows = cues(rows)
        index = lambda starts: (
            element(
                CUES, [(0xBB, [(0xB3, _uint(t)), (0xB7, [(0xF7, b"\1"), (0xF1, _uint(starts[i]))])]) for t, i in rows]
            )
            if rows
            else b""
        )
        at, places = len(seek([(k, 0) for k, _ in parts] + [(CUES, 0)] * bool(rows))), []
        for k, x in parts:
            places.append((k, at))
            at += len(x)
        first = at
        if cues_first:
            at += len(index([0] * len(body)))
        starts = []
        for x in body:
            starts.append(at)
            at += len(x)
        if rows:
            places.append((CUES, first if cues_first else at))
        content = [index(starts), *body] if cues_first else [*body, index(starts)]
        everything = seek(places) + b"".join(x for _, x in parts) + b"".join(content)
        Path(path).write_bytes(element(EBML, self.head) + element(SEGMENT, everything))

    @staticmethod
    def _simple(b, base):
        more = b""
        if len(b.frames) > 1:  # Xiph lacing: the size of each frame but the last
            more = bytes([len(b.frames) - 1]) + b"".join(
                b"\xff" * (len(f) // 255) + bytes([len(f) % 255]) for f in b.frames[:-1]
            )
        flags = (0x80 if b.key else 0) | (2 if more else 0)
        return element(
            0xA3,
            (0x80 | b.track).to_bytes(1, "big") + struct.pack(">hB", b.time - base, flags) + more + b"".join(b.frames),
        )


def without(elements, *kinds):
    """The elements without some kinds, also inside of others."""
    return [(k, without(b, *kinds) if isinstance(b, list) else b) for k, b in elements if k not in kinds]


def replaced(elements, kind, body):
    return [(k, body if k == kind else b) for k, b in elements]


def private(elements):
    return next(b for k, b in elements if k == CODEC_PRIVATE)


# --- MP4 ---


def boxes(d, o=0, end=None):
    """Each box as its type, the start of the box, the start of its content and its end."""
    end = len(d) if end is None else end
    while o + 8 <= end:
        size = int.from_bytes(d[o : o + 4], "big")
        head = 8
        if size == 1:
            size, head = int.from_bytes(d[o + 8 : o + 16], "big"), 16
        yield bytes(d[o + 4 : o + 8]), o, o + head, o + size
        o += size


def boxes_of_file(f):
    """Each box of an open file as its type and size, without reading what is in it."""
    while head := f.read(8):
        size = int.from_bytes(head[:4], "big")
        assert size >= 8
        yield head[4:], size
        f.seek(size - 8, 1)


def box(kind, *body):
    body = b"".join(body)
    return struct.pack(">I", len(body) + 8) + kind + body


def replaced_boxes(d, kind, change):
    """The boxes again, where change(content) gives the content of each box of one kind, also inside of others."""
    done = b""
    for k, _, a, b in boxes(d):
        if k == kind:
            done += box(k, change(d[a:b]))
        elif k in (b"moov", b"trak", b"mdia", b"minf", b"stbl", b"edts", b"udta"):
            done += box(k, replaced_boxes(d[a:b], kind, change))
        else:
            done += box(k, d[a:b])
    return done


# --- MPEG-TS and M2TS ---


class TransportStream:
    """The packets of 188 bytes, whose times, clocks and contents can be changed."""

    def __init__(self, path):
        d = Path(path).read_bytes()
        self.extra = 0 if d[0] == 0x47 else 4  # M2TS has 4 bytes before each packet
        size = 188 + self.extra
        self.packets = [bytearray(d[o : o + size]) for o in range(0, len(d), size)]

    def pid(self, p):
        return int.from_bytes(p[self.extra + 1 : self.extra + 3], "big") & 0x1FFF

    def payload(self, p):
        """Where the payload starts."""
        flags = p[self.extra + 3]
        return self.extra + 4 + (p[self.extra + 4] + 1 if flags & 0x20 else 0) if flags & 0x10 else len(p)

    def starts(self, pid):
        """The packets in which a picture or some sound of a track starts, with its two times."""
        for p in self.packets:
            if self.pid(p) == pid and p[self.extra + 1] & 0x40:
                o = self.payload(p) + 7
                pts = _time(p, o + 2)
                yield p, pts, _time(p, o + 7) if p[o] & 0x40 else pts

    def set_times(self, p, pts, dts):
        o = self.payload(p) + 7
        _set_time(p, o + 2, pts)
        if p[o] & 0x40:
            _set_time(p, o + 7, dts)

    def move_clock(self, pid, ticks):
        for p in self.packets:
            if self.pid(p) == pid and p[self.extra + 3] & 0x20 and p[self.extra + 4] and p[self.extra + 5] & 0x10:
                o = self.extra + 6
                x = int.from_bytes(p[o : o + 6], "big")
                p[o : o + 6] = ((x >> 15) + ticks << 15 | x & 0x7FFF).to_bytes(6, "big")

    def write(self, path):
        Path(path).write_bytes(b"".join(self.packets))


def _time(p, o):
    return (p[o] >> 1 & 7) << 30 | p[o + 1] << 22 | p[o + 2] >> 1 << 15 | p[o + 3] << 7 | p[o + 4] >> 1


def _set_time(p, o, t):
    p[o : o + 5] = bytes([p[o] & 0xF1 | t >> 30 << 1, t >> 22 & 255, t >> 14 & 254 | 1, t >> 7 & 255, t << 1 & 254 | 1])


# --- AVI ---


class Avi:
    """The chunks of an AVI file, which can be changed. The index is made again."""

    def __init__(self, path):
        d = Path(path).read_bytes()
        self.lists, self.chunks = [], []
        o = 12
        while o + 8 <= len(d):
            size = struct.unpack("<I", d[o + 4 : o + 8])[0]
            if d[o : o + 4] == b"LIST" and d[o + 8 : o + 12] == b"movi":
                a = o + 12
                while a + 8 <= o + 8 + size:
                    n = struct.unpack("<I", d[a + 4 : a + 8])[0]
                    self.chunks.append([d[a : a + 4], d[a + 8 : a + 8 + n]])
                    a += 8 + n + (n & 1)
            elif d[o : o + 4] == b"idx1":
                self.keys = [struct.unpack("<I", d[i : i + 4])[0] for i in range(o + 12, o + 8 + size, 16)]
            else:
                self.lists.append(d[o : o + 8 + size + (size & 1)])
            o += 8 + size + (size & 1)

    def write(self, path, listed=None, change=None):
        """With listed, only so many of the first chunks are in the index. change(entries, keys) can change the entries,
        which are lists of the kind, the flags, the place and the length. keys has the numbers of the film's key frames."""
        movi, entries = b"movi", []
        for (kind, data), key in zip(self.chunks, self.keys, strict=True):
            entries.append([kind, key, len(movi), len(data)])
            movi += kind + struct.pack("<I", len(data)) + data + b"\0" * (len(data) & 1)
        if change:
            change(entries, [i for i, (kind, key, *_) in enumerate(entries) if kind == b"00dc" and key == 0x10])
        index = b"".join(struct.pack("<4sIII", *e) for e in entries[:listed])
        body = (
            b"AVI "
            + b"".join(self.lists)
            + b"LIST"
            + struct.pack("<I", len(movi))
            + movi
            + b"idx1"
            + struct.pack("<I", len(index))
            + index
        )
        Path(path).write_bytes(b"RIFF" + struct.pack("<I", len(body)) + body)


# --- Ogg ---


def _crc_table():
    for i in range(256):
        x = i << 24
        for _ in range(8):
            x = (x << 1 ^ (0x04C11DB7 if x & 1 << 31 else 0)) & 0xFFFFFFFF
        yield x


CRC = list(_crc_table())


class Ogg:
    """Writes pages with the positions that it is given."""

    def __init__(self):
        self.out, self.pages = b"", {}

    def page(self, serial, position, packets, flags=0):
        sizes = b"".join(b"\xff" * (len(p) // 255) + bytes([len(p) % 255]) for p in packets)
        body = b"".join(packets)
        n, cut = self.pages.get(serial, 0), 0
        while True:  # a page has at most 255 sizes, so a large packet goes on in the next page
            part, sizes = sizes[:255], sizes[255:]
            size = sum(part)
            more = (1 if cut else 0) | flags
            at = -1 if sizes else position
            head = b"OggS\0" + bytes([more]) + struct.pack("<qIII", at, serial, n, 0) + bytes([len(part)]) + part
            data, x = head + body[cut : cut + size], 0
            for b in data:
                x = (x << 8 ^ CRC[x >> 24 ^ b]) & 0xFFFFFFFF
            self.out += data[:22] + struct.pack("<I", x) + data[26:]
            n, cut = n + 1, cut + size
            if not sizes:
                break
        self.pages[serial] = n

    def page_of(self, *a):
        """The same, but returned and not added."""
        before, self.out = self.out, b""
        self.page(*a)
        page, self.out = self.out, before
        return page
