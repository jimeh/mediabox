// Fuzzes module/keys.c and module/film.c. An input has Options and a list of Items, which are the
// packets of the film with what the index of the file says about them. FFmpeg is a stand-in that
// gives them back, and that treats its index as the real one does. The index moves in the memory
// with every call, so that a pointer into it that is used too long is a fault.
//
// The right list is made by reading the same file from start to end. A list that does not use the
// index has to be equal. One that uses it has to be equal if the index is right. If it is wrong,
// its last entry at least has to be right, with all that comes behind it. The place of a key frame
// of Matroska can also be that of an earlier block with the same time, or not known.
//
// An MP4 file in fragments has only the first one in its index when it is opened. To complete it,
// the module reads the heads of the others, which can fail.
#include <stdlib.h>
#include <string.h>

#include "../module/film.c"
#include "../module/keys.c"

_Static_assert(sizeof(void *) == 4 && sizeof(size_t) == 4 && sizeof(long) == 4 &&
                   _Alignof(int64_t) == 8,
               "the types must be like those of wasm32");

typedef struct __attribute__((packed)) Options {
    uint8_t format;   // Matroska, MP4, AVI, or something else
    uint8_t streams;  // UINT8_MAX is too many
    uint8_t films;    // a bit for each of the first 8 streams, the others have sound
    uint8_t wanted;   // the stream that the caller chose, UINT8_MAX is none
    uint8_t best;     // the stream that FFmpeg finds best, and from the number of streams on none
    uint8_t probed;   // how many packets FFmpeg reads to find the facts, and gives again
    uint8_t listed;   // how many key frames the index of the file has
    uint8_t back;     // how many packets a seek ends too early
    uint8_t records;  // the record after this one ends the run, 0 is none
    uint8_t fails_at; // the packet that cannot be read, 0 is none
    uint8_t error;    // what is said then, and with HEADS_FAIL
    uint32_t flags;
    uint32_t start; // of the file, in microseconds
    uint32_t size;  // of the file
} Options;

enum {
    START_UNKNOWN = 1,
    SPLIT = 2,         // an MP4 file has fragments
    ANY_TIMES = 4,     // times and positions can be anything
    BEHIND = 8,        // a Matroska file has its index behind the clusters
    SEEK_FAILS = 16,   // because of the storage
    SEEK_REFUSED = 32, // because of the index
    NO_MEMORY = 64,
    TYPES_CHANGE = 128, // the file has other streams when it is opened again
    NO_FACTS = 256,
    NO_OPEN = 512,
    ODD_CLOCK = 1024,   // a time base that makes large numbers
    CUT_OFF = 2048,     // the size is where the file ends, and not all items are in it
    ELSEWHERE = 4096,   // the samples of an MP4 file are in another one
    UNMARKED = 8192,    // its header does not say which are key frames
    PARSED = 16384,     // FFmpeg has a parser for the film, which decides what is a key frame
    HEADS_FAIL = 32768, // the heads of all fragments cannot be read
};

typedef struct __attribute__((packed)) Item {
    uint8_t flags;
    int64_t time;
    int64_t position;
    uint32_t length; // of the picture
    uint8_t fault;   // what is wrong with its entry in the index
    int8_t by;
} Item;

enum {
    KEY = 1, // the file marks it as a key frame
    OTHER_STREAM = 2,
    NO_PTS = 4,
    NO_DTS = 8,
    NO_PACKET = 16,    // it is damaged, so only the index has it
    SET_TIME = 32,     // the clock is set, and does not go on
    SAME_CLUSTER = 64, // of Matroska
    PARSED_KEY = 128,  // the parser says that this is a key frame
};

enum {
    FAULT_NONE,
    FAULT_ITEM,    // the entry has the place of another item
    FAULT_BYTES,   // it has a place that is some bytes off
    FAULT_TIME,    // it has another time
    FAULT_MISSING, // it is not there
    FAULTS,
};

enum { STREAMS_MAX = MAX_STREAMS + 4, ITEMS_MAX = 512 };

static Options options;
static Item items[ITEMS_MAX];
static int64_t places[ITEMS_MAX]; // where FFmpeg reads to find an item again
static int item_count;

static struct {
    AVFormatContext context;
    AVInputFormat format;
    AVIOContext io;
    AVStream *list[STREAMS_MAX];
    int next, read;     // the packet to give and the one to read, which FFmpeg can have done before
    int64_t skip_until; // after a seek in Matroska, no packet before this time is given
    int64_t shift;      // after a seek in AVI, how far its count of the pictures is off
    bool skips, waits;  // the demuxer until a block that is marked, and FFmpeg for its packet
    struct {
        int64_t time;
        bool key, given, cut;
    } packets[ITEMS_MAX]; // that were read
    int opened, seeks;
    bool jumps; // FFmpeg jumps from head to head
    bool heads; // it has read those of all fragments, or failed
    bool lost;  // and has not gone anywhere else since then
    bool closed;
    bool failed;  // the storage
    bool is_over; // an error has ended the job
    AVPacket packet;
} fake;
static FFStream streams[STREAMS_MAX];
static AVCodecParameters parameters[STREAMS_MAX];

typedef struct List {
    KeyFrame list[2 * ITEMS_MAX];
    int items[2 * ITEMS_MAX]; // which ones these are, for the right list
    int length;
} List;

static List expected, described; // the right list, and what the index of the file has
static bool places_grow;         // in all of that index, also from one picture to the next in AVI

static struct {
    int count;
    bool over;
    int film; // -1 until it is known
    bool indexed;
    KeyFrame list[2 * ITEMS_MAX];
    int length;
} sent;

static void check(bool right, const char *text) {
    if (right)
        return;
    fprintf(stderr, "FAULT: %s\n", text);
    abort();
}

// The first opening has this one.
static int64_t start_of_file(void) {
    if (options.flags & START_UNKNOWN)
        return AV_NOPTS_VALUE;
    int64_t start = (int32_t)options.start;
    return options.flags & ANY_TIMES ? (int64_t)((uint64_t)start << 32) : start;
}

static bool is_format(Format format) {
    static const Format formats[] = {FORMAT_MATROSKA, FORMAT_MP4, FORMAT_AVI, FORMAT_OTHER};
    return formats[options.format % 4] == format;
}

static bool is_fragmented(void) {
    return is_format(FORMAT_MP4) && options.flags & SPLIT;
}

// --- the host ---

int32_t mediabox_record(int32_t kind, const void *data, int32_t length) {
    check(!sent.over, "it goes on after the end of the run");
    const uint8_t *p = data;
    if (kind == RECORD_KEY_FRAMES_FROM) {
        check(sent.film < 0 && length == 8, "this record is wrong here");
        sent.film = (int)AV_RL32(p);
        check(sent.film >= 0 && sent.film < MAX_STREAMS && AV_RL32(p + 4) <= 1, "it is not valid");
        check(options.wanted == UINT8_MAX || sent.film == options.wanted, "this is another film");
        sent.indexed = AV_RL32(p + 4);
    } else {
        check(kind == RECORD_KEY_FRAMES && sent.film >= 0, "this record is wrong here");
        check(length > 0 && length <= RECORD_MAX && length % ENTRY_SIZE == 0,
              "it has a wrong size");
        for (int i = 0; i < length; i += ENTRY_SIZE) {
            int64_t us = (int64_t)AV_RL64(p + i);
            KeyFrame key = {.time = (int64_t)AV_RL64(p + i + 8),
                            .position = (int64_t)AV_RL64(p + i + 16)};
            check(us >= -MOMENT_MAX && us <= MOMENT_MAX && key.time != AV_NOPTS_VALUE,
                  "the host refuses this time");
            int64_t start = start_of_file(), shown = 0;
            shown = av_rescale_q(key.time, fake.list[sent.film]->time_base, AV_TIME_BASE_Q);
            bool usable = start >= -MOMENT_MAX && start <= MOMENT_MAX;
            check(us == av_sat_sub64(shown, usable ? start : 0),
                  "this is not the time after the start of the file");
            check(key.position >= -1 && key.position < input_size(), "this is not in the file");
            int64_t fragment = (int64_t)AV_RL64(p + i + 24);
            check(fragment == (is_fragmented() && key.position >= 0 ? key.position : -1),
                  "this is another fragment");
            check(sent.length < 2 * ITEMS_MAX, "there are more key frames than packets");
            sent.list[sent.length++] = key;
        }
    }
    if (options.records && ++sent.count > options.records) {
        sent.over = true;
        return -1;
    }
    return 0;
}

// --- the other parts of the module ---

void log_warning(const char *text) {
    (void)text;
}

bool stream_is_moving(const AVStream *st) {
    return st->codecpar->codec_type == AVMEDIA_TYPE_VIDEO;
}

bool fragments_possible(const AVFormatContext *ic) {
    (void)ic;
    check(is_format(FORMAT_MP4), "this is no MP4 file");
    return is_fragmented();
}

// Each picture is at the start of its own one.
int64_t fragments_place(const AVFormatContext *ic, int64_t position) {
    (void)ic;
    check(is_format(FORMAT_MP4), "this is no MP4 file");
    return is_fragmented() && position >= 0 ? position : -1;
}

SampleTable fragments_sample_table(const AVFormatContext *ic, const AVStream *st) {
    (void)ic, (void)st;
    check(is_format(FORMAT_MP4), "this is no MP4 file");
    if (options.flags & ELSEWHERE)
        return SAMPLES_ELSEWHERE;
    return options.flags & UNMARKED ? SAMPLES_UNMARKED : SAMPLES_MARKED;
}

int64_t input_size(void) {
    return options.size;
}

void input_reset(AVFormatContext *ic) {
    ic->pb->error = 0;
}

bool input_complete(void) {
    return !fake.failed;
}

void input_expect_jumps(AVFormatContext *ic) {
    (void)ic;
    check(is_fragmented(), "there is nothing to jump over");
    fake.jumps = true;
}

bool input_is(const AVFormatContext *ic, const char *name) {
    return !strncmp(ic->iformat->name, name, strlen(name));
}

// --- the index ---

// Moves the index, and gives place for one more entry.
static void move_index(FFStream *sti) {
    size_t size = sti->nb_index_entries * sizeof *sti->index_entries;
    AVIndexEntry *moved = malloc(size + sizeof *moved);
    if (size)
        memcpy(moved, sti->index_entries, size);
    free(sti->index_entries);
    sti->index_entries = moved;
}

static AVIndexEntry *find_entry(const FFStream *sti, int64_t time) {
    for (int i = 0; i < sti->nb_index_entries; i++)
        if (sti->index_entries[i].timestamp == time)
            return &sti->index_entries[i];
    return NULL;
}

// Like ff_add_index_entry(), it sorts by time and replaces an entry that has the same one. The
// index of an MP4 file is made in another way, and keeps the order of its samples.
static void add_to_index(FFStream *sti, int64_t time, int64_t position, uint32_t length, bool key) {
    if (time == AV_NOPTS_VALUE)
        return;
    move_index(sti);
    AVIndexEntry *entry = is_format(FORMAT_MP4) ? NULL : find_entry(sti, time);
    if (!entry) {
        int at = sti->nb_index_entries++;
        while (!is_format(FORMAT_MP4) && at && sti->index_entries[at - 1].timestamp > time) {
            sti->index_entries[at] = sti->index_entries[at - 1];
            at--;
        }
        entry = &sti->index_entries[at];
    }
    memset(entry, 0, sizeof *entry);
    entry->pos = position;
    entry->timestamp = time;
    // FFmpeg takes sizes of up to 30 bits, and half of them become negative.
    uint32_t bits = length & 0x3FFFFFFF;
    entry->size = (int)bits - (bits >> 29 ? 1 << 30 : 0);
    entry->flags = key ? AVINDEX_KEYFRAME : 0;
}

static int film_of_fake(void) {
    int count = (int)FFMIN(fake.context.nb_streams, MAX_STREAMS);
    int best = options.wanted != UINT8_MAX ? options.wanted : options.best;
    if (best < count && stream_is_moving(fake.list[best]))
        return best;
    for (int i = 0; options.wanted == UINT8_MAX && i < count; i++)
        if (stream_is_moving(fake.list[i]))
            return i;
    return -1;
}

static FFStream *film_stream(void) {
    int film = film_of_fake();
    return film < 0 ? NULL : &streams[film];
}

static int64_t head_of_format(void) {
    // Something of the cluster comes before its first block.
    return is_format(FORMAT_AVI) ? CHUNK_HEAD : is_format(FORMAT_MATROSKA);
}

// Whether all of a picture is in the file.
static bool is_there(const Item *item) {
    return options.flags & ANY_TIMES ||
           item->position + head_of_format() + item->length <= options.size;
}

// Whether the file ends inside of a picture. FFmpeg gives that part, but not of a block of
// Matroska.
static bool is_part_there(const Item *item) {
    return !is_there(item) && !is_format(FORMAT_MATROSKA) &&
           item->position + head_of_format() < options.size;
}

// Whether the file says that this is a key frame. Without a list, FFmpeg takes all samples of an
// MP4 file for one until it has parsed them.
static bool is_marked(const Item *item) {
    return item->flags & KEY || (is_format(FORMAT_MP4) && options.flags & UNMARKED);
}

// Adds what the index of the file has. That of Matroska only has key frames, also those that only
// the parser finds. That of AVI has no times, so they are counted, and one that is missing makes
// all later ones wrong. Without the index of all fragments, there is only the first one.
static void read_index_of_file(FFStream *sti) {
    int listed = is_fragmented() && !fake.heads ? FFMIN(options.listed, 1) : options.listed;
    bool samples = is_format(FORMAT_MP4) && !(options.flags & SPLIT);
    int64_t counted = 0;
    for (int i = 0, keys = 0; sti && i < item_count; i++) {
        const Item *item = &items[i];
        if (item->flags & OTHER_STREAM)
            continue;
        bool key = is_marked(item);
        if (is_format(FORMAT_MATROSKA) && options.flags & PARSED)
            key |= item->flags & PARSED_KEY;
        if (key && ++keys > listed && !samples)
            break;
        if (!keys && !samples)
            continue;
        uint8_t fault = is_format(FORMAT_MP4) ? FAULT_NONE : item->fault % FAULTS;
        if (fault == FAULT_MISSING || (!key && is_format(FORMAT_MATROSKA)))
            continue;
        int64_t time = item->time, place = places[i];
        if (is_format(FORMAT_AVI) && !(options.flags & ANY_TIMES))
            time = counted++;
        else if (fault == FAULT_TIME)
            time = av_sat_add64(time, item->by);
        if (fault == FAULT_ITEM)
            place = places[av_clip(i + item->by, 0, item_count - 1)];
        else if (fault == FAULT_BYTES)
            place = av_sat_add64(place, item->by);
        add_to_index(sti, time, place, item->length, key);
    }
}

// Gives the error that the options say, which ends the job if it is one of the first two or the
// storage has failed. Too little memory for the heads of all fragments does not.
static int fail(AVIOContext *io) {
    static const int errors[] = {AVERROR_EXIT, AVERROR(ENOMEM), AVERROR_INVALIDDATA, AVERROR_EOF};
    if (options.error & 4) {
        io->error = AVERROR_EXIT;
        fake.failed = true;
    }
    fake.is_over = fake.failed || options.error % 4 < (fake.heads ? 1 : 2);
    return errors[options.error % 4];
}

int input_open(AVFormatContext **result, uint64_t extension) {
    (void)extension;
    static const char *const names[] = {"matroska,webm", "mov,mp4,m4a,3gp,3g2,mj2", "avi",
                                        "mpegts"};
    check(fake.opened < 2, "it opens the file again and again");
    check(!fake.opened || (fake.closed && sent.film < 0),
          "it was not closed, or has sent something");
    check(!fake.is_over && !fake.failed, "it goes on after an error that ends the job");
    fake.opened++;
    fake.closed = fake.skips = fake.waits = fake.jumps = fake.heads = fake.lost = false;
    fake.next = fake.read = fake.seeks = 0;
    fake.shift = 0;
    *result = NULL;
    if (options.flags & NO_OPEN)
        return AVERROR_INVALIDDATA;
    AVFormatContext *ic = &fake.context;
    memset(ic, 0, sizeof *ic);
    *result = ic;
    fake.format.name = names[options.format % 4];
    ic->iformat = &fake.format;
    ic->pb = &fake.io;
    ic->pb->error = 0;
    ic->streams = fake.list;
    ic->nb_streams = options.streams == UINT8_MAX ? STREAMS_MAX : options.streams;
    ic->start_time = start_of_file();
    if (is_fragmented())
        ic->flags = AVFMT_FLAG_IGNIDX;
    uint8_t films = options.films;
    if (options.flags & TYPES_CHANGE && fake.opened > 1)
        films = (uint8_t)(films << 1);
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        AVStream *st = fake.list[i] = &streams[i].pub;
        streams[i].nb_index_entries = 0;
        st->index = (int)i;
        st->discard = AVDISCARD_DEFAULT;
        st->time_base =
            options.flags & ODD_CLOCK ? (AVRational){INT32_MAX, 1} : (AVRational){1, 1000};
        st->codecpar = &parameters[i];
        st->codecpar->codec_type =
            i < 8 && films >> i & 1 ? AVMEDIA_TYPE_VIDEO : AVMEDIA_TYPE_AUDIO;
    }
    // Other films have an index too.
    for (unsigned i = 0; i < ic->nb_streams && i < 8; i++)
        if (stream_is_moving(fake.list[i]) && &streams[i] != film_stream())
            add_to_index(&streams[i], 77, 0, 1, true);
    if (!is_format(FORMAT_OTHER) && !(is_format(FORMAT_MATROSKA) && options.flags & BEHIND))
        read_index_of_file(film_stream());
    return 0;
}

void input_close(AVFormatContext **ic) {
    check(*ic == &fake.context && !fake.closed, "it closes another file");
    fake.closed = true;
    *ic = NULL;
}

// --- FFmpeg ---

void av_log(void *context, int level, const char *format, ...) {
    (void)context, (void)level, (void)format;
}

// Reads the next packet as the format does it, with what that changes in the index.
static void read_item(void) {
    const Item *item = &items[fake.read];
    int64_t place = places[fake.read];
    FFStream *sti = film_stream();
    typeof(fake.packets[0]) *packet = &fake.packets[fake.read++];
    bool parsed = options.flags & PARSED, marked = is_marked(item);
    packet->given = !(item->flags & NO_PACKET);
    packet->cut = !is_there(item);
    packet->key = parsed ? item->flags & PARSED_KEY : marked;
    packet->time = item->time;
    if (item->flags & OTHER_STREAM || !(packet->given || is_format(FORMAT_MATROSKA)))
        return;
    if (is_format(FORMAT_MATROSKA)) {
        // The real place replaces that of the index, but the parser comes too late for that. The
        // demuxer adds a block before it looks for a picture in it.
        if (marked)
            add_to_index(sti, item->time, place, 0, true);
        if (fake.skips) {
            bool late = item->time >= fake.skip_until;
            packet->given &= late;
            fake.skips = !(late && marked);
        }
        // FFmpeg also waits for a packet that is marked, but not if there is a parser.
        if (fake.waits && !parsed) {
            packet->given &= marked;
            fake.waits = !packet->given;
        }
    } else if (is_format(FORMAT_AVI)) {
        // It only adds what is behind the index, and takes it for a key frame until it has looked
        // into it, as only the parser can. Without one, nothing checks what the index says about a
        // picture.
        packet->time = av_sat_add64(item->time, fake.shift);
        int count = sti->nb_index_entries;
        if (!count || sti->index_entries[count - 1].pos < place)
            add_to_index(sti, packet->time, place, item->length, true);
        AVIndexEntry *entry = find_entry(sti, packet->time);
        if (entry && entry == &sti->index_entries[sti->nb_index_entries - 1] && parsed &&
            !packet->key)
            entry->flags = 0;
        if (!parsed)
            packet->key = entry && entry->flags & AVINDEX_KEYFRAME;
    } else if (is_format(FORMAT_MP4)) {
        // A fragment that was not known yet.
        int count = sti->nb_index_entries;
        if (!count || sti->index_entries[count - 1].pos < place)
            add_to_index(sti, item->time, place, item->length, marked);
    }
}

static bool can_read(int i) {
    return i < item_count && (is_there(&items[i]) || is_part_there(&items[i])) &&
           !(options.flags & ELSEWHERE);
}

int avformat_find_stream_info(AVFormatContext *ic, AVDictionary **options_) {
    (void)options_;
    check(!is_format(FORMAT_OTHER) == (ic->max_index_size == INT_MAX),
          "the index has the wrong size");
    while (film_stream() && fake.read < options.probed && can_read(fake.read))
        read_item();
    return options.flags & NO_FACTS ? AVERROR(ENOMEM) : 0;
}

int av_find_best_stream(AVFormatContext *ic, enum AVMediaType type, int wanted, int related,
                        const AVCodec **decoder, int flags) {
    (void)type, (void)wanted, (void)related, (void)decoder, (void)flags;
    check(fake.opened == 1, "it could choose another film");
    return options.best < ic->nb_streams ? options.best : AVERROR_STREAM_NOT_FOUND;
}

int avformat_index_get_entries_count(const AVStream *st) {
    return cffstream(st)->nb_index_entries;
}

const AVIndexEntry *avformat_index_get_entry(AVStream *st, int at) {
    FFStream *sti = ffstream(st);
    move_index(sti);
    return at >= 0 && at < sti->nb_index_entries ? &sti->index_entries[at] : NULL;
}

int av_add_index_entry(AVStream *st, int64_t position, int64_t time, int size, int distance,
                       int flags) {
    (void)distance;
    check(ffstream(st) == film_stream(), "this is another stream");
    add_to_index(ffstream(st), time, position, (uint32_t)size, flags & AVINDEX_KEYFRAME);
    return 0;
}

int av_index_search_timestamp(AVStream *st, int64_t time, int flags) {
    const FFStream *sti = ffstream(st);
    check(sti == film_stream() && flags & AVSEEK_FLAG_BACKWARD, "this is another search");
    int found = -1;
    for (int i = 0; i < sti->nb_index_entries; i++)
        if (sti->index_entries[i].timestamp <= time &&
            (flags & AVSEEK_FLAG_ANY || sti->index_entries[i].flags & AVINDEX_KEYFRAME))
            found = i;
    return found;
}

static int first_item_from(int64_t place) {
    int i = 0;
    while (i < item_count && (places[i] < place || items[i].flags & OTHER_STREAM))
        i++;
    return i;
}

// Goes to where the entry points, whatever is there.
int av_seek_frame(AVFormatContext *ic, int stream, int64_t time, int flags) {
    FFStream *sti = film_stream();
    check(stream == film_of_fake() && flags == AVSEEK_FLAG_BACKWARD, "this is another seek");
    check(!is_format(FORMAT_OTHER), "this format has no index");
    if (is_format(FORMAT_MATROSKA)) {
        if (!fake.seeks++ && options.flags & BEHIND)
            read_index_of_file(sti);
        check(sti->nb_index_entries, "there is nothing to seek to");
        time = FFMAX(time, sti->index_entries[0].timestamp);
    }
    if (options.flags & SEEK_FAILS) {
        ic->pb->error = AVERROR_EXIT;
        fake.failed = true;
    }
    if (options.flags & (SEEK_FAILS | SEEK_REFUSED))
        return -1;
    int found = av_index_search_timestamp(fake.list[stream], time, flags);
    if (found < 0)
        return AVERROR_INVALIDDATA;
    const AVIndexEntry *entry = &sti->index_entries[found];
    int64_t place = entry->pos;
    check(!is_format(FORMAT_MATROSKA) || found < sti->nb_index_entries - 1 ||
              place >= options.size || options.flags & ANY_TIMES,
          "FFmpeg reads the whole file for this seek");
    fake.next = FFMAX(first_item_from(place) - options.back, 0);
    fake.skips = fake.waits = is_format(FORMAT_MATROSKA);
    fake.skip_until = entry->timestamp;
    if (is_format(FORMAT_AVI)) {
        // The time of the first picture there is that of the first entry from there on.
        while (fake.next < item_count && items[fake.next].flags & OTHER_STREAM)
            fake.next++;
        if (fake.next < item_count)
            place = FFMIN(place, places[fake.next]);
        while (found > 0 && sti->index_entries[found - 1].pos >= place)
            found--;
        int first = first_item_from(place);
        if (first < item_count)
            fake.shift = av_sat_sub64(sti->index_entries[found].timestamp, items[first].time);
    }
    fake.read = fake.next;
    fake.lost = false;
    return 0;
}

AVPacket *av_packet_alloc(void) {
    return &fake.packet;
}

void av_packet_unref(AVPacket *packet) {
    memset(packet, 0, sizeof *packet);
}

// Completes the index. FFmpeg is at the end of the file then.
bool fragments_read_heads(AVFormatContext *ic, const AVStream *st, AVPacket *packet, int *err) {
    check(is_fragmented() && fake.jumps && !fake.heads, "there is nothing to read");
    check(cffstream(st) == film_stream() && packet == &fake.packet, "this is another stream");
    for (unsigned i = 0; i < ic->nb_streams; i++)
        check(fake.list[i]->discard == AVDISCARD_ALL, "FFmpeg reads the data of this stream");
    fake.heads = fake.lost = true;
    *err = options.flags & HEADS_FAIL ? fail(ic->pb) : AVERROR_EOF;
    if (options.flags & HEADS_FAIL)
        return false;
    film_stream()->nb_index_entries = 0;
    read_index_of_file(film_stream());
    return true;
}

int av_read_frame(AVFormatContext *ic, AVPacket *packet) {
    check(!fake.closed, "the file is closed");
    check(!fake.lost, "it goes on from the end of the file");
    int at = 0;
    do {
        if (options.fails_at && fake.next + 1 >= options.fails_at)
            return fail(ic->pb);
        if (!can_read(fake.next))
            return AVERROR_EOF;
        at = fake.next++;
        if (at == fake.read)
            read_item();
    } while (!fake.packets[at].given);
    const Item *item = &items[at];
    int film = film_of_fake();
    packet->stream_index = item->flags & OTHER_STREAM ? film + 1 : film;
    packet->flags = (fake.packets[at].key ? AV_PKT_FLAG_KEY : 0) |
                    (fake.packets[at].cut ? AV_PKT_FLAG_CORRUPT : 0);
    // MP4 and AVI are found by the time of decoding, and the others by that of showing.
    bool decoded = is_format(FORMAT_MP4) || is_format(FORMAT_AVI);
    packet->pts = decoded ? 7 : fake.packets[at].time;
    packet->dts = decoded ? fake.packets[at].time : 7;
    if (options.flags & ANY_TIMES && item->flags & NO_PTS)
        packet->pts = AV_NOPTS_VALUE;
    if (options.flags & ANY_TIMES && item->flags & NO_DTS)
        packet->dts = AV_NOPTS_VALUE;
    packet->pos = av_sat_add64(item->position, head_of_format());
    if (film_stream())
        move_index(film_stream());
    return 0;
}

void *av_malloc_array(size_t count, size_t size) {
    check(count && count <= 2 * ITEMS_MAX, "this is another array");
    return options.flags & NO_MEMORY ? NULL : malloc(count * size); // of the right size
}

void av_freep(void *pointer) {
    free(*(void **)pointer);
    *(void **)pointer = NULL;
}

// --- the job ---

// Reads the items. Unless anything is allowed, positions grow and fit into the file, and the times
// are those that the format can have: AVI counts, and MP4 does not go back.
static void read_items(const uint8_t *data, size_t size) {
    item_count = (int)FFMIN(size / sizeof *items, ITEMS_MAX);
    memcpy(items, data, item_count * sizeof *items);
    int64_t time = -5, position = 0, counted = 0;
    for (int i = 0; i < item_count; i++) {
        Item *item = &items[i];
        places[i] = item->position;
        if (options.flags & ANY_TIMES)
            continue;
        item->flags &= KEY | OTHER_STREAM | SET_TIME | SAME_CLUSTER | PARSED_KEY |
                       (is_format(FORMAT_MATROSKA) ? NO_PACKET : 0);
        if (item->flags & SET_TIME && !is_format(FORMAT_MP4))
            time = item->time & 0xfff;
        else
            time += item->time & 0xfff;
        item->time = time;
        if (is_format(FORMAT_AVI))
            item->time = item->flags & OTHER_STREAM ? 0 : counted++;
        item->position = position += 1 + (item->position & 0xfff);
        item->length = item->length & 0xfff;
        if (is_format(FORMAT_AVI)) // has no entry for an empty one, and gives none
            item->length |= 1;
        bool same = is_format(FORMAT_MATROSKA) && item->flags & SAME_CLUSTER && i;
        places[i] = same ? places[i - 1] : position;
        position += CHUNK_HEAD + item->length;
    }
    if (!(options.flags & ANY_TIMES))
        options.size = options.flags & CUT_OFF ? options.size % (uint32_t)(position + 1) : 1 << 30;
}

static void start_again(void) {
    for (int i = 0; i < 8; i++) { // no other one is a film
        free(streams[i].index_entries);
        streams[i].index_entries = NULL;
        streams[i].nb_index_entries = 0;
    }
    memset(&fake, 0, sizeof fake);
}

// An empty picture can begin where the file ends, which is no position in it.
static int64_t position_in_list(int64_t position) {
    return position >= 0 && position < options.size ? position : -1;
}

// Whether the header of an MP4 file has all pictures.
static bool has_table(void) {
    return is_format(FORMAT_MP4) && !(options.flags & SPLIT);
}

// Finds what the index of the file has of the pictures that are in the file.
static void find_described(void) {
    described.length = 0;
    AVFormatContext *ic = NULL;
    if (input_open(&ic, 0) < 0 || !film_stream() || (is_fragmented() && options.flags & HEADS_FAIL))
        return;
    FFStream *sti = film_stream();
    if (is_fragmented()) {
        sti->nb_index_entries = 0;
        fake.heads = true;
    }
    if (is_fragmented() || (is_format(FORMAT_MATROSKA) && options.flags & BEHIND))
        read_index_of_file(sti);
    places_grow = true;
    for (int i = 0; i < sti->nb_index_entries; i++) {
        const AVIndexEntry *entry = &sti->index_entries[i];
        int64_t before = i ? entry[-1].pos : INT64_C(-1);
        bool shared = is_format(FORMAT_MATROSKA) && entry->pos == before;
        if (entry->pos < 0 || (entry->pos <= before && !shared))
            places_grow = false;
        if (!(entry->flags & AVINDEX_KEYFRAME))
            continue;
        int64_t length = is_format(FORMAT_MATROSKA) ? 1 : entry->size;
        length += is_format(FORMAT_AVI) ? CHUNK_HEAD : 0;
        if (entry->pos >= 0 && entry->pos + length <= options.size)
            described.list[described.length++] =
                (KeyFrame){.time = entry->timestamp, .position = position_in_list(entry->pos)};
    }
}

// Finds what the module should, by reading the file from start to end as for its packets.
static void find_expected(void) {
    expected.length = 0;
    AVFormatContext *ic = NULL;
    AVPacket packet = {0};
    if (input_open(&ic, 0) < 0 || !film_stream())
        return;
    ic->max_index_size = is_format(FORMAT_OTHER) ? 0 : INT_MAX;
    avformat_find_stream_info(ic, NULL);
    while (av_read_frame(ic, &packet) >= 0)
        if (packet.stream_index == film_of_fake() && packet.flags & AV_PKT_FLAG_KEY) {
            int at = fake.next - 1;
            expected.items[expected.length] = at;
            expected.list[expected.length++] =
                (KeyFrame){.time = fake.packets[at].time, .position = position_in_list(places[at])};
        }
}

static bool same_key_frame(KeyFrame a, KeyFrame b) {
    return a.time == b.time && a.position == b.position;
}

// Whether this is that key frame of the right list. FFmpeg has no place of a block of Matroska that
// the file does not mark, so it can have that of an earlier one with the same time, from where
// reading on comes to it too. And it can have read a later one with the same time before it gave
// the first packet, and then the place of the earlier one is lost.
static bool is_expected(KeyFrame got, int at) {
    if (same_key_frame(got, expected.list[at]))
        return true;
    if (!is_format(FORMAT_MATROSKA) || got.time != expected.list[at].time)
        return false;
    int own = expected.items[at];
    bool known = items[own].flags & KEY;
    for (int i = 0; i < item_count; i++) {
        if (items[i].time != got.time || (items[i].flags & (KEY | OTHER_STREAM)) != KEY)
            continue;
        if (i < own && !(items[own].flags & KEY) && places[i] == got.position)
            return true;
        if (i > own && i < options.probed)
            known = false;
    }
    return !known && got.position == -1;
}

// Whether the list, from one key frame on, is the end of the right one.
static bool ends_right(int from, int from_expected) {
    if (sent.length - from != expected.length - from_expected)
        return false;
    for (int i = from; i < sent.length; i++)
        if (!is_expected(sent.list[i], i - from + from_expected))
            return false;
    return true;
}

// Whether only the parser finds a key frame with this time. The index lacks it, also if it has
// another one with the same time in the same cluster.
static bool lacks_key_frame(int64_t time) {
    for (int i = 0; i < item_count; i++)
        if (options.flags & PARSED && items[i].time == time &&
            (items[i].flags & (PARSED_KEY | KEY | OTHER_STREAM)) == PARSED_KEY)
            return true;
    return false;
}

static bool index_is_right(void) {
    if (!described.length || described.length > expected.length)
        return false;
    for (int i = 0; i < described.length; i++)
        if (!same_key_frame(described.list[i], expected.list[i]) ||
            lacks_key_frame(described.list[i].time))
            return false;
    return true;
}

static bool samples_are_missing(void) {
    if (!has_table() || options.flags & ELSEWHERE)
        return false;
    for (int i = 0; i < item_count; i++)
        if (!(items[i].flags & OTHER_STREAM) && !is_there(&items[i]))
            return true;
    return false;
}

// Whether FFmpeg has read a key frame of a Matroska file before it gave the first packet that is
// not where the index says. If it has read more than one with the same time, it only knows the
// last.
static bool is_contradicted(KeyFrame entry) {
    int64_t place = entry.position;
    for (int i = 0; i < options.probed && can_read(i); i++)
        if (items[i].flags & KEY && !(items[i].flags & OTHER_STREAM) && items[i].time == entry.time)
            place = places[i];
    return is_format(FORMAT_MATROSKA) && place != entry.position;
}

static void check_index(void) {
    int count = described.length;
    check(!is_format(FORMAT_MP4) || !(options.flags & (UNMARKED | ELSEWHERE)),
          "the header does not say which are key frames in this file");
    check(sent.length >= count, "it lists less than the index has");
    if (!count) {
        check(!sent.length && samples_are_missing(), "there is nothing in the index");
        return;
    }
    for (int i = 0; i < count; i++) {
        check(same_key_frame(sent.list[i], described.list[i]), "this is not what the index has");
        check(!is_contradicted(sent.list[i]), "the file has shown that the index is wrong");
    }
    if (has_table()) { // says what the key frames are, and the parser can only say something else
        check(sent.length == count, "this is not in the header");
        return;
    }
    check(places_grow, "the places of the index show that it is wrong");
    if (index_is_right()) {
        check(ends_right(0, 0), "the index is right, and the list is not");
        return;
    }
    bool found = false;
    if (is_format(FORMAT_AVI)) // the times are counted from the index, so only the place is known
        for (int i = 0; i < item_count; i++)
            found |= !(items[i].flags & OTHER_STREAM) && places[i] == sent.list[count - 1].position;
    for (int i = 0; i < expected.length; i++)
        found |= is_expected(sent.list[count - 1], i) && ends_right(count, i + 1);
    check(found, "the last entry of the index is wrong, or what comes behind it");
}

// Whether there is no reason to doubt the index, so that the file does not have to be read twice.
static bool index_is_certain(void) {
    if (options.flags & (SEEK_REFUSED | UNMARKED | ELSEWHERE) || !index_is_right())
        return false;
    int64_t last = INT64_MIN;
    for (int i = 0; i < item_count; i++) {
        if (items[i].fault % FAULTS)
            return false;
        if (items[i].flags & OTHER_STREAM)
            continue;
        if (options.flags & PARSED && !(items[i].flags & KEY) != !(items[i].flags & PARSED_KEY))
            return false; // the file marks another picture than the parser
        if (!(items[i].flags & KEY))
            continue;
        if (items[i].time <= last)
            return false; // the clock went back, also if that is behind the end of the file
        last = items[i].time;
    }
    return true;
}

// The file may only be opened again if the index is refused.
static void check_openings(void) {
    bool refused = !sent.indexed && !has_table() && !is_format(FORMAT_OTHER);
    check(fake.opened == 1 || (fake.opened == 2 && refused), "it opens the file too often");
    check(!sent.indexed || fake.heads == is_fragmented(), "this is not the whole index");
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
    if (size < sizeof options)
        return -1;
    memcpy(&options, data, sizeof options);
    read_items(data + sizeof options, size - sizeof options);
    memset(&sent, 0, offsetof(typeof(sent), list));
    sent.film = -1;
    sent.length = 0;
    entry_count = 0;
    const uint32_t faults =
        ANY_TIMES | SEEK_FAILS | NO_MEMORY | TYPES_CHANGE | NO_FACTS | NO_OPEN | ODD_CLOCK;
    bool healthy = !(options.flags & faults) && !options.fails_at && !options.records;
    // Then the job ends, and nobody knows what the file has.
    if (options.flags & HEADS_FAIL && (options.error & 4 || options.error % 4 < 1))
        healthy = false;
    start_again();
    if (healthy) {
        find_described();
        start_again();
        find_expected();
    }
    start_again();

    int64_t wanted = options.wanted == UINT8_MAX ? NOT_SET : options.wanted;
    int err = keys_run(0, wanted);
    check(!entry_count || sent.over, "some key frames were not sent");
    check(!err || err < 0, "this is no error");
    check(err < 0 || sent.film >= 0, "nobody knows which film this is");
    check(!sent.over || err < 0, "the end of the run is no error");
    if (!healthy || film_of_fake() < 0)
        return 0;
    check(err == (samples_are_missing() ? AVERROR_INVALIDDATA : 0),
          "it does not say what is missing, or a healthy file has an error");
    check_openings();
    if (sent.indexed)
        check_index();
    else
        check(ends_right(0, 0), "this is not what the file has");
    check(sent.indexed || !index_is_certain(), "it does not use the index, without a reason");
    return 0;
}
