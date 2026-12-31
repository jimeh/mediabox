// Lists the key frames of a film. The index of the file has them, if there is one, and FFmpeg gives
// its content. But it can stop early or be wrong. So its last key frame is looked up in the file,
// and everything behind that is read.
#include <limits.h>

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

typedef struct Film {
    AVFormatContext *ic;
    AVStream *st;
    Format format;
    int from_header; // how many entries the index had when the file was opened
} Film;

typedef struct KeyFrames {
    KeyFrame *list;
    int count;
} KeyFrames;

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
    int64_t start = film->ic->start_time != AV_NOPTS_VALUE ? film->ic->start_time : 0;
    int64_t us = AV_NOPTS_VALUE;
    if (key.time != AV_NOPTS_VALUE)
        us = av_rescale_q(key.time, film->st->time_base, AV_TIME_BASE_Q);
    if (us != AV_NOPTS_VALUE) // which is also what av_rescale_q() gives for a number too large
        us = av_sat_sub64(us, start);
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

static int open_film(Film *film, uint64_t extension, int64_t wanted, bool whole_index) {
    int err = input_open(&film->ic, extension, whole_index);
    if (err < 0)
        return err;
    AVFormatContext *ic = film->ic;
    film->format = find_format(ic);
    // FFmpeg adds what it finds while it reads.
    int from_header[MAX_STREAMS] = {0};
    for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++)
        from_header[i] = avformat_index_get_entries_count(ic->streams[i]);
    // Otherwise FFmpeg drops every second entry when there are more than about 43,000.
    if (film->format != FORMAT_OTHER)
        ic->max_index_size = INT_MAX;
    err = avformat_find_stream_info(ic, NULL);
    if (err < 0)
        return err;
    film->st = choose_film(ic, wanted);
    if (!film->st)
        return AVERROR_STREAM_NOT_FOUND;
    film->from_header = from_header[film->st->index];
    for (unsigned i = 0; i < ic->nb_streams; i++)
        if (ic->streams[i] != film->st)
            ic->streams[i]->discard = AVDISCARD_ALL;
    return 0;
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

// Matroska and AVI are read from the head of a cluster or a chunk, and FFmpeg's index has that.
static int64_t position_of(const Film *film, const AVPacket *packet, int64_t time) {
    if (film->format != FORMAT_MATROSKA && film->format != FORMAT_AVI)
        return packet->pos;
    int found =
        time == AV_NOPTS_VALUE
            ? -1
            : av_index_search_timestamp(film->st, time, AVSEEK_FLAG_BACKWARD | AVSEEK_FLAG_ANY);
    const AVIndexEntry *entry = found >= 0 ? avformat_index_get_entry(film->st, found) : NULL;
    if (entry && entry->timestamp == time)
        return entry->pos;
    return film->format == FORMAT_AVI && packet->pos >= CHUNK_HEAD ? packet->pos - CHUNK_HEAD : -1;
}

// Lists what comes from here on to the end of the file.
static int read_on(const Film *film, AVPacket *packet) {
    int err = 0;
    while ((err = av_read_frame(film->ic, packet)) >= 0) {
        if (is_key(film, packet)) {
            int64_t time = time_of(film, packet);
            err = add(film, (KeyFrame){.time = time, .position = position_of(film, packet, time)});
        }
        av_packet_unref(packet);
        if (err < 0)
            return err;
    }
    return err == AVERROR_EOF ? 0 : err;
}

// --- the index ---

// Tells an error that ends the job from one that only says that the index is wrong, which is 0.
// FFmpeg does not return every error of a read.
static int error_of_job(const Film *film, int err) {
    if (film->ic->pb->error < 0)
        return film->ic->pb->error;
    return err == AVERROR(ENOMEM) || err == AVERROR_EXIT ? err : 0;
}

// FFmpeg reads an index at the end of a Matroska file only when it seeks. Afterwards, the file is
// not where it was. The result is whether the file has an index, or an error.
static int read_cues(const Film *film) {
    // On a seek to the last entry, FFmpeg reads on to the end to look for later ones. So there is
    // always one more.
    int err = av_add_index_entry(film->st, input_size(), LATE, 0, 0, AVINDEX_KEYFRAME);
    if (err < 0)
        return err;
    int before = avformat_index_get_entries_count(film->st);
    input_reset(film->ic);
    err = av_seek_frame(film->ic, film->st->index, 0, AVSEEK_FLAG_BACKWARD);
    err = err < 0 ? error_of_job(film, err) : 0;
    if (err < 0)
        return err;
    return film->from_header > 0 || avformat_index_get_entries_count(film->st) > before;
}

static const AVIndexEntry *key_entry(const Film *film, int i) {
    const AVIndexEntry *entry = avformat_index_get_entry(film->st, i);
    return entry && entry->flags & AVINDEX_KEYFRAME && entry->timestamp < LATE ? entry : NULL;
}

// The end of a file can be missing while its index has everything, and FFmpeg gives a part of a
// picture too.
static bool is_inside(const Film *film, const AVIndexEntry *entry) {
    int64_t length = entry->size;
    if (film->format == FORMAT_MATROSKA)
        length = 1; // that of a cluster is not in the index
    else if (film->format == FORMAT_AVI)
        length += CHUNK_HEAD;
    // The size has 30 bits, so FFmpeg takes that of a very large picture for a negative one.
    return entry->pos >= 0 && entry->size >= 0 && entry->pos <= input_size() - length;
}

// Copies the key frames of the index, because FFmpeg changes it when it reads.
static int copy_index(const Film *film, KeyFrames *keys) {
    int count = avformat_index_get_entries_count(film->st);
    // What FFmpeg has added to that of Matroska are key frames, and to the others anything.
    if (film->format != FORMAT_MATROSKA)
        count = FFMIN(count, film->from_header);
    int most = 0;
    for (int i = 0; i < count; i++)
        most += key_entry(film, i) != NULL;
    keys->count = 0;
    keys->list = most ? av_malloc_array(most, sizeof *keys->list) : NULL;
    if (most && !keys->list)
        return AVERROR(ENOMEM);
    for (int i = 0; i < count && keys->count < most; i++) {
        const AVIndexEntry *entry = key_entry(film, i);
        if (entry)
            keys->list[keys->count++] =
                (KeyFrame){entry->timestamp, entry->pos, is_inside(film, entry)};
    }
    return 0;
}

// Goes behind a key frame of the index. The result is whether it is there, or an error.
static int find(const Film *film, KeyFrame wanted, AVPacket *packet) {
    input_reset(film->ic);
    int err = av_seek_frame(film->ic, film->st->index, wanted.time, AVSEEK_FLAG_BACKWARD);
    if (err < 0)
        return error_of_job(film, err);
    while ((err = av_read_frame(film->ic, packet)) >= 0) {
        bool key = is_key(film, packet);
        int64_t time = time_of(film, packet);
        // Fragments of MP4 can overlap, so a time can be there twice.
        bool same = film->format != FORMAT_MP4 || packet->pos == wanted.position;
        av_packet_unref(packet);
        if (key && time == wanted.time && same)
            return true;
        // FFmpeg can go to a key frame before it, but not to a later one.
        if (key && time != AV_NOPTS_VALUE && time > wanted.time)
            return false;
    }
    return error_of_job(film, err);
}

// The sample table of an MP4 file without fragments has every sample, so nothing is read. The
// caller has to know if some of them are not in the file.
static int list_samples(const Film *film, const KeyFrames *keys) {
    int err = send_from(film, true);
    bool cut = false;
    for (int i = 0; i < keys->count && err >= 0; i++) {
        if (keys->list[i].inside)
            err = add(film, keys->list[i]);
        else
            cut = true;
    }
    return err >= 0 && cut ? AVERROR_INVALIDDATA : err;
}

static int list(Film *film, uint64_t extension, int64_t wanted, AVPacket *packet) {
    int err = open_film(film, extension, wanted, true);
    if (err < 0)
        return err;
    bool cues = film->format == FORMAT_MATROSKA;
    int indexed = cues ? read_cues(film) : film->format != FORMAT_OTHER && film->from_header > 0;
    if (indexed < 0)
        return indexed;
    KeyFrames keys = {0};
    if (indexed || cues)
        err = copy_index(film, &keys);
    if (err < 0)
        return err;
    if (indexed && film->format == FORMAT_MP4 && !fragments_present(film->ic))
        return list_samples(film, &keys);

    while (keys.count && !keys.list[keys.count - 1].inside)
        keys.count--;
    int found = keys.count ? find(film, keys.list[keys.count - 1], packet) : 0;
    if (found < 0)
        return found;
    if (!found && (keys.count || cues)) {
        // The index is wrong, or empty and the file was moved. This happens before anything is
        // sent.
        av_freep((void *)&keys.list);
        int before = film->st->index;
        input_close(&film->ic);
        err = open_film(film, extension, wanted, false);
        if (err >= 0 && film->st->index != before)
            err = AVERROR_INVALIDDATA;
        if (err < 0)
            return err;
    }
    err = send_from(film, found && indexed);
    for (int i = 0; found && i < keys.count && err >= 0; i++)
        err = add(film, keys.list[i]);
    av_freep((void *)&keys.list);
    return err < 0 ? err : read_on(film, packet);
}

int keys_run(uint64_t extension, int64_t wanted) {
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    Film film = {0};
    int err = list(&film, extension, wanted, packet);
    int sent = keys_send();
    return err < 0 ? err : sent;
}
