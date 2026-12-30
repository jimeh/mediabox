"""Packs a folder into a .tar.gz or .zip file, for release-program.sh.

    python3 -I scripts/pack-program.py <archive> <time> <folder>

The same files and time, in seconds since 1970, give the same bytes: the names are
sorted, and nothing of the user, the folder or the clock gets into the archive.
"""

import gzip
import io
import sys
import tarfile
import time
import zipfile
from pathlib import Path


def pack_tar(archive, seconds, files):
    with (
        open(archive, "xb") as out,
        # Without a name, because its header would have that of the archive.
        gzip.GzipFile("", "wb", 9, out, seconds) as packed,
        tarfile.open(fileobj=packed, mode="w", format=tarfile.USTAR_FORMAT) as tar,
    ):
        for name, mode, data in files:
            entry = tarfile.TarInfo(name)
            entry.size, entry.mode, entry.mtime = len(data), mode, seconds
            tar.addfile(entry, io.BytesIO(data))


def pack_zip(archive, seconds, files):
    with zipfile.ZipFile(archive, "x", zipfile.ZIP_DEFLATED, compresslevel=9) as packed:
        for name, mode, data in files:
            entry = zipfile.ZipInfo(name, time.gmtime(seconds)[:6])
            entry.compress_type = zipfile.ZIP_DEFLATED
            entry.create_system = 3  # Unix, whose type and mode of a file follow
            entry.external_attr = (0o100000 | mode) << 16
            packed.writestr(entry, data)


def main():
    archive, seconds, folder = sys.argv[1], int(sys.argv[2]), Path(sys.argv[3])
    files = []
    for path in folder.rglob("*"):
        if path.is_file():
            mode = 0o755 if path.stat().st_mode & 0o100 else 0o644
            files.append((path.relative_to(folder).as_posix(), mode, path.read_bytes()))
    files.sort()
    pack = pack_zip if archive.endswith(".zip") else pack_tar
    pack(archive, seconds, files)


main()
