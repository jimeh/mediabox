// Finds the end of a fragmented MP4 file. Its header has no duration, and FFmpeg only knows the
// duration after it has read the header of every fragment. Here, only the last ones are read.
#include <string.h>

#include <libavformat/demux.h>
#include <libavformat/iamf_reader.h>
#include <libavformat/isom.h>
#include <libavutil/intreadwrite.h>
#include <libavutil/mathematics.h>
#include <libavutil/mem.h>

#include "mediabox.h"

#define BOX(a, b, c, d) ((uint32_t)(a) << 24 | (b) << 16 | (c) << 8 | (d))

enum {
    HEAD_REQUESTS_MAX = 64, // to find the header of the film, because FFmpeg makes them again
    CHILD_BOXES_MAX = 512,  // in one box
    FRAGMENT_MIN = 24,      // the head of a fragment and its first box
};

enum {
    TFHD_BASE_DATA_OFFSET = 0x01,
    TFHD_SAMPLE_DESCRIPTION = 0x02,
    TFHD_DURATION = 0x08,
    TFHD_SIZE = 0x10,
    TFHD_FLAGS = 0x20,
    TRUN_DATA_OFFSET = 0x001,
    TRUN_FIRST_FLAGS = 0x004,
    TRUN_DURATION = 0x100,
    TRUN_SIZE = 0x200,
    TRUN_FLAGS = 0x400,
    TRUN_TIME_OFFSET = 0x800,
};

typedef struct Box {
    uint32_t type;
    int64_t start, body, end;
    bool cut; // it goes on behind the end of its parent or of the file
} Box;

// The end of the samples of a track, in its own time. A fragment can lack its time, because its
// samples follow the ones before. Until those are known, all times are relative: they count from 0.
typedef struct TrackEnd {
    bool absolute;
    bool sampled;    // there were samples, so shown is set
    int64_t shown;   // when the last sample ends that is shown
    int64_t decoded; // where the times for decoding go on
    int64_t shift;   // FFmpeg moves all times by the largest negative offset
} TrackEnd;

typedef struct Track {
    uint32_t id, time_scale;
    uint32_t sample_duration;
    bool has_defaults;
    uint64_t empty_edit; // before the track starts, in the time of the film
    int64_t media_start; // the first time of the track that is shown
    TrackEnd end;
} Track;

static struct {
    bool known; // the rest was read
    bool fragmented;
    bool not_read; // the header was not found with a few requests, or not read to its end
    int64_t header_end;
    uint32_t time_scale;
    int track_count;
    Track tracks[MAX_STREAMS];
} film;

// --- boxes ---

static bool read_box(int64_t at, int64_t limit, Box *box) {
    const uint8_t *p = limit - at >= 8 ? input_peek(at, 8) : NULL;
    if (!p)
        return false;
    uint64_t size = AV_RB32(p);
    int head = 8;
    box->type = AV_RB32(p + 4);
    if (size == 1) {
        head = 16;
        p = limit - at >= head ? input_peek(at, head) : NULL;
        if (!p)
            return false;
        size = AV_RB64(p + 8);
    } else if (size == 0) {
        size = limit - at;
    }
    if (size < (uint64_t)head)
        return false;
    box->start = at;
    box->body = at + head;
    box->cut = size > (uint64_t)(limit - at);
    box->end = box->cut ? limit : at + (int64_t)size;
    return true;
}

// Calls a function for each box in a box. False if one of them does not fit, or the function
// gives false.
static bool each_child(const Box *parent, int64_t skip, bool (*visit)(const Box *, void *),
                       void *context) {
    int64_t at = parent->body + skip;
    for (int i = 0; at < parent->end; i++) {
        Box box;
        if (i == CHILD_BOXES_MAX || !read_box(at, parent->end, &box) || box.cut ||
            !visit(&box, context))
            return false;
        at = box.end;
    }
    return at == parent->end;
}

// Gives bytes of a box, which all start with a version and flags.
static const uint8_t *peek_body(const Box *box, int64_t offset, int length) {
    return box->end - box->body - offset >= length ? input_peek(box->body + offset, length) : NULL;
}

// Reads a number behind two times, which are longer in version 1.
static uint32_t read_after_times(const Box *box) {
    const uint8_t *p = peek_body(box, 0, 16);
    if (p && p[0] == 1)
        p = peek_body(box, 8, 16);
    return p ? AV_RB32(p + 12) : 0;
}

// --- the header of the film ---

static Track *find_track(uint32_t id) {
    for (int i = 0; i < film.track_count; i++)
        if (film.tracks[i].id == id)
            return &film.tracks[i];
    return NULL;
}

static Track *find_or_add_track(uint32_t id) {
    Track *track = find_track(id);
    if (track || !id || film.track_count == MAX_STREAMS)
        return track;
    track = &film.tracks[film.track_count++];
    track->id = id;
    return track;
}

// Like FFmpeg, only looks at a pause before the track and at where the track then starts.
static void read_edits(const Box *box, Track *track) {
    const uint8_t *p = peek_body(box, 0, 8);
    if (!p)
        return;
    bool wide = p[0] == 1;
    uint32_t count = AV_RB32(p + 4);
    int length = wide ? 20 : 12;
    for (uint32_t i = 0; i < count && i < 2; i++) {
        p = peek_body(box, 8 + (int64_t)i * length, length);
        if (!p)
            return;
        uint64_t duration = wide ? AV_RB64(p) : AV_RB32(p);
        int64_t start = wide ? (int64_t)AV_RB64(p + 8) : (int32_t)AV_RB32(p + 4);
        if (i == 0 && start == -1) {
            track->empty_edit = duration;
            continue;
        }
        if (start >= 0)
            track->media_start = start;
        return;
    }
}

static bool visit_track_box(const Box *box, void *context) {
    Track *track = context;
    switch (box->type) {
    case BOX('t', 'k', 'h', 'd'):
        track->id = read_after_times(box);
        return true;
    case BOX('m', 'd', 'h', 'd'):
        track->time_scale = read_after_times(box);
        return true;
    case BOX('e', 'l', 's', 't'):
        read_edits(box, track);
        return true;
    case BOX('m', 'd', 'i', 'a'):
    case BOX('e', 'd', 't', 's'):
        each_child(box, 0, visit_track_box, track);
        return true;
    default:
        return true;
    }
}

static bool visit_defaults(const Box *box, void *context) {
    (void)context;
    const uint8_t *p = box->type == BOX('t', 'r', 'e', 'x') ? peek_body(box, 0, 24) : NULL;
    Track *track = p ? find_or_add_track(AV_RB32(p + 4)) : NULL;
    if (track) {
        track->sample_duration = AV_RB32(p + 12);
        track->has_defaults = true;
    }
    return true;
}

static bool visit_film_box(const Box *box, void *context) {
    switch (box->type) {
    case BOX('m', 'v', 'h', 'd'):
        film.time_scale = read_after_times(box);
        return true;
    case BOX('t', 'r', 'a', 'k'): {
        Track read = {0};
        each_child(box, 0, visit_track_box, &read);
        Track *track = find_or_add_track(read.id);
        if (track) {
            track->time_scale = read.time_scale;
            track->empty_edit = read.empty_edit;
            track->media_start = read.media_start;
        }
        return true;
    }
    case BOX('m', 'v', 'e', 'x'):
        film.fragmented = true;
        each_child(box, 0, visit_defaults, context);
        return true;
    default:
        return true;
    }
}

// The boxes that can be outside of all others.
static bool is_root_type(uint32_t type) {
    switch (type) {
    case BOX('f', 't', 'y', 'p'):
    case BOX('s', 't', 'y', 'p'):
    case BOX('m', 'o', 'o', 'v'):
    case BOX('m', 'o', 'o', 'f'):
    case BOX('m', 'd', 'a', 't'):
    case BOX('i', 'm', 'd', 'a'):
    case BOX('m', 'f', 'r', 'a'):
    case BOX('s', 'i', 'd', 'x'):
    case BOX('s', 's', 'i', 'x'):
    case BOX('p', 'r', 'f', 't'):
    case BOX('e', 'm', 's', 'g'):
    case BOX('m', 'e', 't', 'a'):
    case BOX('u', 'd', 't', 'a'):
    case BOX('u', 'u', 'i', 'd'):
    case BOX('f', 'r', 'e', 'e'):
    case BOX('s', 'k', 'i', 'p'):
    case BOX('w', 'i', 'd', 'e'):
    case BOX('p', 'n', 'o', 't'):
        return true;
    default:
        return false;
    }
}

static void find_header(void) {
    int64_t at = 0;
    int64_t before = input_requests(); // the file can be opened a second time
    for (;;) {
        if (input_requests() - before >= HEAD_REQUESTS_MAX) {
            film.not_read = true;
            break;
        }
        Box box;
        // Only the first box says if this is an MP4 file. Later ones can have any type. FFmpeg does
        // not read a file whose fragments come before the header.
        if (!read_box(at, input_size(), &box) || (!at && !is_root_type(box.type)) ||
            box.type == BOX('m', 'o', 'o', 'f'))
            break;
        if (box.type == BOX('m', 'o', 'o', 'v')) {
            film.not_read = !each_child(&box, 0, visit_film_box, NULL);
            film.header_end = box.end;
            break;
        }
        at = box.end;
    }
}

bool fragments_detect(void) {
    if (!film.known)
        find_header();
    film.known = true;
    return film.fragmented || film.not_read;
}

void fragments_forget(void) {
    memset(&film, 0, sizeof film);
}

bool fragments_present(const AVFormatContext *ic) {
    if (film.fragmented || !film.not_read || strncmp(ic->iformat->name, "mov", 3) != 0)
        return film.fragmented;
    const MOVContext *mov = ic->priv_data;
    return mov->trex_count > 0;
}

bool fragments_possible(const AVFormatContext *ic) {
    const MOVContext *mov = ic->priv_data;
    return film.fragmented || mov->trex_count || mov->frag_index.nb_items;
}

SampleTable fragments_sample_table(const AVFormatContext *ic, const AVStream *st) {
    const MOVStreamContext *sc = st->priv_data;
    if (!sc || sc->pb != ic->pb)
        return SAMPLES_ELSEWHERE;
    // Without a list of key frames, FFmpeg marks all samples, and only the first one if the list is
    // empty. It finds out later.
    const AVCodecDescriptor *codec = avcodec_descriptor_get(st->codecpar->codec_id);
    bool only_keys = codec && codec->props & AV_CODEC_PROP_INTRA_ONLY;
    bool marked = !sc->keyframe_absent && (sc->keyframe_count || only_keys);
    return !sc->sample_count || marked ? SAMPLES_MARKED : SAMPLES_UNMARKED;
}

bool fragments_read_heads(AVFormatContext *ic, const AVStream *st, AVPacket *packet, int *err) {
    MOVContext *mov = ic->priv_data;
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        // FFmpeg reads sound in IAMF also if nobody wants it.
        MOVStreamContext *sound = ic->streams[i]->priv_data;
        if (!sound || !sound->iamf)
            continue;
        ff_iamf_read_deinit(sound->iamf);
        av_freep((void *)&sound->iamf);
    }
    // This only returns when it ends, because nobody wants a packet. av_read_frame() would hide an
    // error if a parser still had something of a packet before it.
    *err = ffifmt(ic->iformat)->read_packet(ic, packet);
    av_packet_unref(packet);
    // Behind the last data, FFmpeg goes to where that should end. If the file ends before that,
    // this can be an error. One inside a head comes before the data of that fragment. If the length
    // of a head is wrong, FFmpeg can take that for the end, and still know a fragment behind it.
    bool goes_behind = mov->next_root_atom > input_size();
    bool at_end = goes_behind && mov->found_mdat;
    if (*err == AVERROR_EOF)
        at_end = goes_behind || !mov->next_root_atom;
    // Otherwise FFmpeg goes there again, and seeks to where an index of the fragments says.
    mov->next_root_atom = 0;
    mov->frag_index.complete = 0;
    const MOVStreamContext *sc = st->priv_data;
    if (!at_end || sc->current_sample >= avformat_index_get_entries_count(st))
        return at_end;
    // FFmpeg also says that this is the end if the file ends inside a head, or if the length of a
    // head is wrong, so that no data comes behind it. Then it has not given the samples of that. It
    // also leaves some out if the length of one is wrong, which hides nothing.
    Box last, data;
    return read_box((int64_t)mov->fragment.moof_offset, input_size(), &last) && !last.cut &&
           read_box(last.end, input_size(), &data) && data.type == BOX('m', 'd', 'a', 't');
}

// An index of the file can name fragments that were not read.
static bool has_samples(const MOVFragmentIndexItem *item) {
    for (int i = 0; i < item->nb_stream_info; i++)
        if (item->stream_info[i].index_entry >= 0)
            return true;
    return false;
}

int64_t fragments_place(const AVFormatContext *ic, int64_t position) {
    const MOVContext *mov = ic->priv_data;
    const MOVFragmentIndexItem *items = mov->frag_index.item;
    int low = 0, high = mov->frag_index.nb_items;
    while (low < high) {
        int middle = low + (high - low) / 2;
        if (items[middle].moof_offset <= position)
            low = middle + 1;
        else
            high = middle;
    }
    while (low && !has_samples(&items[low - 1]))
        low--;
    return low ? items[low - 1].moof_offset : -1;
}

static bool visit_time(const Box *box, void *context) {
    *(bool *)context |= box->type == BOX('t', 'f', 'd', 't');
    return true;
}

static bool visit_timed_part(const Box *box, void *context) {
    (void)context;
    bool timed = false;
    return box->type != BOX('t', 'r', 'a', 'f') ||
           (each_child(box, 0, visit_time, &timed) && timed);
}

// Reads the box of a fragment where FFmpeg says that it is. If its length has 64 bits, that is
// where the length is, 8 bytes behind the start.
static bool read_head(int64_t place, Box *box) {
    const uint32_t wanted = BOX('m', 'o', 'o', 'f');
    if (place < 0)
        return false;
    if (read_box(place, input_size(), box) && box->type == wanted)
        return true;
    return place >= 8 && read_box(place - 8, input_size(), box) && box->type == wanted &&
           box->body == place + 8;
}

FragmentJump fragments_go_to(AVFormatContext *ic, int64_t place) {
    MOVContext *mov = ic->priv_data;
    for (int i = 0; i < mov->frag_index.nb_items; i++)
        if (mov->frag_index.item[i].moof_offset == place && has_samples(&mov->frag_index.item[i]))
            return JUMP_NOT_NEEDED;
    Box box;
    if (!read_head(place, &box))
        return JUMP_NOWHERE;
    if (box.cut || !each_child(&box, 0, visit_timed_part, NULL))
        return JUMP_WITHOUT_TIME;
    ff_read_frame_flush(ic);
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        MOVStreamContext *sc = ic->streams[i]->priv_data;
        ffstream(ic->streams[i])->nb_index_entries = 0;
        sc->tts_count = 0;
        sc->tts_index = sc->tts_sample = 0;
        sc->current_sample = 0;
        sc->current_index = 0;
    }
    // FFmpeg goes there as soon as it has no more samples.
    mov->next_root_atom = box.start;
    return JUMP_DONE;
}

int64_t fragments_seek_time(const AVStream *st, int64_t decoded) {
    const MOVStreamContext *sc = st->priv_data;
    return av_sat_add64(decoded, sc->min_corrected_pts + sc->dts_shift);
}

// --- the end of the file ---

static bool is_behind(const AVIndexEntry *entry) {
    return entry->pos > input_size() - FFMAX(entry->size, 0);
}

static const AVIndexEntry *next_sample(const AVFormatContext *ic, unsigned stream) {
    AVStream *st = ic->streams[stream];
    const MOVStreamContext *sc = st->priv_data;
    if (st->discard == AVDISCARD_ALL || !sc || sc->pb != ic->pb)
        return NULL;
    return avformat_index_get_entry(st, sc->current_sample);
}

int64_t fragments_next_sample(const AVFormatContext *ic, unsigned stream) {
    const AVIndexEntry *next = next_sample(ic, stream);
    return next ? next->pos : -1;
}

bool fragments_places_known(const AVFormatContext *ic) {
    const MOVContext *mov = ic->priv_data;
    return !mov->atom_depth;
}

int64_t fragments_next_head(const AVFormatContext *ic) {
    const MOVContext *mov = ic->priv_data;
    return mov->next_root_atom ? mov->next_root_atom : -1;
}

bool fragments_go_on(const AVFormatContext *ic) {
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        const AVIndexEntry *next = next_sample(ic, i);
        if (next && !is_behind(next))
            return true;
    }
    return false;
}

bool fragments_end_early(const AVFormatContext *ic) {
    int64_t last = -1;
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        AVStream *st = ic->streams[i];
        int count = avformat_index_get_entries_count(st);
        for (int k = 0; k < count; k++) {
            const AVIndexEntry *entry = avformat_index_get_entry(st, k);
            if (st->discard != AVDISCARD_ALL && is_behind(entry))
                return true;
            last = FFMAX(last, entry->pos);
        }
    }
    // FFmpeg does not give the samples of a fragment if the file ends in its head.
    const MOVContext *mov = ic->priv_data;
    int64_t head = (int64_t)mov->fragment.moof_offset;
    Box box;
    return head > last && head > 0 && read_head(head, &box) && box.cut;
}

// --- the end of a track ---

static bool is_known(const TrackEnd *end) {
    return end->absolute && end->sampled;
}

static void move_end(TrackEnd *end, int64_t ticks) {
    end->shown = av_sat_add64(end->shown, ticks);
    end->decoded = av_sat_add64(end->decoded, ticks);
}

// The next sample is decoded at this time. Relative samples before it end there.
static void set_time(TrackEnd *end, int64_t time) {
    if (!end->absolute)
        move_end(end, av_sat_sub64(time, end->decoded));
    end->decoded = time;
    end->absolute = true;
}

// Gives the end of two parts of the file that follow each other.
static TrackEnd join_ends(TrackEnd earlier, TrackEnd later) {
    if (is_known(&later))
        return later;
    if (!later.sampled) {
        if (later.absolute && !earlier.absolute)
            set_time(&earlier, later.decoded);
        return earlier;
    }
    move_end(&later, earlier.decoded);
    if (earlier.sampled)
        later.shown = FFMAX(later.shown, earlier.shown);
    later.shift = FFMAX(later.shift, earlier.shift);
    later.absolute = earlier.absolute;
    return later;
}

// --- one fragment ---

typedef struct Fragment {
    TrackEnd *ends; // one for each track of the film
    bool has_header;
    int part_count;
} Fragment;

// What a fragment has of one track.
typedef struct FragmentPart {
    Track *track;
    TrackEnd *end;
    uint32_t sample_duration;
    int run_count;
} FragmentPart;

static bool read_track_header(const Box *box, FragmentPart *part) {
    const uint8_t *p = peek_body(box, 0, 8);
    if (!p)
        return false;
    uint32_t flags = AV_RB24(p + 1);
    part->track = find_track(AV_RB32(p + 4));
    if (!part->track || !part->track->has_defaults)
        return false;
    int64_t at = 8;
    at += flags & TFHD_BASE_DATA_OFFSET ? 8 : 0;
    at += flags & TFHD_SAMPLE_DESCRIPTION ? 4 : 0;
    part->sample_duration = part->track->sample_duration;
    if (flags & TFHD_DURATION) {
        p = peek_body(box, at, 4);
        if (!p)
            return false;
        part->sample_duration = AV_RB32(p);
        at += 4;
    }
    at += flags & TFHD_SIZE ? 4 : 0;
    at += flags & TFHD_FLAGS ? 4 : 0;
    return box->end - box->body == at;
}

static bool read_track_time(const Box *box, FragmentPart *part) {
    const uint8_t *p = peek_body(box, 0, 8);
    bool wide = p && p[0] == 1;
    if (wide)
        p = peek_body(box, 0, 12);
    if (!p)
        return false;
    uint64_t time = wide ? AV_RB64(p + 4) : AV_RB32(p + 4);
    if (time > INT64_MAX)
        return false;
    set_time(part->end, (int64_t)time);
    return true;
}

static void add_samples(TrackEnd *end, uint32_t count, uint32_t duration, int32_t offset) {
    // FFmpeg takes such a duration for a mistake.
    if (duration > UINT32_MAX - 480000)
        duration = 1;
    end->shift = FFMAX(end->shift, -(int64_t)offset);
    end->decoded =
        av_sat_add64(end->decoded, (int64_t)FFMIN((uint64_t)count * duration, INT64_MAX));
    int64_t shown = av_sat_add64(end->decoded, offset);
    end->shown = end->sampled ? FFMAX(end->shown, shown) : shown;
    end->sampled = true;
}

static bool read_run(const Box *box, const FragmentPart *part) {
    const uint8_t *p = peek_body(box, 0, 8);
    if (!p)
        return false;
    uint32_t flags = AV_RB24(p + 1);
    uint32_t count = AV_RB32(p + 4);
    int64_t at = 8;
    at += flags & TRUN_DATA_OFFSET ? 4 : 0;
    at += flags & TRUN_FIRST_FLAGS ? 4 : 0;
    int duration_length = flags & TRUN_DURATION ? 4 : 0;
    int skipped_length = (flags & TRUN_SIZE ? 4 : 0) + (flags & TRUN_FLAGS ? 4 : 0);
    int offset_length = flags & TRUN_TIME_OFFSET ? 4 : 0;
    int length = duration_length + skipped_length + offset_length;
    if (box->end - box->body != at + (int64_t)count * length)
        return false;
    if (!count)
        return true;
    if (!duration_length && !offset_length) {
        add_samples(part->end, count, part->sample_duration, 0);
        return true;
    }
    for (uint32_t i = 0; i < count; i++, at += length) {
        p = peek_body(box, at, length);
        if (!p)
            return false;
        uint32_t duration = duration_length ? AV_RB32(p) : part->sample_duration;
        const uint8_t *offset = p + duration_length + skipped_length;
        add_samples(part->end, 1, duration, offset_length ? (int32_t)AV_RB32(offset) : 0);
    }
    return true;
}

typedef struct PartContext {
    FragmentPart part;
    TrackEnd *ends;
} PartContext;

static bool visit_part_box(const Box *box, void *context) {
    PartContext *parts = context;
    FragmentPart *part = &parts->part;
    if (box->type == BOX('t', 'f', 'h', 'd')) {
        if (part->track || !read_track_header(box, part))
            return false;
        part->end = &parts->ends[part->track - film.tracks];
        return true;
    }
    if (!part->track)
        return false; // its header has to be the first box
    switch (box->type) {
    case BOX('t', 'f', 'd', 't'):
        return !part->run_count && read_track_time(box, part);
    case BOX('t', 'r', 'u', 'n'):
        part->run_count++;
        return read_run(box, part);
    default:
        return true;
    }
}

static bool visit_fragment_box(const Box *box, void *context) {
    Fragment *fragment = context;
    if (box->type == BOX('m', 'f', 'h', 'd')) {
        fragment->has_header = true;
        return box->end - box->body == 8;
    }
    if (box->type != BOX('t', 'r', 'a', 'f'))
        return fragment->has_header;
    PartContext parts = {.ends = fragment->ends};
    fragment->part_count++;
    return fragment->has_header && each_child(box, 0, visit_part_box, &parts) && parts.part.track;
}

static bool read_fragment(const Box *box, TrackEnd *ends) {
    Fragment fragment = {.ends = ends};
    return each_child(box, 0, visit_fragment_box, &fragment) && fragment.part_count;
}

// --- the end of the file ---

// Follows the boxes from a fragment to a known place, or to the end of the file, and keeps the
// ends of the tracks. False, without a change, if there is no fragment or the boxes do not fit.
// That is also so where it comes to a place from which it has failed before.
static bool follow(int64_t at, int64_t known, int64_t failed) {
    static TrackEnd ends[MAX_STREAMS];
    memset(ends, 0, sizeof ends);
    bool cut = false;
    for (bool first = true; at < known; first = false) {
        Box box;
        if (known == input_size() && known - at < 8 && !first) {
            cut = true;
            break;
        }
        if (at == failed || !read_box(at, input_size(), &box) || !is_root_type(box.type))
            return false;
        bool is_fragment = box.type == BOX('m', 'o', 'o', 'f');
        if (first && (!is_fragment || box.cut))
            return false;
        cut = box.cut;
        if (is_fragment && !cut && !read_fragment(&box, ends))
            return false;
        at = box.end;
    }
    if (at > known)
        return false;
    if (cut)
        log_warning("The last box of the file is not complete");
    for (int i = 0; i < film.track_count; i++)
        // What was found before comes from later in the file.
        film.tracks[i].end = join_ends(ends[i], film.tracks[i].end);
    return true;
}

static bool is_wanted(const AVStream *st) {
    return stream_is_moving(st) || st->codecpar->codec_type == AVMEDIA_TYPE_AUDIO;
}

// Whether the end of each film and sound is known, and that of others that had samples.
static bool all_tracks_known(const AVFormatContext *ic) {
    for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++) {
        const Track *track = find_track(ic->streams[i]->id);
        if (track && !is_known(&track->end) && (track->end.sampled || is_wanted(ic->streams[i])))
            return false;
    }
    return true;
}

static bool visit_index_box(const Box *box, void *context) {
    int64_t *last = context;
    if (box->type != BOX('t', 'f', 'r', 'a'))
        return true;
    const uint8_t *p = peek_body(box, 0, 16);
    if (!p)
        return false;
    bool wide = p[0] == 1;
    uint32_t lengths = AV_RB32(p + 8);
    uint32_t count = AV_RB32(p + 12);
    int numbers = (int)((lengths >> 4 & 3) + (lengths >> 2 & 3) + (lengths & 3) + 3);
    int length = (wide ? 16 : 8) + numbers;
    if (!count)
        return true;
    p = peek_body(box, 16 + (int64_t)(count - 1) * length, length);
    if (!p)
        return false;
    uint64_t fragment = wide ? AV_RB64(p + 8) : AV_RB32(p + 4);
    if (fragment < (uint64_t)input_size())
        *last = FFMAX(*last, (int64_t)fragment);
    return true;
}

// Gives the last fragment that the index at the end of the file names, or -1.
static int64_t find_indexed_fragment(void) {
    int64_t size = input_size();
    int64_t last = -1;
    const uint8_t *p = input_peek(size - 16, 16);
    if (!p || AV_RB32(p) != 16 || AV_RB32(p + 4) != BOX('m', 'f', 'r', 'o'))
        return -1;
    uint32_t length = AV_RB32(p + 12);
    Box box;
    if (length > size || !read_box(size - length, size, &box) || box.end != size ||
        box.type != BOX('m', 'f', 'r', 'a') || !each_child(&box, 0, visit_index_box, &last))
        return -1;
    return last;
}

// Looks for fragments, from a known place back to the header of the film, until each track has an
// end. False if a limit or an error ended the search, or if there can be fragments that do not lead
// to the known place.
static bool search_back(const AVFormatContext *ic, int64_t known) {
    int64_t end = known, failed = -1;
    bool done = all_tracks_known(ic);
    while (!done && end - film.header_end >= FRAGMENT_MIN) {
        int64_t start = FFMAX(film.header_end, end - READ_MAX);
        int length = (int)(end - start);
        const uint8_t *bytes = input_load(start, length);
        if (!bytes)
            return false;
        for (int i = length - FRAGMENT_MIN; i >= 0 && !done; i--) {
            if (AV_RB32(bytes + i + 4) != BOX('m', 'o', 'o', 'f') ||
                AV_RB32(bytes + i + 12) != BOX('m', 'f', 'h', 'd'))
                continue;
            if (follow(start + i, known, failed)) {
                known = start + i;
                failed = -1; // that was not the start of a fragment
                done = all_tracks_known(ic);
            } else if (!input_complete()) {
                return false;
            } else {
                failed = start + i;
            }
        }
        // The start of a fragment can be divided between two of these ranges.
        end = start + FRAGMENT_MIN - 1;
    }
    return failed < 0;
}

static int64_t track_end_us(const Track *track) {
    int64_t empty = film.time_scale && track->empty_edit <= INT64_MAX
                        ? av_rescale((int64_t)track->empty_edit, track->time_scale, film.time_scale)
                        : 0;
    int64_t end = av_sat_add64(track->end.shown, track->end.shift);
    end = av_sat_add64(av_sat_sub64(end, track->media_start), empty);
    return av_rescale(end, AV_TIME_BASE, track->time_scale);
}

// An index can lack the last fragments. If they are longer than this, the search back is faster.
enum { FOLLOW_MAX = 16 << 20 };

FragmentSource fragments_read_end(const AVFormatContext *ic, StreamFacts *facts) {
    if (!film.fragmented)
        return FRAGMENTS_UNKNOWN;
    int64_t known = find_indexed_fragment();
    bool indexed = known >= film.header_end && input_size() - known <= FOLLOW_MAX &&
                   follow(known, input_size(), -1);
    if (!indexed)
        known = input_size();
    bool searched = search_back(ic, known);

    bool found = false, unclear = false;
    for (unsigned i = 0; i < ic->nb_streams && i < MAX_STREAMS; i++) {
        const AVStream *st = ic->streams[i];
        const Track *track = find_track(st->id);
        if (!track || !track->time_scale) {
            unclear |= is_wanted(st); // the header was not read to its end
            continue;
        }
        if (is_known(&track->end)) {
            facts[i].end_us = track_end_us(track);
            found = true;
        } else if (track->end.sampled) {
            unclear = true; // it can be the last one of the file
        } else if (searched && is_wanted(st) && facts[i].start != AV_NOPTS_VALUE &&
                   facts[i].duration != AV_NOPTS_VALUE) {
            // No fragment has samples of this track, so the header of the film has all of them.
            facts[i].end_us = av_rescale_q(av_sat_add64(facts[i].start, facts[i].duration),
                                           st->time_base, AV_TIME_BASE_Q);
        }
    }
    if (unclear)
        return FRAGMENTS_UNKNOWN;
    if (!found)
        return searched ? FRAGMENTS_NONE : FRAGMENTS_UNKNOWN;
    return indexed ? FRAGMENTS_INDEX : FRAGMENTS_TAIL;
}
