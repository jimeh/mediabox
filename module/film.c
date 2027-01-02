// The film of a file, and how the list of key frames counts its times.
#include <libavformat/internal.h>

#include "mediabox.h"

AVStream *film_choose(AVFormatContext *ic, int64_t wanted) {
    int count = (int)FFMIN(ic->nb_streams, MAX_STREAMS);
    int first = 0;
    if (wanted == NOT_SET)
        first = av_find_best_stream(ic, AVMEDIA_TYPE_VIDEO, -1, -1, NULL, 0);
    else if (wanted < 0 || wanted >= count)
        return NULL;
    else
        first = (int)wanted;
    if (first >= 0 && first < count && stream_is_moving(ic->streams[first]))
        return ic->streams[first];
    // FFmpeg can prefer a cover.
    for (int i = 0; wanted == NOT_SET && i < count; i++)
        if (stream_is_moving(ic->streams[i]))
            return ic->streams[i];
    return NULL;
}

int64_t film_origin(const AVFormatContext *ic) {
    // As in the facts, a time that is not known or that no fact can hold counts as 0.
    return ic->start_time >= -MOMENT_MAX && ic->start_time <= MOMENT_MAX ? ic->start_time : 0;
}

bool film_keys_shown(const AVFormatContext *ic) {
    return !input_is(ic, "mov") && !input_is(ic, "avi");
}

int64_t film_key_time(const AVFormatContext *ic, const AVPacket *packet) {
    return film_keys_shown(ic) && packet->pts != AV_NOPTS_VALUE ? packet->pts : packet->dts;
}

void film_empty_index(AVStream *st) {
    ffstream(st)->nb_index_entries = 0;
}
