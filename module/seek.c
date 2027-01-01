// Goes to a key frame of a film without an index of the file, because the host knows its place from
// the list of key frames. That is faster, and also works for a file that has none or a wrong one.
#include <limits.h>

#include "mediabox.h"

static bool is_set(KeyPlace key) {
    return key.time != NOT_SET && key.position >= 0;
}

static int seek(AVFormatContext *ic, int film, int64_t time) {
    return av_seek_frame(ic, film, time, AVSEEK_FLAG_BACKWARD);
}

// FFmpeg gets an index with nothing but this key frame. On a seek to the last entry it reads on to
// the end of the file to look for later ones, so there is one more.
static int seek_cluster(AVFormatContext *ic, int film, KeyPlace key) {
    AVStream *st = ic->streams[film];
    ic->flags |= AVFMT_FLAG_IGNIDX; // an index behind the clusters, which FFmpeg reads at a seek
    film_empty_index(st);
    if (key.time >= LATE ||
        av_add_index_entry(st, key.position, key.time, 0, 0, AVINDEX_KEYFRAME) < 0 ||
        av_add_index_entry(st, input_size(), LATE, 0, 0, AVINDEX_KEYFRAME) < 0)
        return AVERROR_INVALIDDATA;
    return seek(ic, film, key.time);
}

static int seek_sample(AVFormatContext *ic, int film, KeyPlace key) {
    return seek(ic, film, fragments_seek_time(ic->streams[film], key.time));
}

int seek_open(AVFormatContext **ic, uint64_t extension) {
    int err = input_open(ic, extension);
    if (err < 0)
        return err;
    // Reading through what another track needs would be reading it twice.
    if (input_is(*ic, "mov"))
        input_expect_jumps(*ic);
    return avformat_find_stream_info(*ic, NULL);
}

int seek_start(AVFormatContext **ic, uint64_t extension) {
    enum AVDiscard discard[MAX_STREAMS];
    unsigned count = FFMIN((*ic)->nb_streams, MAX_STREAMS);
    for (unsigned i = 0; i < count; i++)
        discard[i] = (*ic)->streams[i]->discard;
    input_close(ic);
    int err = seek_open(ic, extension);
    if (err < 0)
        return err;
    for (unsigned i = 0; i < (*ic)->nb_streams; i++)
        (*ic)->streams[i]->discard = i < count ? discard[i] : AVDISCARD_ALL;
    // The caller has more about each of them.
    return (*ic)->nb_streams < count ? AVERROR_INVALIDDATA : 0;
}

// Reads the heads of all fragments, as for the list of key frames.
static int seek_all_fragments(AVFormatContext **ic, uint64_t extension, int film, KeyPlace key) {
    int err = seek_start(ic, extension);
    if (err < 0)
        return err;
    enum AVDiscard discard[MAX_STREAMS];
    unsigned count = FFMIN((*ic)->nb_streams, MAX_STREAMS);
    for (unsigned i = 0; i < count; i++)
        discard[i] = (*ic)->streams[i]->discard;
    (*ic)->max_index_size = INT_MAX;
    for (unsigned i = 0; i < (*ic)->nb_streams; i++)
        (*ic)->streams[i]->discard = AVDISCARD_ALL;
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    bool all = fragments_read_heads(*ic, (*ic)->streams[film], packet, &err);
    av_packet_free(&packet);
    for (unsigned i = 0; i < count; i++)
        (*ic)->streams[i]->discard = discard[i];
    if (!all)
        return err == AVERROR(ENOMEM) ? err : AVERROR_INVALIDDATA;
    return seek_sample(*ic, film, key);
}

static int seek_fragment(AVFormatContext **ic, uint64_t extension, int film, KeyPlace key,
                         bool *moved) {
    // The header of the film can have the first samples.
    if (key.fragment < 0)
        return seek_sample(*ic, film, key);
    switch (fragments_go_to(*ic, key.fragment)) {
    case JUMP_NOT_NEEDED:
        *moved = false;
        return 0;
    case JUMP_DONE:
        return 0;
    case JUMP_WITHOUT_TIME:
        return seek_all_fragments(ic, extension, film, key);
    case JUMP_NOWHERE:
        break;
    }
    return AVERROR_INVALIDDATA;
}

static int seek_known(AVFormatContext **ic, uint64_t extension, int film, KeyPlace key,
                      bool *moved) {
    if (input_is(*ic, "mov"))
        return seek_fragment(ic, extension, film, key, moved);
    if (input_is(*ic, "matroska"))
        return seek_cluster(*ic, film, key);
    // The clock of these can start again, so a time alone is no place.
    if ((*ic)->iformat->flags & (AVFMT_TS_DISCONT | AVFMT_GENERIC_INDEX))
        return av_seek_frame(*ic, film, key.position, AVSEEK_FLAG_BYTE);
    return seek(*ic, film, key.time);
}

int seek_to(AVFormatContext **ic, uint64_t extension, int film, KeyPlace begin, KeyPlace from) {
    // The header has the place of every sample, so the sound is found wherever it is.
    bool sampled = input_is(*ic, "mov") && !fragments_possible(*ic);
    if (!is_set(sampled ? from : begin))
        return 0;
    bool moved = true;
    int err =
        sampled ? seek_sample(*ic, film, from) : seek_known(ic, extension, film, begin, &moved);
    return err < 0 ? err : moved;
}
