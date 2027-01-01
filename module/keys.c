// Lists the key frames of a film. The index of the file has them, if there is one, and FFmpeg gives
// its content. But it can stop early or be wrong. So the last key frame whose data is in the file
// is looked up, and everything behind that is read. FFmpeg sorts its index by time, keeps one entry
// for each time, and adds what it finds while it reads. So what came from the file is copied before
// that.
#include <limits.h>

#include <libavformat/internal.h>
#include <libavutil/avutil.h>
#include <libavutil/intreadwrite.h>
#include <libavutil/mathematics.h>
#include <libavutil/mem.h>

#include "mediabox.h"

enum {
    ENTRY_SIZE = 24,
    ENTRIES_MAX = 128, // so many are lost if a record is more than the host takes
    CHUNK_HEAD = 8,    // of AVI, in front of the picture
};

// Later than any time in a file, but not where FFmpeg keeps its own marks.
#define LATE (INT64_MAX / 4)

// The host refuses times that are further from the start of the file.
#define MOMENT_MAX (INT64_MAX / 1000 / 2)

// The formats whose index has key frames of the file. The one of the others is made by FFmpeg while
// it reads.
typedef enum Format { FORMAT_OTHER, FORMAT_MATROSKA, FORMAT_MP4, FORMAT_AVI } Format;

typedef struct KeyFrame {
    int64_t time, position; // in units of the film, and -1 if it is not known
    bool inside;            // for one of the index: all of its picture is in the file
} KeyFrame;

typedef struct KeyFrames {
    KeyFrame *list;
    int count;
    // Both are about all entries, also those that are no key frames.
    bool cut;      // a picture is not completely in the file
    bool in_order; // the places are in the file and grow with the times
} KeyFrames;

typedef struct Film {
    uint64_t extension;
    int64_t number; // of its stream, or NOT_SET until FFmpeg has chosen one
    int64_t start;  // of the file, in microseconds
    AVFormatContext *ic;
    AVStream *st;
    Format format;
    KeyFrames index; // only what came from the file
    bool moved;      // the next packet is not the first one any more
} Film;

// --- records ---

static uint8_t entries[ENTRIES_MAX * ENTRY_SIZE];
static int entry_count;

int keys_send(void) {
    if (!entry_count)
        return 0;
    int length = entry_count * ENTRY_SIZE;
    entry_count = 0;
    return mediabox_record(RECORD_KEY_FRAMES, entries, length) < 0 ? AVERROR_EXIT : 0;
}

static int send_from(const Film *film, bool index) {
    uint8_t record[8];
    AV_WL32(record, film->st->index);
    AV_WL32(record + 4, index);
    return mediabox_record(RECORD_KEY_FRAMES_FROM, record, sizeof record) < 0 ? AVERROR_EXIT : 0;
}

static int add(const Film *film, KeyFrame key) {
    int64_t us = AV_NOPTS_VALUE;
    if (key.time != AV_NOPTS_VALUE)
        us = av_rescale_q(key.time, film->st->time_base, AV_TIME_BASE_Q);
    if (us != AV_NOPTS_VALUE) // which is also what av_rescale_q() gives for a number too large
        us = av_sat_sub64(us, film->start);
    if (us < -MOMENT_MAX || us > MOMENT_MAX) {
        log_warning("A key frame has no time that can be used, so it is left out");
        return 0;
    }
    bool known = key.position >= 0 && key.position < input_size();
    uint8_t *entry = entries + (ptrdiff_t)entry_count * ENTRY_SIZE;
    AV_WL64(entry, (uint64_t)us);
    AV_WL64(entry + 8, (uint64_t)key.time);
    AV_WL64(entry + 16, known ? (uint64_t)key.position : UINT64_MAX);
    return ++entry_count == ENTRIES_MAX ? keys_send() : 0;
}

// --- the film ---

static AVStream *choose_film(AVFormatContext *ic, int64_t wanted) {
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

static Format find_format(const AVFormatContext *ic) {
    if (input_is(ic, "matroska"))
        return FORMAT_MATROSKA;
    if (input_is(ic, "mov"))
        return FORMAT_MP4;
    return input_is(ic, "avi") ? FORMAT_AVI : FORMAT_OTHER;
}

static bool is_wanted(const AVIndexEntry *entry) {
    return entry->flags & AVINDEX_KEYFRAME && entry->timestamp < LATE;
}

// The end of a file can be missing while its index has everything, and FFmpeg gives a part of a
// picture too.
static bool is_inside(Format format, const AVIndexEntry *entry) {
    int64_t length = entry->size;
    if (format == FORMAT_MATROSKA)
        length = 1; // that of a cluster is not in the index
    else if (format == FORMAT_AVI)
        length += CHUNK_HEAD;
    // The size has 30 bits, so FFmpeg takes that of a very large picture for a negative one.
    return entry->pos >= 0 && entry->size >= 0 && entry->pos <= input_size() - length;
}

// Copies the key frames that the index has now, because FFmpeg changes it when it reads.
static int copy_index(Format format, AVStream *st, KeyFrames *keys) {
    int count = avformat_index_get_entries_count(st);
    int most = 0;
    // Key frames of Matroska can share a cluster, but each picture of AVI has a chunk of its own.
    int64_t step = format == FORMAT_MATROSKA ? 0 : 1, next = 0;
    *keys = (KeyFrames){.in_order = true};
    for (int i = 0; i < count; i++) {
        const AVIndexEntry *entry = avformat_index_get_entry(st, i);
        most += is_wanted(entry);
        keys->cut |= !is_inside(format, entry);
        if (entry->timestamp >= LATE)
            continue;
        keys->in_order &= entry->pos >= next;
        next = av_sat_add64(entry->pos, step);
    }
    if (!most)
        return 0;
    keys->list = av_malloc_array(most, sizeof *keys->list);
    if (!keys->list)
        return AVERROR(ENOMEM);
    for (int i = 0; i < count; i++) {
        const AVIndexEntry *entry = avformat_index_get_entry(st, i);
        if (is_wanted(entry))
            keys->list[keys->count++] =
                (KeyFrame){entry->timestamp, entry->pos, is_inside(format, entry)};
    }
    return 0;
}

// Makes FFmpeg forget its index, so that afterwards it only has what is read from here on.
static void empty_index(AVStream *st) {
    ffstream(st)->nb_index_entries = 0;
}

// Opens the file and finds the film. The index can be left out, for going through all packets.
static int open_file(Film *film, bool keep_index) {
    int err = input_open(&film->ic, film->extension);
    if (err < 0)
        return err;
    AVFormatContext *ic = film->ic;
    film->format = find_format(ic);
    film->moved = false;
    // The film is only known later, when FFmpeg has added what it read.
    KeyFrames found[MAX_STREAMS] = {0};
    for (unsigned i = 0; err >= 0 && i < ic->nb_streams && i < MAX_STREAMS; i++)
        if (keep_index && film->format != FORMAT_OTHER && stream_is_moving(ic->streams[i]))
            err = copy_index(film->format, ic->streams[i], &found[i]);
    // The packets are read from the start, and place_of() must not find what the cues say.
    for (unsigned i = 0; !keep_index && film->format == FORMAT_MATROSKA && i < ic->nb_streams; i++)
        empty_index(ic->streams[i]);
    // Otherwise FFmpeg drops every second entry when there are more than about 43,000.
    if (film->format != FORMAT_OTHER)
        ic->max_index_size = INT_MAX;
    if (err >= 0)
        err = avformat_find_stream_info(ic, NULL);
    film->st = err < 0 ? NULL : choose_film(ic, film->number);
    if (film->st)
        film->index = found[film->st->index];
    for (int i = 0; i < MAX_STREAMS; i++)
        if (!film->st || i != film->st->index)
            av_freep((void *)&found[i].list);
    if (err < 0)
        return err;
    if (!film->st)
        return AVERROR_STREAM_NOT_FOUND;
    for (unsigned i = 0; i < ic->nb_streams; i++)
        if (ic->streams[i] != film->st)
            ic->streams[i]->discard = AVDISCARD_ALL;
    return 0;
}

// Tells an error that ends the job from one that only says that the index is wrong, which is 0.
// FFmpeg does not return every error of a read.
static int error_of_job(int err) {
    if (!input_complete())
        return AVERROR_EXIT;
    return err == AVERROR(ENOMEM) || err == AVERROR_EXIT ? err : 0;
}

// Opens the file again as for its packets, without an index.
static int open_for_packets(Film *film) {
    av_freep((void *)&film->index.list);
    film->index = (KeyFrames){0};
    input_close(&film->ic);
    return open_file(film, false);
}

// Completes the index of a file in fragments, where FFmpeg has mostly stopped behind the first
// samples, see input_open(). It goes on from there as for the packets, but nobody wants a sample,
// so it only reads the heads of the fragments. So the index has the samples that the packets have,
// whatever the file says about its fragments elsewhere.
static int read_heads(Film *film, AVPacket *packet) {
    int err = 0;
    film->moved = true;
    input_expect_jumps(film->ic);
    film->st->discard = AVDISCARD_ALL;
    while ((err = av_read_frame(film->ic, packet)) >= 0)
        av_packet_unref(packet); // FFmpeg had read it before
    film->st->discard = AVDISCARD_DEFAULT;
    av_freep((void *)&film->index.list);
    film->index = (KeyFrames){0};
    if (input_complete() && fragments_heads_read(film->ic, film->st, err))
        return copy_index(film->format, film->st, &film->index);
    // The head of a fragment is damaged, or the file ends inside it. It can also say that it has
    // more samples than there is memory for.
    err = error_of_job(err == AVERROR(ENOMEM) ? 0 : err);
    return err < 0 ? err : open_for_packets(film);
}

// Opens the file with its index, if it has one that can be read. It is opened as for the other
// jobs, so the film and the start of the file are the same as there.
static int open_film(Film *film, AVPacket *packet) {
    int err = open_file(film, true);
    if (err < 0)
        return err;
    film->number = film->st->index;
    // As in the facts, a time that is not known or that no fact can hold counts as 0.
    int64_t start = film->ic->start_time;
    film->start = start >= -MOMENT_MAX && start <= MOMENT_MAX ? start : 0;
    bool fragments = film->format == FORMAT_MP4 && fragments_possible(film->ic);
    return fragments ? read_heads(film, packet) : 0;
}

// --- packets ---

static bool is_key(const Film *film, const AVPacket *packet) {
    return packet->stream_index == film->st->index && packet->flags & AV_PKT_FLAG_KEY;
}

// Gives the time that the index of the format has.
static int64_t time_of(const Film *film, const AVPacket *packet) {
    bool shown = film->format != FORMAT_MP4 && film->format != FORMAT_AVI;
    return shown && packet->pts != AV_NOPTS_VALUE ? packet->pts : packet->dts;
}

// Gives where a key frame is, as the index of the format has it: the head of its chunk in AVI, and
// its cluster in Matroska. Only FFmpeg's index has the cluster, and only for a block that the file
// marks as a key frame. So the index may only have what FFmpeg added while it read. If a later one
// had the same time and was read too, the place is not known. If an earlier one had it and this one
// is not marked, the place is that of the earlier one, from where reading on comes to this one too.
static int64_t place_of(const Film *film, const AVPacket *packet, int64_t time) {
    if (film->format == FORMAT_AVI)
        return packet->pos - CHUNK_HEAD;
    if (film->format != FORMAT_MATROSKA)
        return packet->pos;
    int found = av_index_search_timestamp(film->st, time, AVSEEK_FLAG_BACKWARD | AVSEEK_FLAG_ANY);
    const AVIndexEntry *entry = found >= 0 ? avformat_index_get_entry(film->st, found) : NULL;
    return entry && entry->timestamp == time && entry->pos <= packet->pos ? entry->pos : -1;
}

// Lists what comes from here on to the end of the file.
static int read_on(const Film *film, AVPacket *packet) {
    int err = 0;
    while ((err = av_read_frame(film->ic, packet)) >= 0) {
        if (is_key(film, packet)) {
            int64_t time = time_of(film, packet);
            err = add(film, (KeyFrame){.time = time, .position = place_of(film, packet, time)});
        }
        av_packet_unref(packet);
        if (err < 0)
            return err;
    }
    return err == AVERROR_EOF ? 0 : err;
}

// --- the index ---

// Whether both have an entry for the same time, but with different places. Both are sorted.
static bool contradict(const KeyFrames *a, const KeyFrames *b) {
    for (int i = 0, j = 0; i < a->count && j < b->count;) {
        if (a->list[i].time < b->list[j].time)
            i++;
        else if (a->list[i].time > b->list[j].time)
            j++;
        else if (a->list[i++].position != b->list[j++].position)
            return true;
    }
    return false;
}

// Completes the index of a Matroska file, and drops it if it does not fit to what FFmpeg has read.
// Then it is wrong, or the clock of the file started again. Afterwards, the file is not where it
// was.
static int read_cues(Film *film) {
    AVStream *st = film->st;
    film->moved = true;
    KeyFrames seen;
    int err = copy_index(film->format, st, &seen);
    if (err < 0)
        return err;
    // FFmpeg reads an index behind the clusters only when it seeks. Then nothing else may be there.
    bool behind = !film->index.count;
    if (behind)
        empty_index(st);
    // On a seek to the last entry, FFmpeg reads on to the end to look for later ones. So there is
    // always one more.
    if (av_add_index_entry(st, input_size(), LATE, 0, 0, AVINDEX_KEYFRAME) < 0)
        return AVERROR(ENOMEM);
    if (behind) {
        input_reset(film->ic);
        err = av_seek_frame(film->ic, st->index, 0, AVSEEK_FLAG_BACKWARD);
        err = err < 0 ? error_of_job(err) : 0;
        if (err >= 0)
            err = copy_index(film->format, st, &film->index);
    }
    if (contradict(&film->index, &seen))
        film->index.count = 0;
    av_freep((void *)&seen.list);
    return err;
}

// Goes behind a key frame of the index. The result is whether it is there, or an error.
static int find(const Film *film, KeyFrame wanted, AVPacket *packet) {
    input_reset(film->ic);
    int err = av_seek_frame(film->ic, film->st->index, wanted.time, AVSEEK_FLAG_BACKWARD);
    if (err < 0)
        return error_of_job(err);
    // The entry that is looked up here must not confirm itself. That of AVI is never used for it,
    // and FFmpeg needs it to read on.
    if (film->format == FORMAT_MATROSKA)
        empty_index(film->st);
    while ((err = av_read_frame(film->ic, packet)) >= 0) {
        bool key = is_key(film, packet);
        int64_t time = time_of(film, packet);
        // That of AVI counts from where the index says, so only the place tells if it is right.
        bool here = key && time == wanted.time && place_of(film, packet, time) == wanted.position;
        av_packet_unref(packet);
        if (here)
            return true;
        // FFmpeg can go to a key frame before it, but not to a later one.
        if (key && time != AV_NOPTS_VALUE && time > wanted.time)
            return false;
    }
    return error_of_job(err);
}

static int list_index(const Film *film) {
    int err = send_from(film, true);
    for (int i = 0; i < film->index.count && err >= 0; i++)
        if (film->index.list[i].inside)
            err = add(film, film->index.list[i]);
    return err;
}

static int list(Film *film, AVPacket *packet) {
    int err = open_film(film, packet);
    if (err < 0)
        return err;
    KeyFrames *index = &film->index;
    bool cut = false;
    if (film->format == FORMAT_MATROSKA) {
        err = read_cues(film);
        if (err < 0)
            return err;
    } else if (film->format == FORMAT_MP4) {
        SampleTable table = fragments_sample_table(film->ic, film->st);
        bool all = !fragments_possible(film->ic);
        // The caller has to know if some samples are not in the file.
        cut = all && table != SAMPLES_ELSEWHERE && index->cut;
        if (table != SAMPLES_MARKED) {
            index->count = 0;
        } else if (all && index->count) {
            // The table has every sample, so nothing is read.
            err = list_index(film);
            return err >= 0 && cut ? AVERROR_INVALIDDATA : err;
        }
    }
    // Otherwise the clock went back, and the index can lack key frames, or it is wrong.
    if (film->format != FORMAT_MP4 && !index->in_order)
        index->count = 0;
    while (index->count && !index->list[index->count - 1].inside)
        index->count--;

    int found = index->count ? find(film, index->list[index->count - 1], packet) : 0;
    if (found < 0)
        return found;
    if (!found && (index->count || film->moved)) {
        // There is no index or a wrong one, and the file was moved. This happens before anything
        // is sent.
        err = open_for_packets(film);
        if (err < 0)
            return err;
    }
    err = found ? list_index(film) : send_from(film, false);
    av_freep((void *)&index->list);
    if (err >= 0)
        err = read_on(film, packet);
    return err >= 0 && cut ? AVERROR_INVALIDDATA : err;
}

int keys_run(uint64_t extension, int64_t wanted) {
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    Film film = {.extension = extension, .number = wanted};
    int err = list(&film, packet);
    int sent = keys_send();
    return err < 0 ? err : sent;
}
