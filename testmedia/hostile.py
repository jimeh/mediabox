"""Files of a few bytes that ask the reader for much work or memory. A large size is a hole, which takes no space on the disk."""

import struct
import zlib

from containers import box, element, replaced_boxes

INFINITE = b"\x18\x53\x80\x67\x01" + b"\xff" * 7  # a segment whose size is not known
MEGABYTE = 1 << 20


def head(kind, size):
    """The start of an element that claims this size."""
    return element(kind, b"")[:-8] + (1 << 56 | size).to_bytes(8, "big")


def number(n):
    return n.to_bytes(8, "big")


def words(*numbers):
    return struct.pack(f">{len(numbers)}I", *numbers)


FILE = element(0x1A45DFA3, [(0x4282, b"matroska"), (0x4287, number(4)), (0x4285, number(2))]) + INFINITE
INFO = element(0x1549A966, [(0x2AD7B1, number(1000000)), (0x4489, struct.pack(">d", 60000))])


def tracks(*more):
    return element(
        0x1654AE6B,
        [
            (
                0xAE,
                [
                    (0xD7, number(1)),
                    (0x73C5, number(1)),
                    (0x83, number(1)),
                    (0x86, b"V_VP9"),
                    (0xE0, [(0xB0, number(1280)), (0xBA, number(720))]),
                    *more,
                ],
            )
        ],
    )


def cluster(*blocks):
    return element(0x1F43B675, element(0xE7, number(0)) + b"".join(element(0xA3, b"\x81\0\0\x80" + b) for b in blocks))


FTYP = box(b"ftyp", b"isom\0\0\2\0isom")


def add(recipe, ff, picture, tmp, out):
    """Adds the recipes. Each function gives the content and, if it is larger, the size of the file."""

    def hostile(suffix):
        def wrap(f):
            def make():
                body, size = f()
                with open(out(f.__name__.replace("_", "-") + suffix), "wb") as file:
                    file.write(body)
                    file.truncate(max(size, len(body)))

            make.__name__ = f.__name__
            recipe(make)
            return f

        return wrap

    @hostile(".mkv")
    def tracks_of_500_megabytes():
        return FILE + INFO + head(0x1654AE6B, 500 * MEGABYTE), 600 * MEGABYTE

    @hostile(".mkv")
    def codec_data_of_500_megabytes():
        start = (
            head(0x1654AE6B, 501 * MEGABYTE)
            + head(0xAE, 500 * MEGABYTE + 100)
            + element(0xD7, number(1))
            + element(0x86, b"V_VP9")
        )
        return FILE + INFO + start + head(0x63A2, 500 * MEGABYTE), 600 * MEGABYTE

    @hostile(".mkv")
    def attachment_of_500_megabytes():
        start = head(0x1941A469, 500 * MEGABYTE) + head(0x61A7, 499 * MEGABYTE) + element(0x466E, b"a.ttf")
        return FILE + INFO + tracks() + start + head(0x465C, 498 * MEGABYTE), 600 * MEGABYTE

    @hostile(".mkv")
    def packet_of_500_megabytes():
        start = head(0x1F43B675, 501 * MEGABYTE) + element(0xE7, number(0)) + head(0xA3, 500 * MEGABYTE)
        return FILE + INFO + tracks() + start + b"\x81\0\0\x80", 600 * MEGABYTE

    @hostile(".mkv")
    def nothing_but_zeros():
        return FILE + INFO + tracks() + cluster(b"\1"), 600 * MEGABYTE

    @hostile(".mkv")
    def index_of_a_million():
        row = lambda i: element(0xBB, [(0xB3, number(i)), (0xB7, [(0xF7, number(1)), (0xF1, number(i))])])
        return FILE + INFO + tracks() + element(0x1C53BB6B, b"".join(map(row, range(1 << 20)))) + cluster(b"\1"), 0

    @hostile(".mkv")
    def tags_in_tags():
        size = len(head(0x67C8, 0))
        nested = b"".join(head(0x67C8, size * i) for i in reversed(range(100_000)))
        return FILE + INFO + tracks() + element(0x1254C367, [(0x7373, nested)]) + cluster(b"\1"), 0

    def unpacks_to_512_megabytes():
        z = zlib.compressobj(9)
        return b"".join(z.compress(bytes(MEGABYTE)) for _ in range(512)) + z.flush()

    @hostile(".mkv")
    def packed_packets():
        packed = unpacks_to_512_megabytes()
        return FILE + INFO + tracks((0x6D80, [(0x6240, [(0x5034, [(0x4254, number(0))])])])) + cluster(
            packed, packed
        ), 0

    @hostile(".mkv")
    def packed_codec_data():
        encoding = (0x6D80, [(0x6240, [(0x5032, number(2)), (0x5034, [(0x4254, number(0))])])])
        return FILE + INFO + tracks(encoding, (0x63A2, unpacks_to_512_megabytes())) + cluster(b"\1"), 0

    def small():
        ff(*picture(2, "320x180"), "-c:v", "libx264", "-preset", "veryfast", "-bf", 2, tmp("small.mp4"))
        with open(tmp("small.mp4"), "rb") as f:
            return f.read()

    def with_samples(n):
        d = small()
        for kind, table in (
            (b"stsz", (0, 1, n)),
            (b"stts", (0, 1, n, 1)),
            (b"ctts", (0, 1, n, 1)),
            (b"stsc", (0, 1, 1, n, 1)),
        ):
            d = replaced_boxes(d, kind, lambda _, table=table: words(*table))
        return d

    @hostile(".mp4")
    def four_billion_samples():
        return with_samples(0xFFFFFFF0), 0

    @hostile(".mp4")
    def fifty_million_samples():
        return with_samples(50_000_000), 0

    @hostile(".mp4")
    def sizes_missing():
        return replaced_boxes(small(), b"stsz", lambda _: words(0, 0, 0xFFFFFFF0)), 0

    @hostile(".mp4")
    def header_of_a_gigabyte():
        return FTYP + words(1 << 30) + b"moov" + words(108) + b"mvhd" + bytes(100), 1200 * MEGABYTE

    @hostile(".mp4")
    def tracks_in_tracks():
        return FTYP + box(b"moov", *(words(8 * i) + b"trak" for i in reversed(range(1, 20_001)))), 0

    @hostile(".mp4")
    def two_million_edits():
        n = 2_000_000
        return replaced_boxes(small(), b"edts", lambda _: box(b"elst", words(0, n), words(1, 0, 0x10000) * n)), 0

    @hostile(".mp4")
    def empty_fragments():
        empty = box(b"moof", box(b"mfhd", words(0, 1)), box(b"traf", box(b"tfhd", words(0x20000, 1))))
        return small() + empty * 300_000, 0
