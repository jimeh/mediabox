// Says what the edit list of an MP4 file did to the packets of a track. FFmpeg applies the list
// when it opens the file, and then frees it: it moves the times, and marks the packets that are
// only there for the decoder.
#include <libavformat/isom.h>
#include <libavutil/common.h>
#include <libavutil/mathematics.h>

#include "mediabox.h"

// How long each packet waits between decoding and showing, in the order of the index.
typedef struct Waits {
    const MOVStreamContext *sc;
    unsigned run, in_run; // there is one number for several packets
} Waits;

static int64_t next_wait(Waits *waits) {
    const MOVStreamContext *sc = waits->sc;
    if (!sc->ctts_count || waits->run >= sc->tts_count)
        return 0;
    const MOVTimeToSample *run = &sc->tts_data[waits->run];
    if (++waits->in_run >= run->count) {
        waits->run++;
        waits->in_run = 0;
    }
    return (int64_t)sc->dts_shift + run->offset;
}

Edits edits_read(const AVFormatContext *ic, AVStream *st) {
    Edits edits = {.hidden_from = INT64_MAX, .shown_from = INT64_MAX, .shown_to = INT64_MAX};
    const MOVStreamContext *sc = input_is(ic, "mov") ? st->priv_data : NULL;
    // Of a file in fragments, FFmpeg only takes the start from the list. Otherwise it has noted
    // which samples the list shows, and behind the last of these ranges is an empty one.
    if (!sc || !sc->index_ranges || fragments_possible(ic))
        return edits;
    // Of a sound, only edits.unclear counts, and its index can be very long.
    if (sc->elst_count < 2 && st->codecpar->codec_type != AVMEDIA_TYPE_VIDEO)
        return edits;
    int count = avformat_index_get_entries_count(st);
    bool goes_back = false, begun = false;
    int64_t closest = INT64_MAX;
    int64_t before = INT64_MIN, last = INT64_MIN;
    Waits waits = {.sc = sc};
    for (int i = 0; i < count; i++) {
        const AVIndexEntry *entry = avformat_index_get_entry(st, i);
        int64_t shown = av_sat_add64(entry->timestamp, next_wait(&waits));
        if (entry->flags & AVINDEX_DISCARD_FRAME) {
            edits.hides = true;
            edits.hidden_from = FFMIN(edits.hidden_from, shown);
        } else {
            edits.shown_from = FFMIN(edits.shown_from, shown);
            last = FFMAX(last, shown);
        }
        if (!i)
            edits.first = entry->timestamp;
        else if (!begun && entry->timestamp > before)
            closest = FFMIN(closest, av_sat_sub64(entry->timestamp, before));
        if (!begun)
            edits.decoded_from = entry->timestamp;
        begun |= !(entry->flags & AVINDEX_DISCARD_FRAME);
        goes_back |= entry->timestamp < before;
        before = entry->timestamp;
    }
    edits.hidden_steps = av_sat_sub64(edits.decoded_from, edits.first) / closest + 1;
    waits = (Waits){.sc = sc};
    for (int i = 0; i < count && edits.hides; i++) {
        const AVIndexEntry *entry = avformat_index_get_entry(st, i);
        int64_t shown = av_sat_add64(entry->timestamp, next_wait(&waits));
        if (shown > last)
            edits.shown_to = FFMIN(edits.shown_to, shown);
    }
    bool jumps = sc->index_ranges[0].end && sc->index_ranges[1].end;
    edits.unclear = sc->elst_count > 1 && (goes_back || (jumps && edits.hides));
    return edits;
}
