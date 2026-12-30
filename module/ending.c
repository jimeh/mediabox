// Finds where the streams of a Matroska file end. Its header only has the duration of the whole
// file, and sound can go on for long after the last picture.
#include "mediabox.h"

// Later than any time in a file, but not where FFmpeg keeps its own marks.
#define LATE (INT64_MAX / 4)

static int find_film(const AVFormatContext *ic) {
    for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++)
        if (stream_is_moving(ic->streams[i]))
            return (int)i;
    return -1;
}

// Goes to the last key frame that the index has. False if there is none, or if the rest of the
// file is more than may be read.
static bool seek_last_key_frame(AVFormatContext *ic, int index) {
    AVStream *st = ic->streams[index];
    // On a seek to the last entry, FFmpeg reads on to the end to look for later ones. So there is
    // always one more. The first seek only makes FFmpeg read the index of the file.
    if (av_add_index_entry(st, input_size(), LATE, 0, 0, AVINDEX_KEYFRAME) < 0 ||
        av_seek_frame(ic, index, 0, AVSEEK_FLAG_BACKWARD) < 0)
        return false;
    int last = av_index_search_timestamp(st, LATE - 1, AVSEEK_FLAG_BACKWARD);
    const AVIndexEntry *entry = last >= 0 ? avformat_index_get_entry(st, last) : NULL;
    return entry && entry->pos >= 0 && entry->pos < input_size() &&
           input_can_read(input_size() - entry->pos) &&
           av_seek_frame(ic, index, entry->timestamp, AVSEEK_FLAG_BACKWARD) >= 0;
}

static int64_t packet_end_us(const AVStream *st, const AVPacket *packet) {
    int64_t duration = FFMAX(packet->duration, 0);
    if (!duration && stream_is_moving(st) && st->avg_frame_rate.num > 0)
        duration = av_rescale_q(1, av_inv_q(st->avg_frame_rate), st->time_base);
    return av_rescale_q(av_sat_add64(packet->pts, duration), st->time_base, AV_TIME_BASE_Q);
}

int ending_read(AVFormatContext *ic, StreamFacts *facts) {
    int film = find_film(ic);
    if (film < 0)
        return 0;
    input_reset(ic);
    if (!seek_last_key_frame(ic, film) || !input_complete())
        return 0;

    int64_t ends[MAX_STREAMS];
    for (int i = 0; i < MAX_STREAMS; i++)
        ends[i] = AV_NOPTS_VALUE; // the smallest number
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    int err = 0;
    while ((err = av_read_frame(ic, packet)) >= 0) {
        int index = packet->stream_index;
        if (index < MAX_STREAMS && packet->pts != AV_NOPTS_VALUE)
            ends[index] = FFMAX(ends[index], packet_end_us(ic->streams[index], packet));
        av_packet_unref(packet);
    }
    av_packet_free(&packet);
    if (err == AVERROR(ENOMEM))
        return err;
    if (err == AVERROR_EOF && input_complete())
        for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++) {
            enum AVMediaType type = ic->streams[i]->codecpar->codec_type;
            if (type == AVMEDIA_TYPE_VIDEO || type == AVMEDIA_TYPE_AUDIO)
                facts[i].end_us = ends[i];
        }
    return 0;
}
