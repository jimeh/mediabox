# The programs that make the files, and strace, which shows what the native
# program does. None of them runs outside of this image, or with a network.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS x264
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl gcc libc6-dev make
# Version 148. Up to 150, x264 made 4:4:4 video that needs a correction.
RUN set -eux; cd /tmp; \
    curl -fsSL -o x264.tgz "https://archive.debian.org/debian/pool/main/x/x264/x264_0.148.2748%2Bgit97eaef2.orig.tar.gz"; \
    echo "9121b8701d317f71bcea0ff021bd19e33337e78958c145f57f234d1b047106ee  x264.tgz" | sha256sum -c -; \
    mkdir src; tar xf x264.tgz -C src --strip-components=1; cd src; \
    ./configure --disable-asm --disable-avs --disable-swscale --disable-lavf --disable-ffms --disable-gpac --disable-lsmash; \
    make -j4 x264; cp x264 /usr/local/bin/x264-148

FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl python3 strace xz-utils \
    && rm -rf /var/lib/apt/lists/*
RUN set -eux; cd /tmp; \
    curl -fsSL -o ffmpeg.txz https://github.com/jellyfin/jellyfin-ffmpeg/releases/download/v8.1.3-2/jellyfin-ffmpeg_8.1.3-2_portable_linux64-gpl.tar.xz; \
    echo "1df84d04c4322902dba81c290508cdf3d89524d210b9fe03154bea6c4e3bfbb6  ffmpeg.txz" | sha256sum -c -; \
    tar xf ffmpeg.txz -C /usr/local/bin ffmpeg ffprobe; rm ffmpeg.txz
COPY --from=x264 /usr/local/bin/x264-148 /usr/local/bin/
