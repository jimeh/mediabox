// Fuzzes module/keys.c. An input has Options and a list of Items: the packets of the film, and
// other entries of its index. FFmpeg is a stand-in that gives them back. Its index moves in the
// memory with every call, so that a pointer into it that is used too long is a fault.
//
// If the index is right, the module must give exactly the key frames of the packets. That of an
// MP4 file without fragments is all that there is, so there it must give those whose pictures lie
// in the file.
#include <stdlib.h>
#include <string.h>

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
    uint8_t probed;   // how many packets FFmpeg has read to find the facts
    uint8_t listed;   // how many key frames the index has
    uint8_t in_front; // how many of these it has after opening
    uint8_t back;     // how many packets a seek ends too early
    uint8_t records;  // the record after this one ends the run, 0 is none
    uint8_t fails_at; // the packet that cannot be read, 0 is none
    uint8_t error;    // what is said then
    uint16_t flags;
    uint32_t start; // of the file, in microseconds
    uint32_t size;  // of the file
} Options;

enum {
    START_UNKNOWN = 1,
    SPLIT = 2,         // an MP4 file has fragments
    ANY_TIMES = 4,     // times and positions can be anything
    WRONG_LAST = 8,    // the last entry of the index has a time that no packet has
    SEEK_FAILS = 16,   // because of the storage
    SEEK_REFUSED = 32, // because of the index
    NO_MEMORY = 64,
    TYPES_CHANGE = 128, // the file has other streams when it is opened again
    NO_FACTS = 256,
    NO_OPEN = 512,
    ODD_CLOCK = 1024, // a time base that makes large numbers
    CUT_OFF = 2048,   // the size is where the file ends, and not all items are in it
};

typedef struct __attribute__((packed)) Item {
    uint8_t flags;
    int64_t time;
    int64_t position;
    uint32_t length; // of the picture
} Item;

enum { KEY = 1, OTHER_STREAM = 2, NO_PTS = 4, NO_DTS = 8, ONLY_INDEX = 16, HIGH_TIME = 32 };

enum { STREAMS_MAX = MAX_STREAMS + 4, ITEMS_MAX = 512 };

static Options options;
static Item items[ITEMS_MAX];
static int item_count;

static struct {
    AVFormatContext context;
    AVInputFormat format;
    AVIOContext io;
    AVStream streams[STREAMS_MAX], *list[STREAMS_MAX];
    AVCodecParameters parameters[STREAMS_MAX];
    AVIndexEntry *index; // of the film
    int index_count;
    int next; // packet
    int opened, seeks;
    bool closed;
    AVPacket packet;
} fake;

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
            check(key.position >= -1 && key.position < input_size(), "this is not in the file");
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

bool fragments_present(const AVFormatContext *ic) {
    (void)ic;
    return options.flags & SPLIT;
}

int64_t input_size(void) {
    return options.size;
}

void input_reset(AVFormatContext *ic) {
    ic->pb->error = 0;
}

bool input_is(const AVFormatContext *ic, const char *name) {
    return !strncmp(ic->iformat->name, name, strlen(name));
}

// Moves the index, and gives place for one more entry.
static void move_index(void) {
    size_t size = fake.index_count * sizeof *fake.index;
    AVIndexEntry *moved = malloc(size + sizeof *moved);
    if (size)
        memcpy(moved, fake.index, size);
    free(fake.index);
    fake.index = moved;
}

static void add_to_index(int64_t time, int64_t position, uint32_t length, bool key) {
    move_index();
    int at = fake.index_count;
    // That of an MP4 file keeps the order of its samples.
    while (options.format % 4 != 1 && at && fake.index[at - 1].timestamp >= time)
        at--;
    bool same = at < fake.index_count && fake.index[at].timestamp == time;
    if (!same || options.format % 4 == 1) {
        memmove(fake.index + at + 1, fake.index + at, (fake.index_count - at) * sizeof *fake.index);
        fake.index_count++;
    }
    memset(&fake.index[at], 0, sizeof *fake.index);
    fake.index[at].pos = position;
    fake.index[at].timestamp = time;
    // FFmpeg takes sizes of up to 30 bits, and half of them become negative.
    uint32_t bits = length & 0x3FFFFFFF;
    fake.index[at].size = (int)bits - (bits >> 29 ? 1 << 30 : 0);
    fake.index[at].flags = key ? AVINDEX_KEYFRAME : 0;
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

// Whether all of a picture is in the file. FFmpeg gives a part of one too, but here it is as if the
// file ended before it.
static bool is_there(const Item *item) {
    int64_t head = options.format % 4 == 2 ? 8 : 0;
    return options.flags & ANY_TIMES || item->position + head + item->length <= options.size;
}

// Puts some of the key frames into the index, from the first one on.
static void list_keys(int from, int until) {
    int seen = 0, last = -1;
    for (int i = 0; i < item_count; i++) {
        bool listed = items[i].flags & ONLY_INDEX ||
                      (items[i].flags & KEY && !(items[i].flags & OTHER_STREAM));
        if (!listed)
            continue;
        if (seen >= from && seen < until) {
            add_to_index(items[i].time, items[i].position, items[i].length, true);
            last = i;
        }
        seen++;
    }
    if (last >= 0 && options.flags & WRONG_LAST)
        add_to_index(av_sat_add64(items[last].time, 1), items[last].position, items[last].length,
                     true);
}

int input_open(AVFormatContext **result, uint64_t extension, bool whole_index) {
    (void)extension;
    static const char *const names[] = {"matroska,webm", "mov,mp4,m4a,3gp,3g2,mj2", "avi",
                                        "mpegts"};
    check(fake.opened < 2, "it opens the file again and again");
    check(!fake.opened || (fake.closed && sent.film < 0),
          "it was not closed, or has sent something");
    check(whole_index == !fake.opened, "it wants the wrong index");
    fake.opened++;
    fake.closed = false;
    fake.index_count = fake.next = 0;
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
    ic->start_time = options.flags & START_UNKNOWN ? AV_NOPTS_VALUE : (int32_t)options.start;
    if (options.flags & ANY_TIMES)
        ic->start_time = (int64_t)((uint64_t)ic->start_time << 32);
    uint8_t films = options.films;
    if (options.flags & TYPES_CHANGE && fake.opened == 2)
        films = (uint8_t)(films << 1);
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        AVStream *st = fake.list[i] = &fake.streams[i];
        st->index = (int)i;
        st->discard = AVDISCARD_DEFAULT;
        st->time_base =
            options.flags & ODD_CLOCK ? (AVRational){INT32_MAX, 1} : (AVRational){1, 1000};
        st->codecpar = &fake.parameters[i];
        st->codecpar->codec_type =
            i < 8 && films >> i & 1 ? AVMEDIA_TYPE_VIDEO : AVMEDIA_TYPE_AUDIO;
    }
    list_keys(0, FFMIN(options.in_front, options.listed));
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

static bool is_film(const AVStream *st) {
    return st->index == film_of_fake();
}

int avformat_find_stream_info(AVFormatContext *ic, AVDictionary **options_) {
    (void)options_;
    bool own_index = options.format % 4 != 3;
    check(own_index == (ic->max_index_size == INT_MAX), "the index has the wrong size");
    // What FFmpeg has read is given again. Only the index shows that it was there.
    int count = FFMIN(options.probed, item_count);
    for (int i = 0; i < count; i++)
        if (options.format % 4 != 1 && !(items[i].flags & (ONLY_INDEX | OTHER_STREAM)))
            if (items[i].flags & KEY && is_there(&items[i]))
                add_to_index(items[i].time, items[i].position, items[i].length, true);
    return options.flags & NO_FACTS ? AVERROR(ENOMEM) : 0;
}

int av_find_best_stream(AVFormatContext *ic, enum AVMediaType type, int wanted, int related,
                        const AVCodec **decoder, int flags) {
    (void)type, (void)wanted, (void)related, (void)decoder, (void)flags;
    return options.best < ic->nb_streams ? options.best : AVERROR_STREAM_NOT_FOUND;
}

int avformat_index_get_entries_count(const AVStream *st) {
    return is_film(st) ? fake.index_count : 0;
}

const AVIndexEntry *avformat_index_get_entry(AVStream *st, int at) {
    move_index();
    return is_film(st) && at >= 0 && at < fake.index_count ? &fake.index[at] : NULL;
}

int av_add_index_entry(AVStream *st, int64_t position, int64_t time, int size, int distance,
                       int flags) {
    (void)distance;
    check(is_film(st), "this is another stream");
    add_to_index(time, position, (uint32_t)size, flags & AVINDEX_KEYFRAME);
    return 0;
}

int av_index_search_timestamp(AVStream *st, int64_t time, int flags) {
    check(is_film(st) && flags & AVSEEK_FLAG_BACKWARD, "this is another search");
    int found = -1;
    for (int i = 0; i < fake.index_count; i++)
        if (fake.index[i].timestamp <= time)
            found = i;
    return found;
}

int av_seek_frame(AVFormatContext *ic, int stream, int64_t time, int flags) {
    check(stream == film_of_fake() && flags == AVSEEK_FLAG_BACKWARD, "this is another seek");
    if (!fake.seeks++ && options.format % 4 == 0)
        list_keys(FFMIN(options.in_front, options.listed), options.listed);
    if (options.flags & SEEK_FAILS)
        ic->pb->error = AVERROR_EXIT;
    if (options.flags & (SEEK_FAILS | SEEK_REFUSED))
        return -1;
    fake.next = 0;
    for (int i = 0; i < item_count; i++)
        if (!(items[i].flags & (ONLY_INDEX | OTHER_STREAM)) && items[i].flags & KEY &&
            items[i].time <= time)
            fake.next = i;
    fake.next = FFMAX(fake.next - options.back, 0);
    return 0;
}

AVPacket *av_packet_alloc(void) {
    return &fake.packet;
}

void av_packet_unref(AVPacket *packet) {
    memset(packet, 0, sizeof *packet);
}

int av_read_frame(AVFormatContext *ic, AVPacket *packet) {
    static const int errors[] = {AVERROR_EXIT, AVERROR(ENOMEM), AVERROR_INVALIDDATA, AVERROR_EOF};
    check(!fake.closed, "the file is closed");
    while (fake.next < item_count && items[fake.next].flags & ONLY_INDEX)
        fake.next++;
    if (options.fails_at && fake.next + 1 >= options.fails_at) {
        int err = errors[options.error % 4];
        if (options.error & 4)
            ic->pb->error = AVERROR_EXIT;
        return err;
    }
    if (fake.next >= item_count || !is_there(&items[fake.next]))
        return AVERROR_EOF;
    const Item *item = &items[fake.next++];
    int film = film_of_fake();
    packet->stream_index = item->flags & OTHER_STREAM ? film + 1 : film;
    packet->flags = item->flags & KEY ? AV_PKT_FLAG_KEY : 0;
    // MP4 and AVI are found by the time of decoding, and the others by that of showing.
    bool decoded = options.format % 4 == 1 || options.format % 4 == 2;
    packet->pts = decoded ? 7 : item->time;
    packet->dts = decoded ? item->time : 7;
    if (options.flags & ANY_TIMES && item->flags & NO_PTS)
        packet->pts = AV_NOPTS_VALUE;
    if (options.flags & ANY_TIMES && item->flags & NO_DTS)
        packet->dts = AV_NOPTS_VALUE;
    packet->pos = options.format % 4 == 2 ? av_sat_add64(item->position, 8) : item->position;
    if (item->flags & KEY && !(item->flags & OTHER_STREAM) && options.format % 4 != 1)
        add_to_index(item->time, item->position, item->length, true);
    move_index();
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

// Reads the items. Unless anything is allowed, times and positions grow and fit into the file.
static void read_items(const uint8_t *data, size_t size) {
    item_count = (int)FFMIN(size / sizeof *items, ITEMS_MAX);
    memcpy(items, data, item_count * sizeof *items);
    if (options.flags & ANY_TIMES)
        return;
    int64_t time = -5, position = 0;
    for (int i = 0; i < item_count; i++) {
        items[i].flags &= KEY | OTHER_STREAM;
        items[i].time = time += 2 + (items[i].time & 0xfff);
        items[i].position = position += 1 + (items[i].position & 0xfff);
        items[i].length &= 0xfff;
        position += 8 + items[i].length;
    }
    options.size = options.flags & CUT_OFF ? options.size % (uint32_t)(position + 1) : 1 << 30;
}

// Whether the wrong entry of the index is not its last one, because FFmpeg has read later key
// frames of a Matroska file before. Then nobody looks it up, so it is listed.
static bool wrong_is_hidden(void) {
    int listed = 0, count = FFMIN(options.probed, item_count);
    for (int i = 0; i < count; i++)
        if (items[i].flags == KEY && ++listed > options.listed)
            return options.flags & WRONG_LAST && options.listed && options.format % 4 == 0;
    return false;
}

// An empty picture can begin where the file ends, which is no position in it.
static int64_t position_in_list(int64_t position) {
    return position < options.size ? position : -1;
}

// Compares the list with the packets, for a healthy run.
static void check_list(void) {
    int count = 0;
    for (int i = 0; i < item_count; i++) {
        if (items[i].flags != KEY || !is_there(&items[i]))
            continue;
        check(count < sent.length && sent.list[count].time == items[i].time,
              "a key frame is missing, or has another time");
        check(sent.list[count++].position == position_in_list(items[i].position),
              "a key frame has another position");
    }
    check(count == sent.length, "there are too many key frames");
}

// Compares the list with the sample table of an MP4 file, which is not changed by reading.
static void check_samples(int err) {
    int count = 0;
    bool cut = false;
    for (int i = 0; i < fake.index_count; i++) {
        const AVIndexEntry *entry = &fake.index[i];
        if (entry->pos + entry->size > options.size) {
            cut = true;
            continue;
        }
        check(count < sent.length && sent.list[count].time == entry->timestamp &&
                  sent.list[count].position == position_in_list(entry->pos),
              "a sample is missing, or is another one");
        count++;
    }
    check(count == sent.length, "a sample that is not in the file is listed");
    check(sent.indexed && err == (cut ? AVERROR_INVALIDDATA : 0),
          "it does not say what is missing");
}

// Whether the last key frame that is listed and in the file is one of the index, so that nothing
// has to be read twice.
static bool index_is_used(void) {
    int listed = options.format % 4 == 0 ? options.listed : FFMIN(options.in_front, options.listed);
    for (int i = 0; i < item_count && listed; i++) {
        if (items[i].flags != KEY)
            continue;
        if (is_there(&items[i]))
            return true;
        listed--;
    }
    return false;
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
    if (size < sizeof options)
        return -1;
    memcpy(&options, data, sizeof options);
    read_items(data + sizeof options, size - sizeof options);
    free(fake.index);
    memset(&fake, 0, sizeof fake);
    memset(&sent, 0, offsetof(typeof(sent), list));
    sent.film = -1;
    sent.length = 0;
    entry_count = 0;

    int64_t wanted = options.wanted == UINT8_MAX ? NOT_SET : options.wanted;
    int err = keys_run(0, wanted);
    check(!entry_count || sent.over, "some key frames were not sent");
    check(!err || err < 0, "this is no error");
    check(err < 0 || sent.film >= 0, "nobody knows which film this is");
    check(!sent.over || err < 0, "the end of the run is no error");
    const uint16_t faults =
        ANY_TIMES | SEEK_FAILS | NO_MEMORY | TYPES_CHANGE | NO_FACTS | NO_OPEN | ODD_CLOCK;
    if (options.flags & faults || options.fails_at || options.records || film_of_fake() < 0)
        return 0;
    bool samples = options.format % 4 == 1 && !(options.flags & SPLIT);
    if (samples && options.in_front && options.listed && item_count && fake.index_count) {
        check_samples(err);
        return 0;
    }
    check(!err, "a healthy file has an error");
    if (!wrong_is_hidden())
        check_list();
    // The place in the index of a Matroska file does not say if the picture is there.
    bool certain = options.format % 4 == 1 || options.format % 4 == 2;
    if (certain && !(options.flags & (WRONG_LAST | SEEK_REFUSED)))
        check(sent.indexed == index_is_used(), "it uses the index, or not, without a reason");
    return 0;
}
