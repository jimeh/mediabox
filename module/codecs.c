// Names the codecs of a header, for a playlist and for browsers, as RFC 6381 and the standard of
// each codec say. A name has to fit to what the muxer writes about the track. It is made of
// numbers, and has no text of the file.
#include <stdio.h>
#include <string.h>

#include <libavformat/avio.h>
#include <libavformat/hevc.h>
#include <libavutil/bprint.h>
#include <libavutil/dovi_meta.h>
#include <libavutil/intreadwrite.h>
#include <libavutil/mem.h>

#include "mediabox.h"

// --- names that are made here, from bytes and numbers ---

enum {
    HVCC_MIN = 23,    // with the numbers of its parameter sets, and without the sets
    HVCC_PROFILE = 1, // where these are in it, the first with the tier
    HVCC_COMPATIBLE = 2,
    HVCC_CONSTRAINTS = 6,
    HVCC_LEVEL = 12,
    DOLBY_LEVEL_MAX = 13,
};

// Names HEVC after its description in MP4, see ISO 14496-15, E.3.
static void name_hevc(char *name, const uint8_t *hvcc, int size) {
    name[0] = '\0';
    if (size < HVCC_MIN || hvcc[0] != 1)
        return;
    int profile = hvcc[HVCC_PROFILE] & 31, level = hvcc[HVCC_LEVEL];
    if (!profile || !level)
        return; // the file does not say them
    static const char *const spaces[] = {"", "A", "B", "C"};
    uint32_t flags = AV_RB32(hvcc + HVCC_COMPATIBLE), reversed = 0;
    for (int i = 0; i < 32; i++)
        reversed |= (flags >> i & 1) << (31 - i);
    int length =
        snprintf(name, CODEC_NAME_MAX, "hvc1.%s%d.%X.%c%d", spaces[hvcc[HVCC_PROFILE] >> 6],
                 profile, (unsigned)reversed, hvcc[HVCC_PROFILE] & 32 ? 'H' : 'L', level);
    int last = HVCC_LEVEL - 1;
    while (last >= HVCC_CONSTRAINTS && !hvcc[last])
        last--;
    for (int i = HVCC_CONSTRAINTS; i <= last; i++)
        length += snprintf(name + length, CODEC_NAME_MAX - length, ".%X", hvcc[i]);
}

// Names Dolby Vision. What can also be played without it, as the codec below it, gets a name with
// how that looks. Other profiles get none.
static void name_dolby(CodecNames *names, bool is_av1, int profile, int level, int compatible) {
    bool fits = level >= 1 && level <= DOLBY_LEVEL_MAX;
    if (!is_av1 && profile == 5) { // the muxer calls it dvh1, and not hvc1
        names->codec[0] = '\0';
        if (fits)
            snprintf(names->codec, CODEC_NAME_MAX, "dvh1.05.%02d", level);
        return;
    }
    const char *brand = compatible == 1   ? "db1p"
                        : compatible == 2 ? "db2g"
                        : compatible == 4 ? "db4h"
                                          : NULL;
    if (fits && brand && names->codec[0] && profile == (is_av1 ? 10 : 8))
        snprintf(names->supplemental, CODEC_NAME_MAX, "%s.%02d.%02d/%s", is_av1 ? "dav1" : "dvh1",
                 profile, level, brand);
}

// Names HEVC after what the muxer writes about it. That is not always the header of the codec: in
// MPEG-TS, this has the sets of parameters as they are in the film.
static void name_hevc_track(char *name, const AVCodecParameters *par) {
    AVIOContext *to;
    if (avio_open_dyn_buf(&to) < 0)
        return;
    int err = ff_isom_write_hvcc(to, par->extradata, par->extradata_size, 0, NULL);
    uint8_t *hvcc;
    int size = avio_close_dyn_buf(to, &hvcc);
    if (err >= 0 && hvcc)
        name_hevc(name, hvcc, size);
    av_freep((void *)&hvcc);
}

// --- names of FFmpeg ---

// Whether the name of VP9 has the form vp09.PP.LL.DD, and a level. Each number has at least two
// characters, and one of a damaged file can have more or be negative.
static bool is_vp9(const char *name) {
    return strlen(name) == 13 && !strchr(name, '-') && memcmp(name + 8, "00", 2) != 0;
}

// Whether FFmpeg finds all parts of the name of this codec where the muxer finds them. Otherwise,
// it makes them up or leaves them out.
static bool is_described(const AVCodecParameters *par) {
    switch (par->codec_id) {
    case AV_CODEC_ID_H264:
        return par->extradata_size > 6;
    case AV_CODEC_ID_AAC:
        // Without a description, the muxer makes one from the first packet, which can only say
        // these.
        return par->extradata_size >= 2 ||
               (par->profile >= AV_PROFILE_AAC_MAIN && par->profile <= AV_PROFILE_AAC_LTP);
    case AV_CODEC_ID_VP9:
    case AV_CODEC_ID_AV1:
    case AV_CODEC_ID_AC3:
    case AV_CODEC_ID_EAC3:
        return true;
    default:
        return false;
    }
}

static void name_by_ffmpeg(char *name, const AVCodecParameters *par) {
    AVBPrint text;
    av_bprint_init_for_buffer(&text, name, CODEC_NAME_MAX);
    // Without a frame rate, like the muxer, which calculates a level of VP9 from it, too.
    int err = av_mime_codec_str(par, (AVRational){0}, &text);
    bool wrong = err < 0 || text.len >= CODEC_NAME_MAX ||
                 (par->codec_id == AV_CODEC_ID_VP9 && !is_vp9(name)) || !strcmp(name, "mp4a.40.0");
    if (wrong)
        name[0] = '\0';
}

CodecNames codecs_name(const AVCodecParameters *par) {
    CodecNames names = {0};
    if (par->codec_id == AV_CODEC_ID_HEVC)
        name_hevc_track(names.codec, par);
    else if (par->codec_id == AV_CODEC_ID_MP3) // the types of object that the muxer writes
        snprintf(names.codec, CODEC_NAME_MAX, "mp4a.%s", par->sample_rate > 24000 ? "6B" : "69");
    else if (par->codec_id == AV_CODEC_ID_OPUS)
        snprintf(names.codec, CODEC_NAME_MAX, "Opus");
    else if (par->codec_id == AV_CODEC_ID_FLAC)
        snprintf(names.codec, CODEC_NAME_MAX, "fLaC");
    else if (is_described(par))
        name_by_ffmpeg(names.codec, par);

    const AVPacketSideData *data = av_packet_side_data_get(
        par->coded_side_data, par->nb_coded_side_data, AV_PKT_DATA_DOVI_CONF);
    if (data && (par->codec_id == AV_CODEC_ID_HEVC || par->codec_id == AV_CODEC_ID_AV1)) {
        const AVDOVIDecoderConfigurationRecord *dolby = (const void *)data->data;
        name_dolby(&names, par->codec_id == AV_CODEC_ID_AV1, dolby->dv_profile, dolby->dv_level,
                   dolby->dv_bl_signal_compatibility_id);
    }
    return names;
}
