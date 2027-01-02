// Fuzzes module/segment.c, module/codecs.c, module/edits.c, module/order.c and module/sets.c. An
// input has Options and a list of Items, which make a film with its sound, and behind them the
// header of the film and its first picture. FFmpeg and its muxer are stand-ins.
//
// The film is made into segments at some of its key frames. Together they must have each packet of
// the file exactly once, with the same times as one segment with the whole film, and the times for
// decoding have to go on from one segment to the next, without a small gap in the sound. Pictures
// that an edit list hides have to be shown at the very start or end. A segment may not read on
// when it has all of its sound. With the flag NO_FILM, each job runs again for a result without the
// film. Then the muxer has to get exactly the same sound, in the same fragments, and the file has
// to be read in the same way. With the flag WILD, the film and the numbers of the host can be
// anything, and only what goes to the muxer is checked.
#include <stddef.h>
#include <stdlib.h>
#include <string.h>

#include "../module/codecs.c"
#include "../module/edits.c"
#include "../module/order.c"
#include "../module/segment.c"
#include "../module/sets.c"

_Static_assert(sizeof(void *) == 4 && sizeof(size_t) == 4 && sizeof(long) == 4 &&
                   _Alignof(int64_t) == 8,
               "the types must be like those of wasm32");

typedef struct __attribute__((packed)) Options {
    uint16_t flags;
    uint8_t
        format; // Matroska, MP4 with all samples in the header, MP4 in fragments, or another one
    uint8_t streams;   // up to 4
    uint8_t film;      // the number of its stream
    uint8_t codecs[4]; // of each stream
    uint8_t wanted;    // a bit for each stream with sound
    uint8_t cuts[2];   // the numbers of two key frames
    uint8_t records;   // the record after this one ends the run, 0 is none
    uint8_t fails_at;  // the packet that the muxer does not take, 0 is none
    uint8_t error;     // what it says then
    uint8_t special;   // the packet that is encrypted, 0 is none
    uint8_t header;    // how many bytes the header of the film has
    uint16_t picture;  // and its first picture
    int32_t start;     // of the film, in milliseconds
    uint8_t hidden;    // so many pictures at the start, and in the upper 4 bits at the end
    uint8_t edits;     // how many parts the edit lists have
    // How much later the sound is stored, in units of 100 ms. 0 is as in the Items. Otherwise, each
    // picture has sound, and an Item with sound says where a gap of it starts or ends.
    uint8_t late;
} Options;

enum {
    WILD = 1,
    UNEVEN = 2,     // the pictures have different lengths
    HIGH_444 = 4,   // the profile for which an old x264 is important
    BY_PARTS = 8,   // the file is damaged at the end
    NOT_FOUND = 16, // FFmpeg ends up somewhere else
    ENDS_EARLY = 32,
    HDR = 64,           // the first picture has facts that the header lacks
    HIDDEN_SOUND = 128, // the first packet of each sound, or all in front of the film
    CHANGES = 256,      // the sound is only stored late after the first seconds, and first early
    ONE_EARLY = 512,    // with sound that is late, one is always early
    FAST = 1024,        // the pictures of a film with an edit list are closer together
    JOINED = 2048, // the parts of an edit list follow each other in the file, and one picture is
                   // hidden between them
    NO_FILM = 4096,
    DOLBY = 8192, // the film has Dolby Vision, with any numbers
};

typedef struct __attribute__((packed)) Item {
    uint8_t kind;   // the lowest two bits are the stream
    uint8_t length; // of a picture, if they are uneven
    int16_t offset; // how much later the sound is than the picture beside it, in milliseconds
    uint16_t size;  // in units of 16 bytes
} Item;

enum {
    KEY = 4,
    EARLIER = 8,      // times 0 to 3: so many pictures behind this one are shown before it
    SAME_BLOCK = 32,  // as the packet before it of the same sound
    WITHOUT_PTS = 64, // these two only with WILD
    WITHOUT_DTS = 128,
};

enum {
    ITEMS_MAX = 400,
    PACKETS_MAX = 4 * ITEMS_MAX,
    KEYS_MAX = ITEMS_MAX,
    SOUND_EARLY = 900, // the most before and behind its picture, in milliseconds
    SOUND_LATE = 2900,
    // Of a packet with sound, so that 1 is less than that, and that the next one is always
    // read: the two waits in is_complete(), without what the sound of other tracks is early.
    LENGTH_MIN = 4,
    LENGTH_MAX = (SOUND_WAIT_US + EARLY_MAX_US) / 1000 - SOUND_EARLY - SOUND_LATE,
};

static Options options;

typedef struct Source {
    int stream, size;
    int64_t pts, dts, pos;
    int64_t duration; // what the file says, which can be wrong by 1, or 0 if it says nothing
    bool key, hidden;
    int next; // packet of the same stream, or 0
} Source;

static struct {
    Source packets[PACKETS_MAX];
    int count;
    int keys[KEYS_MAX]; // where these are in the list
    int key_count;
    const uint8_t *header, *picture; // exactly as long as the options say
    int first;                       // the packet with that picture
    int64_t shown_from, shown_to;    // all others are hidden, INT64_MAX if none are at the end
    bool hides[4];                   // something of this stream
    int64_t first_dts[4];            // of each stream
    int64_t origin;                  // the start of all that is not hidden, in microseconds
    bool hides_between;              // an edit list with two parts hides a picture between others
} film;

static struct {
    AVFormatContext in, out;
    AVInputFormat format;
    FFStream ins[4];
    AVStream outs[4], *in_list[4], *out_list[4];
    AVCodecParameters in_parameters[4], out_parameters[4];
    MOVStreamContext samples[4];
    int index_count[4];
    MOVIndexRange ranges[3];
    int next;             // packet
    bool reached, enough; // the film has passed the end, and the sound must have, too
    int written, records, sent_tracks, tries;
    int tracks[4];   // in the result, in their order
    int track_count; // of these
    int named;       // how many of them have got the name of their codec
    bool over, ended, cut;
    AVPacketSideData facts[2]; // that were added to the header
    int fact_count;
    int64_t held_bytes;
    int held;
} fake;

// What a job does with the sound, and how it reads and ends.
typedef struct Trace {
    int count, fragments, reads, tracks, err;
    int64_t leads[4], refused, start;
    bool cut;
    struct {
        int number, fragment;
        int64_t pts, dts, duration;
    } sounds[PACKETS_MAX]; // the last one, because it is too large to clear or copy all of it
} Trace;
static Trace trace;
static bool is_header, no_film; // of the job that runs

static int64_t last[4]; // times for decoding, which go on in the next segment

// The index of each stream, which is too large to clear it each time.
static AVIndexEntry index_of[4][PACKETS_MAX];
static MOVTimeToSample waits_of[4][PACKETS_MAX];

static struct {
    int count[PACKETS_MAX];
    int64_t pts[PACKETS_MAX], dts[PACKETS_MAX];
} whole, joined, *result;

static AVRational unit;        // of the film in the header
static int64_t to_time, to_us; // where the segment ends, or NOT_SET

static void check(bool right, const char *text) {
    if (right)
        return;
    fprintf(stderr, "FAULT: %s\n", text);
    abort();
}

static bool is_healthy(void) {
    return !(options.flags & (WILD | BY_PARTS | NOT_FOUND)) && !options.records &&
           !options.fails_at && !options.special;
}

static bool is_matroska(void) {
    return options.format % 4 == 0;
}

static bool is_mp4(void) {
    return options.format % 4 == 1 || options.format % 4 == 2;
}

static int stream_count(void) {
    return 1 + options.streams % 4;
}

static int film_stream(void) {
    return options.film % stream_count();
}

static bool has_edits(void) {
    return options.format % 4 == 1;
}

// --- the film ---

static int64_t picture_time(int64_t number) {
    if (has_edits() && options.flags & FAST)
        return options.start + number * (1 + options.late % 8);
    return options.start + (number * 1001 + 12) / 24; // rounded as in Matroska
}

static void add_packet(const Item *item, int stream, int64_t pts, int64_t dts, bool key) {
    Source *packet = &film.packets[film.count];
    const Source *before = film.count ? packet - 1 : NULL;
    bool together =
        item->kind & SAME_BLOCK && stream != film_stream() && before && before->stream == stream;
    *packet =
        (Source){.stream = stream, .size = item->size * 16, .pts = pts, .dts = dts, .key = key};
    packet->pos = !before ? 0 : together ? before->pos : before->pos + before->size + 1;
    if (options.flags & WILD) {
        if (item->kind & WITHOUT_PTS)
            packet->pts = AV_NOPTS_VALUE;
        if (item->kind & WITHOUT_DTS)
            packet->dts = AV_NOPTS_VALUE;
    }
    if (stream == film_stream() && film.first < 0) {
        film.first = film.count;
        packet->size = options.picture;
    }
    if (stream == film_stream() && key)
        film.keys[film.key_count++] = film.count;
    film.count++;
}

static const Source *next_of(const Source *packet) {
    return packet->next ? &film.packets[packet->next] : NULL;
}

// Links the packets of each stream, and notes the first one.
static void link_packets(void) {
    int before[4] = {-1, -1, -1, -1};
    for (int i = 0; i < 4; i++)
        film.first_dts[i] = AV_NOPTS_VALUE;
    for (int i = 0; i < film.count; i++) {
        int stream = film.packets[i].stream;
        film.packets[i].next = 0;
        if (before[stream] >= 0)
            film.packets[before[stream]].next = i;
        else
            film.first_dts[stream] = film.packets[i].dts;
        before[stream] = i;
    }
}

// Gives how long a packet with sound really is, or 0 if that is a gap or not known.
static int64_t length_of(const Source *packet) {
    const Source *next = next_of(packet);
    int64_t length = next ? next->dts - packet->dts : 0;
    return length >= LENGTH_MIN && length <= LENGTH_MAX ? length : 0;
}

// Whether the length of a packet can be known: from the file, or from the packet before it.
static bool tells_length(const Source *packet) {
    if (packet->duration)
        return true;
    for (int i = (int)(packet - film.packets) - 1; i >= 0 && result == &whole; i--)
        if (film.packets[i].stream == packet->stream)
            return length_of(packet) < 2 * length_of(&film.packets[i]);
    return false;
}

static int compare(const void *a, const void *b) {
    int64_t one = *(const int64_t *)a, other = *(const int64_t *)b;
    return (one > other) - (one < other);
}

// Hides the pictures that are shown first and last.
static void hide_packets(void) {
    static int64_t times[PACKETS_MAX];
    int count = 0, first = options.hidden % 16, last_ones = options.hidden / 16;
    film.shown_from = INT64_MIN, film.shown_to = INT64_MAX;
    memset(film.hides, 0, sizeof film.hides);
    film.hides_between = false;
    for (int i = 0; i < film.count; i++)
        if (film.packets[i].stream == film_stream())
            times[count++] = film.packets[i].pts;
    qsort(times, count, sizeof *times, compare);
    if (!has_edits() || first + last_ones >= count)
        return;
    film.shown_from = times[first];
    if (last_ones)
        film.shown_to = times[count - last_ones];
    int between = options.edits % 4 == 3 && options.flags & JOINED ? count / 2 : 0;
    if (between > first && between < count - last_ones - 1)
        film.hides_between = true;
    bool begun[4] = {false};
    for (int i = 0; i < film.count; i++) {
        Source *packet = &film.packets[i];
        if (packet->stream == film_stream())
            packet->hidden = packet->pts < film.shown_from || packet->pts >= film.shown_to ||
                             (film.hides_between && packet->pts == times[between]);
        else
            packet->hidden = options.flags & HIDDEN_SOUND &&
                             (!begun[packet->stream] ||
                              (options.edits % 4 == 2 && packet->pts < film.shown_from));
        begun[packet->stream] = true;
        film.hides[packet->stream] |= packet->hidden;
    }
}

static bool hides(int stream) {
    return film.hides[stream];
}

// Whether the edit list of a track has two parts with something hidden between them.
static bool is_unclear(int stream) {
    if (options.flags & JOINED)
        return stream == film_stream() && film.hides_between;
    return options.edits % 4 == 3 && hides(stream);
}

static void measure(void) {
    film.origin = film.count ? INT64_MAX : 0;
    for (int i = 0; i < film.count; i++) {
        if (!film.packets[i].hidden)
            film.origin = FFMIN(film.origin, film.packets[i].pts * 1000);
    }
}

static void set_lengths(void) {
    for (int i = 0; i < film.count; i++) {
        Source *packet = &film.packets[i];
        if (options.flags & WILD)
            packet->duration = (int64_t)((uint64_t)packet->size << packet->size % 64);
        else if (packet->stream != film_stream() && length_of(packet) && packet->size / 16 % 4 < 3)
            packet->duration = length_of(packet) + packet->size / 16 % 4 - 1;
    }
}

static struct {
    int64_t times[4][ITEMS_MAX];
    int count[4];
} gaps;

static bool is_in_gap(int stream, int64_t time) {
    bool in_gap = false;
    for (int i = 0; i < gaps.count[stream] && gaps.times[stream][i] <= time; i++)
        in_gap = !in_gap;
    return in_gap;
}

static bool is_late(void) {
    return options.late && !has_edits() && !(options.flags & WILD);
}

// Adds the next packet of each sound, which are stored later by different times.
static void add_late_sound(const Item *item, int64_t now, int64_t *sounds) {
    for (int stream = 0; stream < stream_count(); stream++) {
        bool early = (options.flags & ONE_EARLY && stream == 1) ||
                     (options.flags & CHANGES && now < options.start + 4000LL);
        int64_t time = early ? now + SOUND_EARLY : now - (int64_t)options.late * 100 * stream / 3;
        if (stream == film_stream() || time < options.start || time <= sounds[stream])
            continue;
        sounds[stream] = time;
        if (!is_in_gap(stream, time))
            add_packet(item, stream, time, time, true);
    }
}

static void make_film(const Item *items, int count) {
    // The pictures that were read, and the time that they have taken if they are uneven.
    int64_t pictures = 0, decoded = 0, longer = 0;
    int64_t sounds[4] = {INT64_MIN, INT64_MIN, INT64_MIN, INT64_MIN};
    film.count = film.key_count = 0;
    film.first = -1;
    memset(gaps.count, 0, sizeof gaps.count);
    for (int i = 0; i < count; i++) {
        const Item *item = &items[i];
        int stream = (item->kind & 3) % stream_count();
        if (options.flags & WILD) {
            int64_t time = (int64_t)((uint64_t)(int64_t)item->offset << item->length % 64);
            add_packet(item, stream, time, av_sat_sub64(time, item->kind), item->kind & KEY);
            continue;
        }
        if (is_late() && stream != film_stream())
            gaps.times[stream][gaps.count[stream]++] = picture_time(pictures) + longer;
        if (is_late() && (stream != film_stream() || film.count > PACKETS_MAX - 16))
            continue;
        if (stream != film_stream()) {
            int64_t now = picture_time(pictures) + longer;
            int64_t time = now + item->offset % (item->offset > 0 ? SOUND_EARLY : SOUND_LATE);
            time = FFMAX(time, av_sat_add64(sounds[stream], 1));
            if (time >= now + SOUND_EARLY)
                continue;
            sounds[stream] = time;
            add_packet(item, stream, time, time, true);
            continue;
        }
        if (options.flags & UNEVEN)
            longer += item->length;
        int earlier = item->kind / EARLIER % 4;
        // The first one is that which is shown last.
        for (int k = 0; k <= earlier; k++) {
            int64_t shown = pictures + (k ? k - 1 : earlier);
            bool key = !k && (item->kind & KEY || film.first < 0);
            add_packet(item, stream, picture_time(shown) + longer,
                       picture_time(decoded++ - 1) + longer, key);
            if (is_late())
                add_late_sound(item, picture_time(pictures + k) + longer, sounds);
        }
        pictures += earlier + 1;
    }
    const Item rest = {.size = 20};
    for (int i = 0; is_late() && i < options.late * 3 && film.count <= PACKETS_MAX - 4; i++)
        add_late_sound(&rest, picture_time(pictures + i) + longer, sounds);
    link_packets();
    set_lengths();
    hide_packets();
    if (!(options.flags & WILD))
        measure();
}

// --- the times of a film with an edit list ---

// Gives when the first picture that is not hidden is decoded.
static int64_t first_shown_dts(void) {
    for (int i = film.first; i >= 0 && i < film.count; i++)
        if (film.packets[i].stream == film_stream() && !film.packets[i].hidden)
            return film.packets[i].dts;
    return 0;
}

// Gives how many microseconds are between the first two pictures that are not hidden. If there is
// only one, those that are hidden behind it begin a millisecond before their time.
static int64_t first_room_us(void) {
    int64_t next = INT64_MAX;
    for (int i = 0; i < film.count; i++) {
        const Source *packet = &film.packets[i];
        if (packet->stream == film_stream() && !packet->hidden && packet->pts > film.shown_from)
            next = FFMIN(next, packet->pts);
    }
    if (next == INT64_MAX && film.shown_to != INT64_MAX)
        next = film.shown_to - 1;
    return next == INT64_MAX ? INT64_MAX : (next - film.shown_from) * 1000;
}

// Whether the header cannot be written, because of the edit list of the film.
static bool is_refused(void) {
    return is_unclear(film_stream()) || (hides(film_stream()) && first_room_us() <= 0);
}

static int64_t expected_behind_us(void) {
    return FFMIN(1000, first_room_us() / 3);
}

// Gives how many microseconds all pictures take that are hidden at the start.
static int64_t expected_hidden_us(void) {
    return FFMAX(expected_behind_us(), 4 * (options.hidden % 16));
}

// Gives where the film starts, in the milliseconds of the file, if that is not behind its origin.
static int64_t start_of_film(void) {
    int64_t begin = first_shown_dts(), first = film.first_dts[film_stream()];
    if (first == AV_NOPTS_VALUE)
        return film_origin(NULL) / 1000;
    if (begin > first)
        begin -= (expected_hidden_us() + 999) / 1000;
    return FFMIN(film_origin(NULL) / 1000, begin);
}

static int64_t expected_start(void) {
    return is_mp4() ? start_of_film() * 1000 - film_origin(NULL) : 0;
}

// Gives a time of the film in the unit of the header, where nothing is before 0.
static int64_t expected_time(int64_t time) {
    return (time - start_of_film()) * unit.den / 1000;
}

// --- the host ---

int32_t mediabox_record(int32_t kind, const void *data, int32_t length) {
    check(!fake.over && !fake.ended, "it goes on after the end");
    const uint8_t *bytes = data;
    if (kind == RECORD_CODECS) {
        check(is_header && fake.sent_tracks && fake.named == fake.track_count,
              "the names of the codecs are wrong here");
    } else if (kind == RECORD_PART) {
        check(!fake.sent_tracks && length % 4 == 0, "the tracks are wrong here");
        fake.sent_tracks = length / 4;
        check((int)AV_RL32(bytes) == film_stream(), "the film is not the first track");
        if (!no_film)
            fake.tracks[fake.track_count++] = film_stream();
        for (int i = 4; i < length; i += 4) {
            int stream = (int)AV_RL32(bytes + i);
            check(stream < stream_count() && stream != film_stream(), "this is no sound");
            check(i == 4 || stream > (int)AV_RL32(bytes + i - 4), "the sound is not in its order");
            fake.tracks[fake.track_count++] = stream;
        }
        check(fake.track_count, "the result has no track");
        trace.tracks = fake.sent_tracks;
    } else {
        check(kind == RECORD_PART_END && length == 20 && fake.sent_tracks, "the end is wrong here");
        check(AV_RL32(bytes + 8) <= 1 && AV_RL64(bytes) <= (uint64_t)film.count, "it is not valid");
        check(!is_healthy() || (int64_t)AV_RL64(bytes + 12) == expected_start(),
              "the film starts at another time");
        check(!fake.held, "the muxer still has packets");
        check(!is_header || fake.named, "the header lacks the names of its codecs");
        trace.refused = (int64_t)AV_RL64(bytes);
        trace.start = (int64_t)AV_RL64(bytes + 12);
        trace.cut = AV_RL32(bytes + 8);
        fake.ended = true;
        fake.cut = AV_RL32(bytes + 8);
    }
    if (options.records && ++fake.records >= options.records) {
        fake.over = true;
        return -1;
    }
    return 0;
}

// Reads the name of HEVC and compares it with the header of the film.
static void check_hevc(const char *name) {
    const uint8_t *hvcc = film.header;
    check(!strncmp(name, "hvc1.", 5) && options.header >= HVCC_HEAD, "this is no name of HEVC");
    char *at = (char *)name + 5;
    int space = *at >= 'A' && *at <= 'C' ? *at++ - 'A' + 1 : 0;
    check(space == hvcc[1] >> 6 && strtoul(at, &at, 10) == (hvcc[1] & 31), "the profile is wrong");
    check(*at++ == '.', "the name has no flags");
    unsigned long flags = strtoul(at, &at, 16);
    for (int i = 0; i < 32; i++)
        check((flags >> i & 1) == (hvcc[2 + i / 8] >> (7 - i % 8) & 1), "the flags are wrong");
    check(*at++ == '.' && *at++ == (hvcc[1] & 32 ? 'H' : 'L'), "the tier is wrong");
    check(strtoul(at, &at, 10) == hvcc[12], "the level is wrong");
    for (int i = 6; i < 12; i++) {
        bool there = *at == '.';
        unsigned long byte = there ? strtoul(at + 1, &at, 16) : 0;
        check(byte == hvcc[i] && (!there || *at || byte), "the limits are wrong");
    }
    check(!*at, "there is something behind the name");
}

void json_begin(void) {
    check(is_header && !fake.named, "the names come twice");
}

void json_open(const char *key, char bracket) {
    (void)key, (void)bracket;
}

void json_close(char bracket) {
    (void)bracket;
}

void json_int(const char *key, int64_t value) {
    check(!strcmp(key, "index") && fake.named < fake.track_count &&
              value == fake.tracks[fake.named],
          "this is another track");
    fake.named++;
}

void json_name(const char *key, const char *value) {
    bool picture = fake.tracks[fake.named - 1] == film_stream();
    size_t length = strlen(value);
    check(length < CODEC_NAME_MAX, "the name is too long");
    check(strspn(value, "0123456789ABCDEFHLMOabcdefghlmpsuv./-") == length,
          "the name has other text");
    if (!length)
        return;
    if (!strcmp(key, "supplemental"))
        check(picture && options.flags & DOLBY && length == 15, "this is no Dolby Vision");
    else if (picture && !strncmp(value, "hvc1", 4))
        check_hevc(value);
}

int json_send(enum RecordKind kind) {
    return mediabox_record(kind, "{}", 2) < 0 ? AVERROR_EXIT : 0;
}

// --- the other parts of the module ---

void log_warning(const char *text) {
    (void)text;
}

void input_start_extra(void) {}
void input_expect_much(void) {}

int input_expect_places(void) {
    return 0;
}

bool log_ended_early(void) {
    check(!is_mp4(), "this says nothing about MP4");
    return options.flags & ENDS_EARLY;
}

bool fragments_possible(const AVFormatContext *ic) {
    (void)ic;
    check(is_mp4(), "this is no MP4");
    return !has_edits();
}

bool fragments_go_on(const AVFormatContext *ic) {
    (void)ic;
    check(is_mp4(), "this is no MP4");
    return options.flags & WILD && fake.tries++ < options.start % 4;
}

bool fragments_end_early(const AVFormatContext *ic) {
    (void)ic;
    check(is_mp4(), "this is no MP4");
    return options.flags & ENDS_EARLY;
}

int picture_read(AVStream *st, StreamFacts *facts, const AVPacket *packet) {
    check(st->index == film_stream() && packet->flags & AV_PKT_FLAG_KEY, "this is no key frame");
    if (options.flags & HDR) {
        facts->mastering.has_primaries = facts->mastering.has_luminance = 1;
        facts->light.MaxCLL = 1000;
    }
    return 0;
}

bool input_is(const AVFormatContext *ic, const char *name) {
    return !strncmp(ic->iformat->name, name, strlen(name));
}

AVStream *film_choose(AVFormatContext *ic, int64_t wanted) {
    check(options.flags & WILD || wanted == NOT_SET || wanted == film_stream(), "this is no film");
    return ic->streams[film_stream()];
}

int64_t film_origin(const AVFormatContext *ic) {
    (void)ic;
    if (options.flags & WILD)
        return (int64_t)((uint64_t)options.start << (options.cuts[0] % 32));
    return film.origin;
}

static int64_t key_time(const Source *packet) {
    return is_mp4() ? packet->dts : packet->pts;
}

bool film_keys_shown(const AVFormatContext *ic) {
    (void)ic;
    return !is_mp4();
}

int64_t film_key_time(const AVFormatContext *ic, const AVPacket *packet) {
    (void)ic;
    return is_mp4() ? packet->dts : packet->pts;
}

int seek_to(AVFormatContext **ic, uint64_t extension, int film_, KeyPlace begin, KeyPlace from) {
    (void)ic, (void)extension, (void)from;
    check(film_ == film_stream(), "this is another film");
    if (begin.time == NOT_SET && !(options.flags & NOT_FOUND))
        return 0;
    fake.next = 0;
    for (int i = 0; i < film.key_count && begin.time != NOT_SET; i++)
        if (key_time(&film.packets[film.keys[i]]) == begin.time)
            fake.next = film.keys[i];
    if (options.flags & NOT_FOUND)
        fake.next = options.cuts[1] % (film.count + 1);
    return 1;
}

int seek_start(AVFormatContext **ic, uint64_t extension) {
    (void)ic, (void)extension;
    fake.next = 0;
    return 0;
}

// Makes the index as FFmpeg has it after it has applied the edit list.
static void make_index(int stream) {
    MOVStreamContext *sc = &fake.samples[stream];
    MOVTimeToSample *waits = waits_of[stream];
    int *count = &fake.index_count[stream];
    sc->dts_shift = options.start & 1 ? 40 : 0;
    for (int i = 0; i < film.count; i++) {
        const Source *packet = &film.packets[i];
        if (packet->stream != stream)
            continue;
        index_of[stream][(*count)++] = (AVIndexEntry){
            .timestamp = packet->dts,
            .flags =
                (packet->key ? AVINDEX_KEYFRAME : 0) | (packet->hidden ? AVINDEX_DISCARD_FRAME : 0),
        };
        int64_t wait = av_sat_sub64(packet->pts, packet->dts);
        int offset = (int)av_clip64(av_sat_sub64(wait, sc->dts_shift), INT32_MIN, INT32_MAX);
        if (sc->tts_count && waits[sc->tts_count - 1].offset == offset)
            waits[sc->tts_count - 1].count++;
        else
            waits[sc->tts_count++] = (MOVTimeToSample){.count = 1, .offset = offset};
    }
    sc->tts_data = waits;
    sc->ctts_count = sc->tts_count;
    sc->elst_count = options.edits % 4 == 3 ? 2 : options.edits % 4;
    sc->index_ranges = has_edits() ? fake.ranges : NULL;
}

int seek_open(AVFormatContext **result, uint64_t extension) {
    (void)extension;
    static const char *const names[] = {"matroska,webm", "mov,mp4", "mov,mp4", "mpegts"};
    static const enum AVCodecID films[] = {AV_CODEC_ID_H264, AV_CODEC_ID_HEVC, AV_CODEC_ID_AV1,
                                           AV_CODEC_ID_VP9};
    static const enum AVCodecID sounds[] = {AV_CODEC_ID_AAC,  AV_CODEC_ID_AC3,    AV_CODEC_ID_EAC3,
                                            AV_CODEC_ID_FLAC, AV_CODEC_ID_TRUEHD, AV_CODEC_ID_MP3,
                                            AV_CODEC_ID_OPUS};
    memset(&fake, 0, sizeof fake);
    AVFormatContext *ic = *result = &fake.in;
    fake.format.name = names[options.format % 4];
    ic->iformat = &fake.format;
    ic->streams = fake.in_list;
    ic->nb_streams = (unsigned)stream_count();
    fake.ranges[0].end = 10;
    if (options.edits % 4 == 3 && !(options.flags & JOINED))
        fake.ranges[1] = (MOVIndexRange){20, 30};
    for (int i = 0; i < stream_count(); i++) {
        AVStream *st = ic->streams[i] = &fake.ins[i].pub;
        AVCodecParameters *par = st->codecpar = &fake.in_parameters[i];
        st->index = i;
        st->priv_data = &fake.samples[i];
        if (is_mp4())
            make_index(i);
        fake.ins[i].first_dts = film.first_dts[i];
        st->time_base = (AVRational){1, 1000};
        par->sample_rate = 48000;
        par->ch_layout.nb_channels = 2;
        par->codec_type = AVMEDIA_TYPE_AUDIO;
        par->codec_id = sounds[options.codecs[i] % 7];
        par->initial_padding = options.codecs[i];
        if (i != film_stream())
            continue;
        st->r_frame_rate = (AVRational){24000, 1001};
        par->codec_type = AVMEDIA_TYPE_VIDEO;
        par->codec_id = films[options.codecs[i] % 4];
        par->profile = options.flags & HIGH_444 ? AV_PROFILE_H264_HIGH_444_PREDICTIVE : 100;
        par->video_delay = 1;
        par->extradata_size = options.header;
        par->extradata = malloc(options.header);
        memcpy(par->extradata, film.header, options.header);
    }
    return 0;
}

int output_open(AVFormatContext **oc) {
    *oc = &fake.out;
    fake.out.streams = fake.out_list;
    return 0;
}

int output_begin_header(AVFormatContext *oc) {
    check(oc == &fake.out && fake.track_count == (int)oc->nb_streams, "it begins too early");
    return 0;
}

void output_set_lead(AVStream *out, int64_t lead) {
    check(out->index < (int)fake.out.nb_streams && lead >= 0 && lead <= 60LL * out->time_base.den,
          "the lead is wrong");
    trace.leads[out->id - 1] = lead;
}

static AVRational film_unit(const AVFormatContext *oc) {
    for (unsigned i = 0; i < oc->nb_streams; i++)
        if (oc->streams[i]->id == film_stream() + 1)
            return oc->streams[i]->time_base;
    check(false, "the film is not there");
    return (AVRational){0};
}

int output_header(AVFormatContext *oc) {
    if (!no_film)
        unit = film_unit(oc);
    fake.held = 0;
    return 0;
}

int output_begin_fragments(AVFormatContext *oc, int64_t number) {
    (void)number;
    check(no_film || !unit.den || !av_cmp_q(unit, film_unit(oc)),
          "the header has another unit for the film");
    return output_begin_header(oc);
}

int output_fragment(AVFormatContext *oc) {
    (void)oc;
    trace.fragments++;
    fake.held = 0;
    fake.held_bytes = 0;
    return 0;
}

// --- FFmpeg ---

void av_bprint_init_for_buffer(AVBPrint *text, char *buffer, unsigned size) {
    *text = (AVBPrint){.str = buffer, .size = size, .size_max = size};
    buffer[0] = '\0';
}

// What the muxer writes about HEVC is the header of the film.
static struct {
    bool open;
    const uint8_t *data;
    int size;
} written;

int avio_open_dyn_buf(AVIOContext **to) {
    check(!written.open, "a buffer is open already");
    written.open = true;
    written.size = 0;
    *to = NULL;
    return 0;
}

int ff_isom_write_hvcc(AVIOContext *to, const uint8_t *data, int size, int complete, void *log) {
    (void)to, (void)complete, (void)log;
    check(written.open, "no buffer is open");
    if (size < HVCC_HEAD)
        return AVERROR_INVALIDDATA;
    written.data = data;
    written.size = size;
    return 0;
}

int avio_close_dyn_buf(AVIOContext *to, uint8_t **data) {
    (void)to;
    check(written.open, "no buffer is open");
    written.open = false;
    *data = written.size ? av_mallocz(written.size) : NULL;
    if (*data)
        memcpy(*data, written.data, written.size);
    return written.size;
}

int av_mime_codec_str(const AVCodecParameters *par, AVRational frame_rate, AVBPrint *text) {
    static const char *const names[] = {"vp09.00.10.08", "vp09.-99.10.08", "vp9", "mp4a.40.0"};
    check(!frame_rate.num && !frame_rate.den, "the muxer knows no frame rate");
    check(par->codec_id != AV_CODEC_ID_HEVC, "FFmpeg cannot name this");
    const char *name = names[options.error % 4];
    int length = snprintf(text->str, text->size, "%s%.*s", name, options.fails_at,
                          "00000000000000000000000000000000000000000000000000000000000000000000");
    text->len = (unsigned)length;
    return options.error & 64 ? AVERROR(EINVAL) : 0;
}

void av_log(void *context, int level, const char *format, ...) {
    (void)context, (void)level, (void)format;
}

void *av_mallocz(size_t size) {
    return calloc(1, size);
}

void av_freep(void *pointer) {
    free(*(void **)pointer);
    *(void **)pointer = NULL;
}

int avformat_query_codec(const AVOutputFormat *format, enum AVCodecID id, int compliance) {
    (void)format, (void)compliance;
    return id != AV_CODEC_ID_TRUEHD;
}

int avformat_index_get_entries_count(const AVStream *st) {
    check(is_mp4(), "it needs no index");
    return fake.index_count[st->index];
}

const AVIndexEntry *avformat_index_get_entry(AVStream *st, int index) {
    check(is_mp4(), "it needs no index");
    return index < fake.index_count[st->index] ? &index_of[st->index][index] : NULL;
}

AVStream *avformat_new_stream(AVFormatContext *oc, const AVCodec *codec) {
    (void)codec;
    check(oc->nb_streams < 4, "there are more tracks than streams");
    AVStream *st = fake.out_list[oc->nb_streams] = &fake.outs[oc->nb_streams];
    st->index = (int)oc->nb_streams++;
    st->codecpar = &fake.out_parameters[st->index];
    return st;
}

int avcodec_parameters_copy(AVCodecParameters *to, const AVCodecParameters *from) {
    *to = *from;
    if (from->extradata) {
        to->extradata = malloc(from->extradata_size);
        memcpy(to->extradata, from->extradata, from->extradata_size);
    }
    return 0;
}

AVRational av_guess_sample_aspect_ratio(AVFormatContext *ic, AVStream *st, AVFrame *frame) {
    (void)ic, (void)st, (void)frame;
    return (AVRational){1, 1};
}

int av_ac3_parse_header(const uint8_t *bytes, size_t size, uint8_t *id, uint16_t *length) {
    (void)bytes;
    *id = 8;
    *length = (uint16_t)size;
    return size > 100 ? 0 : AVERROR_INVALIDDATA;
}

// The number of the packet in the list plus 1 is where nobody looks.
static int number_of(const AVPacket *packet) {
    return (int)(intptr_t)packet->opaque - 1;
}

const AVPacketSideData *av_packet_side_data_get(const AVPacketSideData *list, int count,
                                                enum AVPacketSideDataType type) {
    static const AVPacketSideData encrypted = {.type = AV_PKT_DATA_ENCRYPTION_INFO};
    static AVDOVIDecoderConfigurationRecord dolby;
    static const AVPacketSideData with_dolby = {.type = AV_PKT_DATA_DOVI_CONF,
                                                .data = (uint8_t *)&dolby};
    (void)count;
    dolby.dv_profile = options.start & 15;
    dolby.dv_level = options.start >> 4 & 63;
    dolby.dv_bl_signal_compatibility_id = options.start >> 10 & 15;
    if (type == AV_PKT_DATA_DOVI_CONF)
        return options.flags & DOLBY ? &with_dolby : NULL;
    return list && type == AV_PKT_DATA_ENCRYPTION_INFO ? &encrypted : NULL;
}

AVPacketSideData *av_packet_side_data_new(AVPacketSideData **list, int *count,
                                          enum AVPacketSideDataType type, size_t size, int flags) {
    (void)list, (void)count, (void)flags;
    check(fake.fact_count < 2, "there are more facts than that");
    AVPacketSideData *fact = &fake.facts[fake.fact_count++];
    *fact = (AVPacketSideData){.data = malloc(size), .size = size, .type = type};
    return fact;
}

void av_packet_side_data_remove(AVPacketSideData *list, int *count,
                                enum AVPacketSideDataType type) {
    (void)list, (void)count, (void)type;
}

// The content of a packet is one of these zeros, or its own if it has a buffer.
static const uint8_t zeros[UINT16_MAX * 16];

AVPacket *av_packet_alloc(void) {
    return calloc(1, sizeof(AVPacket));
}

static void give_bytes(AVPacket *packet, int size) {
    packet->data = malloc(size);
    packet->buf = (void *)packet->data;
    packet->size = size;
}

int av_new_packet(AVPacket *packet, int size) {
    give_bytes(packet, size);
    return 0;
}

int av_grow_packet(AVPacket *packet, int more) {
    AVPacket old = *packet;
    give_bytes(packet, old.size + more);
    memcpy(packet->data, old.data, old.size);
    if (old.buf)
        free(old.data);
    return 0;
}

AVPacket *av_packet_clone(const AVPacket *packet) {
    AVPacket *copy = av_packet_alloc();
    *copy = *packet;
    if (packet->buf) {
        give_bytes(copy, packet->size);
        memcpy(copy->data, packet->data, packet->size);
    }
    return copy;
}

void av_packet_unref(AVPacket *packet) {
    if (packet->buf)
        free(packet->data);
    memset(packet, 0, sizeof *packet);
}

void av_packet_free(AVPacket **packet) {
    if (*packet)
        av_packet_unref(*packet);
    free(*packet);
    *packet = NULL;
}

void av_packet_rescale_ts(AVPacket *packet, AVRational from, AVRational to) {
    bool picture = film.packets[number_of(packet)].stream == film_stream();
    check(!av_cmp_q(from, to) || (picture && hides(film_stream())), "the track has another unit");
    if (packet->pts != AV_NOPTS_VALUE)
        packet->pts = av_rescale_q(packet->pts, from, to);
    if (packet->dts != AV_NOPTS_VALUE)
        packet->dts = av_rescale_q(packet->dts, from, to);
    if (packet->duration > 0)
        packet->duration = av_rescale_q(packet->duration, from, to);
}

// Notes when the segment must have all that it needs.
static void note_end(const Source *source) {
    if (!is_healthy() || to_time == NOT_SET)
        return;
    fake.reached |= source->stream == film_stream() && source->key && key_time(source) >= to_time;
    int64_t late = has_edits() ? SOUND_WAIT_US : SOUND_LATE_MAX_US;
    int64_t enough = (to_us + late + EARLY_MAX_US) / 1000;
    fake.enough = fake.reached && source->pts - film_origin(NULL) / 1000 >= enough;
}

int av_read_frame(AVFormatContext *ic, AVPacket *packet) {
    check(!packet->data, "the last packet is still there");
    check(!fake.enough, "it reads on without a reason");
    trace.reads++;
    while (fake.next < film.count &&
           ic->streams[film.packets[fake.next].stream]->discard == AVDISCARD_ALL)
        fake.next++;
    if (fake.next >= film.count)
        return options.flags & BY_PARTS ? AVERROR_INVALIDDATA : AVERROR_EOF;
    const Source *source = &film.packets[fake.next];
    note_end(source);
    *packet = (AVPacket){
        .pts = source->pts,
        .dts = source->dts,
        .duration = source->duration,
        .pos = source->pos,
        .stream_index = source->stream,
        .size = source->size,
        .data = (uint8_t *)zeros,
        .flags = (source->key ? AV_PKT_FLAG_KEY : 0) | (source->hidden ? AV_PKT_FLAG_DISCARD : 0),
        .opaque = (void *)(intptr_t)(fake.next + 1), // NOLINT(performance-no-int-to-ptr)
    };
    if (is_matroska())
        packet->dts = AV_NOPTS_VALUE; // what FFmpeg guesses must not be used for a picture
    if (is_matroska() && source->stream != film_stream())
        packet->dts = source->dts;
    if (fake.next == film.first) {
        give_bytes(packet, options.picture);
        memcpy(packet->data, film.picture, options.picture);
    }
    if (++fake.next == options.special)
        packet->side_data = (void *)&fake; // nobody looks at it
    return 0;
}

static void check_times(const AVPacket *packet) {
    int64_t *before = &last[packet->stream_index];
    check(packet->dts == AV_NOPTS_VALUE || packet->dts >= 0, "a fragment cannot start before 0");
    if (is_healthy()) {
        check(packet->dts != AV_NOPTS_VALUE && packet->dts <= packet->pts,
              "a picture is shown before it is decoded");
        check(*before == INT64_MIN || packet->dts > *before, "the times go back");
    }
    *before = packet->dts;
}

int av_write_frame(AVFormatContext *oc, AVPacket *packet) {
    check(packet && packet->stream_index < (int)oc->nb_streams, "this track does not exist");
    check(packet->size >= 0, "the packet has no size");
    int number = number_of(packet);
    check(number >= 0 && number < film.count, "this is another packet");
    bool picture = film.packets[number].stream == film_stream();
    check(oc->streams[packet->stream_index]->id == film.packets[number].stream + 1,
          "the packet is in another track");
    if (!picture) {
        check(trace.count < PACKETS_MAX, "there are more packets than in the file");
        trace.sounds[trace.count].number = number;
        trace.sounds[trace.count].fragment = trace.fragments;
        trace.sounds[trace.count].pts = packet->pts;
        trace.sounds[trace.count].dts = packet->dts;
        trace.sounds[trace.count++].duration = packet->duration;
    }
    fake.held++;
    fake.held_bytes += packet->size;
    if (result) { // and not the header, which needs a few packets at once
        check(fake.held <= FRAGMENT_PACKETS, "the head of this fragment is too large");
        check(fake.held_bytes - packet->size <= FRAGMENT_MAX, "the muxer holds too much");
        check_times(packet);
        const Source *source = &film.packets[number];
        if (is_healthy() && source->stream != film_stream() && length_of(source) &&
            tells_length(source))
            check(packet->duration == length_of(source), "the sound does not fit together");
        result->count[number]++;
        result->pts[number] = packet->pts;
        result->dts[number] = packet->dts;
    }
    if (++fake.written != options.fails_at)
        return 0;
    static const int errors[] = {AVERROR(EINVAL), AVERROR_EXIT, AVERROR(ENOMEM)};
    return errors[options.error % 3];
}

// --- the jobs ---

static void free_parameters(void) {
    for (int i = 0; i < fake.fact_count; i++)
        free(fake.facts[i].data);
    for (int i = 0; i < 4; i++) {
        free(fake.in_parameters[i].extradata);
        free(fake.out_parameters[i].extradata);
    }
}

static int64_t start_us(int key) {
    return av_sat_sub64(av_rescale(key_time(&film.packets[film.keys[key]]), INT64_C(1000), 1),
                        film_origin(NULL));
}

// The numbers that the host gives for a segment from one key frame to another one.
static void give_numbers(int64_t *numbers, int from, int to) {
    const Source *first = &film.packets[film.keys[from]];
    for (int i = NUMBER_BEGIN; i <= NUMBER_OF_FRAGMENT; i++)
        numbers[i] = NOT_SET;
    numbers[NUMBER_FROM_TIME] = key_time(first);
    numbers[NUMBER_FROM_POSITION] = first->pos;
    numbers[NUMBER_FROM_TWICE] = 0;
    for (int i = 0; i < film.key_count; i++)
        if (i != from && key_time(&film.packets[film.keys[i]]) == key_time(first))
            numbers[NUMBER_FROM_TWICE] = 1;
    numbers[NUMBER_OF_FRAGMENT] = 1;
    for (int i = from - 1; i >= 0 && numbers[NUMBER_BEGIN] == NOT_SET; i--)
        if (start_us(i) < start_us(from) - 1000000)
            numbers[NUMBER_BEGIN] = key_time(&film.packets[film.keys[i]]);
    if (from)
        numbers[NUMBER_FROM_US] = start_us(from);
    if (to < film.key_count) {
        numbers[NUMBER_TO_TIME] = key_time(&film.packets[film.keys[to]]);
        numbers[NUMBER_TO_US] = start_us(to);
    }
}

static void check_header(const AVCodecParameters *par) {
    if (film.first < 0 || par->codec_id != AV_CODEC_ID_HEVC || options.header < HVCC_HEAD ||
        film.header[0] != 1 || film.header[HVCC_ARRAYS] || !par->extradata[HVCC_ARRAYS])
        return;
    const uint8_t *at = par->extradata + HVCC_HEAD, *end = par->extradata + par->extradata_size;
    for (int i = 0; i < par->extradata[HVCC_ARRAYS]; i++) {
        check(end - at > HVCC_ARRAY_HEAD && at[1] == 0 && at[2] == 1, "a list of sets is cut off");
        int size = at[3] << 8 | at[4];
        check(end - at - HVCC_ARRAY_HEAD >= size, "a set is cut off");
        check((at[0] & 63) == (at[HVCC_ARRAY_HEAD] >> 1 & 63), "the set is of another kind");
        at += HVCC_ARRAY_HEAD + size;
    }
    check(at == end, "there is something behind the sets");
}

static int start_job(const int64_t *numbers) {
    memset(&trace, 0, offsetof(Trace, sounds));
    if (is_header) {
        memset(&header, 0, sizeof header);
        trace.err = header_run(0, numbers);
    } else {
        memset(&the_segment, 0, sizeof the_segment);
        trace.err = segment_run(0, numbers);
    }
    return trace.err;
}

// Runs the same job for a result without the film, and compares both.
static void run_without_film(const int64_t *numbers) {
    static Trace with;
    // What ends such a run is counted in records and packets, and these are fewer without the film.
    if (!(options.flags & NO_FILM) || options.records || options.fails_at)
        return;
    memcpy(&with, &trace, offsetof(Trace, sounds) + trace.count * sizeof trace.sounds[0]);
    int64_t changed[MAX_PARAMETERS];
    memcpy(changed, numbers, sizeof changed);
    changed[NUMBER_NO_FILM] = 1;
    void *before = result;
    result = NULL;
    no_film = true;
    int err = start_job(changed);
    no_film = false;
    result = before;
    free_parameters();
    if (with.tracks == 1) {
        check(err < 0 && !trace.tracks, "there is a result without a track");
        return;
    }
    check(err == with.err && trace.tracks == with.tracks,
          "without the film it ends in another way");
    check(trace.reads == with.reads, "without the film it reads another part of the file");
    check(trace.count == with.count && trace.fragments == with.fragments,
          "without the film there is more or less sound");
    for (int i = 0; i < trace.count; i++)
        check(trace.sounds[i].number == with.sounds[i].number &&
                  trace.sounds[i].fragment == with.sounds[i].fragment &&
                  trace.sounds[i].pts == with.sounds[i].pts &&
                  trace.sounds[i].dts == with.sounds[i].dts &&
                  trace.sounds[i].duration == with.sounds[i].duration,
              "without the film the sound is another one");
    for (int i = 0; i < 4; i++)
        check(i == film_stream() || trace.leads[i] == with.leads[i],
              "the edit list is another one");
    check(trace.start == with.start && trace.cut == with.cut && trace.refused <= with.refused,
          "without the film the end is another one");
}

static void run_header(const int64_t *numbers) {
    is_header = true;
    result = NULL;
    to_time = NOT_SET;
    unit = (AVRational){0};
    int err = start_job(numbers);
    if (is_healthy() && is_refused())
        check(err == AVERROR(ENOTSUP), "a list that has no place in fragments is not refused");
    check(err <= 0 && (err < 0 || fake.ended || fake.over), "it does not say how it ended");
    check(err < 0 || !fake.over, "it does not end when the host does");
    bool tells = err >= 0 && options.flags & HDR && is_healthy() && film.first >= 0;
    check(!tells || fake.fact_count == 2, "the header lacks what the first picture says");
    for (unsigned i = 0; i < fake.out.nb_streams; i++)
        if (err >= 0 && fake.out_list[i]->id == film_stream() + 1)
            check_header(fake.out_list[i]->codecpar);
    free_parameters();
    run_without_film(numbers);
    is_header = false;
}

static int run_segment(const int64_t *numbers) {
    to_time = numbers[NUMBER_TO_TIME];
    to_us = numbers[NUMBER_TO_US];
    int err = start_job(numbers);
    bool last_one = numbers[NUMBER_TO_TIME] == NOT_SET;
    if (is_healthy() && !err)
        check(options.flags & ENDS_EARLY ? fake.cut || !last_one : !fake.cut,
              "it is wrong about the end of the file");
    free_parameters();
    run_without_film(numbers);
    return err;
}

static void forget_last(void) {
    for (int i = 0; i < 4; i++)
        last[i] = INT64_MIN;
}

// Whether a picture that is hidden behind the end of the film has to be there, for one that is
// not hidden and is decoded later, but in front of this packet.
static bool is_needed(const Source *packet, int end) {
    int between = 0;
    for (const Source *next = next_of(packet); next && next - film.packets < end;
         next = next_of(next)) {
        if (!next->hidden)
            return between < HELD_MAX;
        between++;
    }
    return false;
}

static void check_picture(int number) {
    const Source *packet = &film.packets[number];
    int64_t pts = whole.pts[number], from = expected_time(film.shown_from);
    if (!packet->hidden)
        check(pts == expected_time(packet->pts) +
                         (packet->pts == film.shown_from && options.hidden % 16
                              ? expected_hidden_us() + expected_behind_us()
                              : 0),
              "a picture has another time than in the original");
    else if (packet->pts < film.shown_from)
        check(pts >= from && pts < from + expected_hidden_us(),
              "a picture is not hidden at the start");
    else
        check(pts < expected_time(film.shown_to) && pts >= expected_time(film.shown_to) - 1000,
              "a picture is not hidden at the end");
    int64_t dts = whole.dts[number], begin = expected_time(first_shown_dts());
    check(packet->dts >= first_shown_dts() ? dts == expected_time(packet->dts)
                                           : dts >= expected_time(start_of_film()) && dts < begin,
          "a picture is decoded at a wrong time");
    const Source *other = next_of(packet);
    for (int i = 0; i < 2 * HELD_MAX && other; i++, other = next_of(other))
        if (whole.count[other - film.packets])
            check((packet->pts < other->pts) == (pts < whole.pts[other - film.packets]),
                  "two pictures are not in their order");
}

static int cuts[4]; // the numbers of the key frames between the segments

// Gives the first packet behind the segment of a picture.
static int end_of_segment(int number) {
    for (int i = 1; i < 3; i++)
        if (film.keys[cuts[i]] > number)
            return film.keys[cuts[i]];
    return film.count;
}

// Whether a packet of sound is not left out. Those are of which less than half is heard, because
// they begin before the start of the file.
static bool is_heard(const Source *packet) {
    const Source *next = next_of(packet);
    int64_t start = film.origin / 1000;
    return packet->stream == film_stream() || !next || next->dts - start >= start - packet->dts;
}

static void check_whole_film(void) {
    bool edited = hides(film_stream());
    for (int i = 0; i < film.count; i++) {
        int stream = film.packets[i].stream;
        bool wanted =
            stream == film_stream() || (options.wanted >> stream & 1 &&
                                        options.codecs[stream] % 7 != 4 && !is_unclear(stream));
        bool at_end = stream == film_stream() && film.packets[i].hidden &&
                      film.packets[i].pts >= film.shown_to;
        if (at_end)
            wanted = is_needed(&film.packets[i], film.count);
        wanted = wanted && is_heard(&film.packets[i]);
        check(whole.count[i] == wanted, "the whole film lacks a packet or has too many");
        // If it is only needed in the next segment, no decoder would have it there.
        if (at_end)
            wanted = is_needed(&film.packets[i], end_of_segment(i));
        check(joined.count[i] == wanted, "a packet is not in exactly one segment");
        if (whole.count[i] && edited && stream == film_stream())
            check_picture(i);
        if (!wanted)
            continue;
        check(whole.pts[i] == joined.pts[i], "a packet is shown at another time in a segment");
        check(options.flags & UNEVEN || whole.dts[i] == joined.dts[i],
              "a packet is decoded at another time in a segment");
    }
}

static void run_segments(int64_t *numbers) {
    cuts[1] = options.cuts[0] % film.key_count;
    cuts[2] = options.cuts[1] % film.key_count;
    cuts[3] = film.key_count;
    if (cuts[1] > cuts[2])
        FFSWAP(int, cuts[1], cuts[2]);
    forget_last();
    result = &joined;
    for (int i = 0; i < 3; i++) {
        if (cuts[i] == cuts[i + 1])
            continue;
        if (options.flags & UNEVEN) // only in a segment of its own
            forget_last();
        give_numbers(numbers, cuts[i], cuts[i + 1]);
        int err = run_segment(numbers);
        check(!is_healthy() || !err, "a segment failed");
    }
    forget_last();
    result = &whole;
    give_numbers(numbers, 0, film.key_count);
    run_segment(numbers);
    if (is_healthy())
        check_whole_film();
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
    if (size < sizeof options)
        return -1;
    memcpy(&options, data, sizeof options);
    data += sizeof options;
    size -= sizeof options;
    size_t more = (size_t)options.header + options.picture;
    if (size < more)
        return -1;
    options.start %= 10000000;
    film.header = malloc(options.header);
    film.picture = malloc(options.picture);
    memcpy((void *)film.header, data + size - more, options.header);
    memcpy((void *)film.picture, data + size - options.picture, options.picture);
    Item items[ITEMS_MAX];
    int count = (int)FFMIN((size - more) / sizeof(Item), ITEMS_MAX);
    memcpy(items, data, count * sizeof(Item));
    make_film(items, count);
    memset(&whole, 0, sizeof whole);
    memset(&joined, 0, sizeof joined);

    int64_t numbers[MAX_PARAMETERS] = {NOT_SET, options.wanted};
    run_header(numbers);
    if (options.flags & WILD) {
        forget_last();
        result = &joined;
        for (int i = NUMBER_BEGIN; i <= NUMBER_OF_FRAGMENT; i++)
            numbers[i] = i < film.count ? film.packets[i].pts : NOT_SET;
        run_segment(numbers);
    } else if (film.key_count && !is_refused()) {
        run_segments(numbers);
    }
    free((void *)film.header);
    free((void *)film.picture);
    return 0;
}
