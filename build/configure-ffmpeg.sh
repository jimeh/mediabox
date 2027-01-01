#!/usr/bin/env bash
# Configures FFmpeg for WebAssembly in the current directory, with only what reading files and
# copying parts of them to MP4 needs: no encoder, protocol or device, and no other muxer.
#   configure-ffmpeg.sh <source of FFmpeg> <directory of the build>
set -euo pipefail
source=$1 work=$2

join() {
  local IFS=,
  echo "$*"
}

demuxers=(
  aac ac3 asf avi dts dtshd dv eac3 flac flv h264 hevc ivf loas m4v matroska mov mp3 mpegps mpegts
  mpegvideo mxf nut obu ogg rm spdif truehd vc1 w64 wav wtv
)
video_decoders=(
  av1 dnxhd dvvideo flv h263 h264 hevc mjpeg mpeg1video mpeg2video mpeg4 msmpeg4v1 msmpeg4v2
  msmpeg4v3 prores rv10 rv20 rv30 rv40 theora vc1 vp6 vp6f vp8 vp9 wmv1 wmv2 wmv3
)
audio_decoders=(
  aac aac_latm ac3 adpcm_ima_wav adpcm_ms alac cook dca eac3 flac mlp mp1 mp2 mp3 opus pcm_alaw
  pcm_bluray pcm_dvd pcm_f32le pcm_mulaw pcm_s16be pcm_s16le pcm_s24be pcm_s24le pcm_s32le pcm_u8
  ra_144 ra_288 sipr truehd vorbis wmalossless wmapro wmav1 wmav2
)
parsers=(
  aac aac_latm ac3 av1 cook dca dnxhd dvbsub dvd_nav dvdsub flac h263 h264 hdmv_pgs_sub hevc mjpeg
  mlp mpeg4video mpegaudio mpegvideo opus prores rv34 sipr vc1 vorbis vp8 vp9
)

emulated=(process-clocks signal getpid mman)
defines=(PROCESS_CLOCKS SIGNAL GETPID MMAN)
target=--target=wasm32-wasip1
sdk=/opt/wasi-sdk/bin

"$source/configure" --prefix=/nowhere --enable-cross-compile --target-os=none --arch=wasm32 \
  --cc=$sdk/clang --ld=$sdk/clang --ar=$sdk/llvm-ar --ranlib=$sdk/llvm-ranlib --nm=$sdk/llvm-nm \
  --extra-cflags="$target ${defines[*]/#/-D_WASI_EMULATED_} -I$work/zlib -ffile-prefix-map=$work=/build" \
  --extra-ldflags="$target -L$work/zlib ${emulated[*]/#/-lwasi-emulated-}" \
  --optflags=-O3 --disable-asm --disable-debug --disable-pthreads --disable-network \
  --disable-everything --disable-autodetect --disable-programs --disable-doc \
  --disable-avdevice --disable-avfilter --disable-swscale --disable-swresample --enable-zlib \
  --enable-demuxer="$(join "${demuxers[@]}")" \
  --enable-decoder="$(join "${video_decoders[@]}" "${audio_decoders[@]}")" \
  --enable-parser="$(join "${parsers[@]}")" --enable-bsf=extract_extradata \
  --enable-muxer=mp4 \
  >configure.txt 2>&1 || {
    tail -n 30 configure.txt ffbuild/config.log
    exit 1
  }

# Nothing under the GPL, under version 3 of a license, or that may not be given away.
grep --quiet '^License: LGPL version 2.1 or later$' configure.txt
for option in GPL GPLV3 LGPLV3 VERSION3 NONFREE; do
  grep --quiet "^#define CONFIG_$option 0$" config.h
done
