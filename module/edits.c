// Says what the edit list of an MP4 file did to the packets of a track. FFmpeg applies the list
// when it opens the file, and then frees it: it moves the times, and marks the packets that are
// only there for the decoder.
#include <stdlib.h>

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

// The times of the packets that are hidden at the start, sorted.
static int64_t decoded[EDITS_HIDDEN_MAX], shown[EDITS_HIDDEN_MAX];

static void add_hidden(int64_t *times, int *count, int64_t time) {
    if (*count < EDITS_HIDDEN_MAX)
        times[*count] = time;
    *count = FFMIN(*count, EDITS_HIDDEN_MAX) + 1;
}

static int compare_times(const void *a, const void *b) {
    return FFDIFFSIGN(*(const int64_t *)a, *(const int64_t *)b);
}

static int count_before(const int64_t *times, int count, int64_t time) {
    int low = 0, high = FFMIN(count, EDITS_HIDDEN_MAX);
    while (low < high) {
        int middle = (low + high) / 2;
        if (times[middle] < time)
            low = middle + 1;
        else
            high = middle;
    }
    return low;
}

int edits_decoded_before(const Edits *edits, int64_t time) {
    return count_before(decoded, edits->decoded_before, time);
}

int edits_shown_before(const Edits *edits, int64_t time) {
    return count_before(shown, edits->shown_before, time);
}

Edits edits_read(const AVFormatContext *ic, AVStream *st) {
    Edits edits = {.shown_from = INT64_MAX, .shown_next = INT64_MAX, .shown_to = INT64_MAX};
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
    int64_t before = INT64_MIN, last = INT64_MIN;
    Waits waits = {.sc = sc};
    for (int i = 0; i < count; i++) {
        const AVIndexEntry *entry = avformat_index_get_entry(st, i);
        int64_t time = av_sat_add64(entry->timestamp, next_wait(&waits));
        if (entry->flags & AVINDEX_DISCARD_FRAME) {
            edits.hides = true;
            if (!begun)
                add_hidden(decoded, &edits.decoded_before, entry->timestamp);
        } else {
            if (!begun)
                edits.decoded_from = entry->timestamp;
            begun = true;
            if (time < edits.shown_from)
                edits.shown_next = edits.shown_from;
            else if (time > edits.shown_from)
                edits.shown_next = FFMIN(edits.shown_next, time);
            edits.shown_from = FFMIN(edits.shown_from, time);
            last = FFMAX(last, time);
        }
        goes_back |= entry->timestamp < before;
        before = entry->timestamp;
    }
    bool hides_between = false;
    waits = (Waits){.sc = sc};
    for (int i = 0; i < count && edits.hides; i++) {
        const AVIndexEntry *entry = avformat_index_get_entry(st, i);
        int64_t time = av_sat_add64(entry->timestamp, next_wait(&waits));
        if (!(entry->flags & AVINDEX_DISCARD_FRAME))
            continue;
        if (time < edits.shown_from)
            add_hidden(shown, &edits.shown_before, time);
        else if (time > last)
            edits.shown_to = FFMIN(edits.shown_to, time);
        else
            hides_between = true;
    }
    qsort(shown, FFMIN(edits.shown_before, EDITS_HIDDEN_MAX), sizeof *shown, compare_times);
    bool jumps = sc->index_ranges[0].end && sc->index_ranges[1].end;
    edits.unclear = sc->elst_count > 1 && (goes_back || hides_between || (jumps && edits.hides));
    return edits;
}
