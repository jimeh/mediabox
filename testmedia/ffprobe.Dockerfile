# The ffprobe that the facts are compared with: the same version of FFmpeg as in
# the module, built for the computer and with all its demuxers and decoders.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS build
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl gcc libc6-dev make xz-utils zlib1g-dev
RUN set -eux; cd /tmp; \
    curl -fsSL -o ffmpeg.tar.xz https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz; \
    echo "1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433  ffmpeg.tar.xz" | sha256sum -c -; \
    mkdir src; tar xf ffmpeg.tar.xz -C src --strip-components=1; cd src; \
    ./configure --disable-doc --disable-debug --disable-network --disable-autodetect --enable-zlib --disable-x86asm \
      --disable-encoders --disable-muxers --disable-filters --disable-devices --disable-ffmpeg --disable-ffplay \
      --extra-ldflags=-static; \
    make -j"${JOBS:-3}" ffprobe; strip ffprobe

FROM scratch
COPY --from=build /tmp/src/ffprobe /ffprobe
ENTRYPOINT ["/ffprobe"]
