// Finds what only the packets of a film tell: that it has a key frame, and the facts that are in
// its first picture and not in the header of the file.
#include "mediabox.h"

enum { DECODES_MAX = 8 }; // per film, for the facts of the first picture

bool stream_is_moving(const AVStream *st) {
    return st->codecpar->codec_type == AVMEDIA_TYPE_VIDEO &&
           !(st->disposition & (AV_DISPOSITION_ATTACHED_PIC | AV_DISPOSITION_TIMED_THUMBNAILS));
}

static bool has_size(const AVStream *st) {
    return st->codecpar->width > 0 && st->codecpar->height > 0;
}

// HLG for older receivers has another transfer in its header, and only a message beside the
// pictures says HLG. The details of HDR10 can be there too.
static bool can_have_hidden_facts(const AVCodecParameters *par) {
    if (par->codec_id == AV_CODEC_ID_HEVC)
        return true;
    return par->codec_id == AV_CODEC_ID_H264 &&
           (par->color_primaries == AVCOL_PRI_BT2020 || par->color_trc == AVCOL_TRC_BT2020_10 ||
            par->color_trc == AVCOL_TRC_SMPTE2084 || par->color_trc == AVCOL_TRC_ARIB_STD_B67);
}

// FFmpeg looks at a film whose first picture comes late without decoding it.
static bool needs_picture(const AVStream *st, const StreamFacts *facts) {
    return !facts->undecodable &&
           (facts->wants_picture || !has_size(st) || st->codecpar->format == AV_PIX_FMT_NONE);
}

static bool needs_packets(const AVStream *st, const StreamFacts *facts) {
    return stream_is_moving(st) && (!facts->key_frame || needs_picture(st, facts));
}

static bool any_needs_packets(const AVFormatContext *ic, const StreamFacts *facts) {
    for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++)
        if (needs_packets(ic->streams[i], &facts[i]))
            return true;
    return false;
}

static void keep_facts(AVStream *st, StreamFacts *facts, const AVFrame *frame) {
    AVCodecParameters *par = st->codecpar;
    if (par->profile == AV_PROFILE_UNKNOWN)
        par->profile = facts->decoder->profile;
    if (par->level == AV_LEVEL_UNKNOWN)
        par->level = facts->decoder->level;
    if (!has_size(st)) {
        par->width = frame->width;
        par->height = frame->height;
    }
    if (par->format == AV_PIX_FMT_NONE)
        par->format = frame->format;
    if (par->color_trc == AVCOL_TRC_UNSPECIFIED || frame->color_trc == AVCOL_TRC_SMPTE2084 ||
        frame->color_trc == AVCOL_TRC_ARIB_STD_B67)
        par->color_trc = frame->color_trc;
    if (par->color_primaries == AVCOL_PRI_UNSPECIFIED)
        par->color_primaries = frame->color_primaries;
    if (par->color_space == AVCOL_SPC_UNSPECIFIED)
        par->color_space = frame->colorspace;
    if (par->color_range == AVCOL_RANGE_UNSPECIFIED)
        par->color_range = frame->color_range;

    const AVFrameSideData *side = NULL;
    side = av_frame_get_side_data(frame, AV_FRAME_DATA_MASTERING_DISPLAY_METADATA);
    if (side && side->size >= sizeof facts->mastering)
        facts->mastering = *(const AVMasteringDisplayMetadata *)side->data;
    side = av_frame_get_side_data(frame, AV_FRAME_DATA_CONTENT_LIGHT_LEVEL);
    if (side && side->size >= sizeof facts->light)
        facts->light = *(const AVContentLightMetadata *)side->data;
    if (av_frame_get_side_data(frame, AV_FRAME_DATA_DYNAMIC_HDR_PLUS))
        facts->hdr10_plus = true;
}

static int open_decoder(const AVStream *st, StreamFacts *facts) {
    const AVCodec *codec = avcodec_find_decoder(st->codecpar->codec_id);
    if (!codec)
        return AVERROR_DECODER_NOT_FOUND;
    facts->decoder = avcodec_alloc_context3(codec);
    if (!facts->decoder)
        return AVERROR(ENOMEM);
    int err = avcodec_parameters_to_context(facts->decoder, st->codecpar);
    facts->decoder->skip_loop_filter = AVDISCARD_ALL;
    return err < 0 ? err : avcodec_open2(facts->decoder, codec, NULL);
}

// Decodes one key frame. The end of the input after it makes the decoder give the picture at once.
static int decode(StreamFacts *facts, const AVPacket *packet, AVFrame *frame) {
    int err = avcodec_send_packet(facts->decoder, packet);
    if (err >= 0)
        err = avcodec_send_packet(facts->decoder, NULL);
    if (err >= 0)
        err = avcodec_receive_frame(facts->decoder, frame);
    avcodec_flush_buffers(facts->decoder);
    return err;
}

static void try_picture(AVStream *st, StreamFacts *facts, const AVPacket *packet, AVFrame *frame) {
    if (++facts->decodes > DECODES_MAX) {
        facts->wants_picture = false;
        facts->undecodable |= has_size(st);
    }
    if (!needs_picture(st, facts))
        return;
    int err = facts->decoder ? 0 : open_decoder(st, facts);
    if (err < 0)
        facts->undecodable = true;
    else
        err = decode(facts, packet, frame);
    if (err == AVERROR(ENOMEM))
        log_warning("Not enough memory to decode a picture, so its facts are unknown");
    // The decoder of AV1 says ENOSYS, because it needs the hardware of a graphics card.
    if (err == AVERROR(ENOMEM) || err == AVERROR(ENOSYS))
        facts->undecodable = true;
    if (err >= 0)
        keep_facts(st, facts, frame);
    if (err >= 0 || facts->undecodable) {
        facts->wants_picture = false;
        avcodec_free_context(&facts->decoder);
    }
    av_frame_unref(frame);
}

int picture_read(AVStream *st, StreamFacts *facts, const AVPacket *packet) {
    facts->wants_picture = can_have_hidden_facts(st->codecpar);
    AVFrame *frame = av_frame_alloc();
    if (!frame)
        return AVERROR(ENOMEM);
    try_picture(st, facts, packet, frame);
    avcodec_free_context(&facts->decoder);
    av_frame_free(&frame);
    return 0;
}

int pictures_read(AVFormatContext *ic, StreamFacts *facts, bool *read_to_end) {
    for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++) {
        const AVStream *st = ic->streams[i];
        facts[i].wants_picture = stream_is_moving(st) && can_have_hidden_facts(st->codecpar);
        if (st->attached_pic.size > 0)
            facts[i].key_frame = true;
    }
    AVPacket *packet = av_packet_alloc();
    AVFrame *frame = av_frame_alloc();
    if (!packet || !frame)
        return AVERROR(ENOMEM);

    int err = 0;
    while (err >= 0 && any_needs_packets(ic, facts)) {
        err = av_read_frame(ic, packet);
        if (err < 0)
            break;
        int index = packet->stream_index;
        if (index < MAX_STREAMS && packet->flags & AV_PKT_FLAG_KEY &&
            stream_is_moving(ic->streams[index])) {
            facts[index].key_frame = true;
            if (facts[index].start == AV_NOPTS_VALUE)
                facts[index].start = packet->pts;
            try_picture(ic->streams[index], &facts[index], packet, frame);
        }
        av_packet_unref(packet);
    }
    *read_to_end = err == AVERROR_EOF && input_complete();
    for (int i = 0; i < MAX_STREAMS; i++)
        avcodec_free_context(&facts[i].decoder);
    av_frame_free(&frame);
    av_packet_free(&packet);
    log_read_error(err);
    return 0;
}
