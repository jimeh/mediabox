// Fuzzes module/segment.c, module/order.c and module/sets.c. An input has Options and a list of
// Items, which make a film with its sound, and behind them the header of the film and its first
// picture. FFmpeg and its muxer are stand-ins.
//
// The film is made into segments at some of its key frames. Together they must have each packet of
// the file exactly once, with the same times as one segment with the whole film, and the times for
// decoding have to go on from one segment to the next, without a small gap in the sound. With the
// flag WILD, the film and the numbers of the host can be anything, and only what goes to the muxer
// is checked.
#include <stdlib.h>
#include <string.h>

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
} Options;

enum {
    WILD = 1,
    UNEVEN = 2,     // the pictures have different lengths
    HIGH_444 = 4,   // the profile for which an old x264 is important
    BY_PARTS = 8,   // the file is damaged at the end
    NOT_FOUND = 16, // FFmpeg ends up somewhere else
    ENDS_EARLY = 32,
    HDR = 64, // the first picture has facts that the header lacks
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
    WAIT = 3000, // for sound, in milliseconds
    // Of a packet with sound, so that 1 is less than that, and that the next one is always
    // read: the wait and EARLY_MAX_US, without what the sound of other tracks is early.
    LENGTH_MIN = 4,
    LENGTH_MAX = WAIT + EARLY_MAX_US / 1000 - SOUND_EARLY - SOUND_LATE,
};

static Options options;

typedef struct Source {
    int stream, size;
    int64_t pts, dts, pos;
    int64_t duration; // what the file says, which can be wrong by 1
    bool key;
} Source;

static struct {
    Source packets[PACKETS_MAX];
    int count;
    int keys[KEYS_MAX]; // where these are in the list
    int key_count;
    const uint8_t *header, *picture; // exactly as long as the options say
    int first;                       // the packet with that picture
} film;

static struct {
    AVFormatContext in, out;
    AVInputFormat format;
    FFStream ins[4];
    AVStream outs[4], *in_list[4], *out_list[4];
    AVCodecParameters in_parameters[4], out_parameters[4];
    AVIndexEntry entry;
    int next; // packet
    int written, records, sent_tracks, tries;
    bool over, ended, cut;
    AVPacketSideData facts[2]; // that were added to the header
    int fact_count;
    int64_t held_bytes;
    int held;
} fake;

static int64_t last[4]; // times for decoding, which go on in the next segment

static struct {
    int count[PACKETS_MAX];
    int64_t pts[PACKETS_MAX], dts[PACKETS_MAX];
} whole, joined, *result;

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

// --- the film ---

static int64_t picture_time(int64_t number) {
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
    for (const Source *next = packet + 1; next < film.packets + film.count; next++)
        if (next->stream == packet->stream)
            return next;
    return NULL;
}

// Gives how long a packet with sound really is, or 0 if that is a gap or not known.
static int64_t length_of(const Source *packet) {
    const Source *next = next_of(packet);
    int64_t length = next ? next->dts - packet->dts : 0;
    return length >= LENGTH_MIN && length <= LENGTH_MAX ? length : 0;
}

static void set_lengths(void) {
    for (int i = 0; i < film.count; i++) {
        Source *packet = &film.packets[i];
        if (options.flags & WILD)
            packet->duration = (int64_t)((uint64_t)packet->size << packet->size % 64);
        else if (packet->stream != film_stream() && length_of(packet))
            packet->duration = length_of(packet) + packet->size / 16 % 3 - 1;
    }
}

static void make_film(const Item *items, int count) {
    // The pictures that were read, and the time that they have taken if they are uneven.
    int64_t pictures = 0, decoded = 0, longer = 0;
    int64_t sounds[4] = {INT64_MIN, INT64_MIN, INT64_MIN, INT64_MIN};
    film.count = film.key_count = 0;
    film.first = -1;
    for (int i = 0; i < count; i++) {
        const Item *item = &items[i];
        int stream = (item->kind & 3) % stream_count();
        if (options.flags & WILD) {
            int64_t time = (int64_t)((uint64_t)(int64_t)item->offset << item->length % 64);
            add_packet(item, stream, time, av_sat_sub64(time, item->kind), item->kind & KEY);
            continue;
        }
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
        }
        pictures += earlier + 1;
    }
    set_lengths();
}

// --- the host ---

int32_t mediabox_record(int32_t kind, const void *data, int32_t length) {
    check(!fake.over && !fake.ended, "it goes on after the end");
    const uint8_t *bytes = data;
    if (kind == RECORD_PART) {
        check(!fake.sent_tracks && length % 4 == 0, "the tracks are wrong here");
        fake.sent_tracks = length / 4;
        check((int)AV_RL32(bytes) == film_stream(), "the film is not the first track");
        for (int i = 4; i < length; i += 4) {
            int stream = (int)AV_RL32(bytes + i);
            check(stream < stream_count() && stream != film_stream(), "this is no sound");
            check(i == 4 || stream > (int)AV_RL32(bytes + i - 4), "the sound is not in its order");
        }
    } else {
        check(kind == RECORD_PART_END && length == 12 && fake.sent_tracks, "the end is wrong here");
        check(AV_RL32(bytes + 8) <= 1 && AV_RL64(bytes) <= (uint64_t)film.count, "it is not valid");
        check(!fake.held, "the muxer still has packets");
        fake.ended = true;
        fake.cut = AV_RL32(bytes + 8);
    }
    if (options.records && ++fake.records >= options.records) {
        fake.over = true;
        return -1;
    }
    return 0;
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
    int64_t start = film.count ? INT64_MAX : 0;
    for (int i = 0; i < film.count; i++)
        start = FFMIN(start, film.packets[i].pts * 1000);
    return start;
}

static int64_t key_time(const Source *packet) {
    return is_mp4() ? packet->dts : packet->pts;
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

static int64_t first_dts(int stream) {
    for (int i = 0; i < film.count; i++)
        if (film.packets[i].stream == stream)
            return film.packets[i].dts;
    return AV_NOPTS_VALUE;
}

int seek_open(AVFormatContext **result, uint64_t extension) {
    (void)extension;
    static const char *const names[] = {"matroska,webm", "mov,mp4", "mov,mp4", "mpegts"};
    static const enum AVCodecID films[] = {AV_CODEC_ID_H264, AV_CODEC_ID_HEVC, AV_CODEC_ID_AV1};
    static const enum AVCodecID sounds[] = {AV_CODEC_ID_AAC, AV_CODEC_ID_AC3, AV_CODEC_ID_EAC3,
                                            AV_CODEC_ID_FLAC, AV_CODEC_ID_TRUEHD};
    memset(&fake, 0, sizeof fake);
    AVFormatContext *ic = *result = &fake.in;
    fake.format.name = names[options.format % 4];
    ic->iformat = &fake.format;
    ic->streams = fake.in_list;
    ic->nb_streams = (unsigned)stream_count();
    for (int i = 0; i < stream_count(); i++) {
        AVStream *st = ic->streams[i] = &fake.ins[i].pub;
        AVCodecParameters *par = st->codecpar = &fake.in_parameters[i];
        st->index = i;
        fake.ins[i].first_dts = first_dts(i);
        st->time_base = (AVRational){1, 1000};
        par->sample_rate = 48000;
        par->ch_layout.nb_channels = 2;
        par->codec_type = AVMEDIA_TYPE_AUDIO;
        par->codec_id = sounds[options.codecs[i] % 5];
        par->initial_padding = options.codecs[i];
        if (i != film_stream())
            continue;
        st->r_frame_rate = (AVRational){24000, 1001};
        par->codec_type = AVMEDIA_TYPE_VIDEO;
        par->codec_id = films[options.codecs[i] % 3];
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
    check(oc == &fake.out && fake.sent_tracks == (int)oc->nb_streams, "it begins too early");
    return 0;
}

void output_set_lead(AVStream *out, int64_t lead) {
    check(out->index < (int)fake.out.nb_streams && lead >= 0 && lead <= 60000, "the lead is wrong");
}

int output_header(AVFormatContext *oc) {
    (void)oc;
    fake.held = 0;
    return 0;
}

int output_begin_fragments(AVFormatContext *oc, int64_t number) {
    (void)number;
    return output_begin_header(oc);
}

int output_fragment(AVFormatContext *oc) {
    (void)oc;
    fake.held = 0;
    fake.held_bytes = 0;
    return 0;
}

// --- FFmpeg ---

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

const AVIndexEntry *avformat_index_get_entry(AVStream *st, int index) {
    check(is_mp4() && !index, "it needs no index");
    fake.entry.timestamp = first_dts(st->index);
    return fake.entry.timestamp == AV_NOPTS_VALUE ? NULL : &fake.entry;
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
    (void)count;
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
    (void)packet;
    check(!av_cmp_q(from, to), "the track has another unit");
}

int av_read_frame(AVFormatContext *ic, AVPacket *packet) {
    check(!packet->data, "the last packet is still there");
    while (fake.next < film.count &&
           ic->streams[film.packets[fake.next].stream]->discard == AVDISCARD_ALL)
        fake.next++;
    if (fake.next >= film.count)
        return options.flags & BY_PARTS ? AVERROR_INVALIDDATA : AVERROR_EOF;
    const Source *source = &film.packets[fake.next];
    *packet = (AVPacket){
        .pts = source->pts,
        .dts = source->dts,
        .duration = source->duration,
        .pos = source->pos,
        .stream_index = source->stream,
        .size = source->size,
        .data = (uint8_t *)zeros,
        .flags = source->key ? AV_PKT_FLAG_KEY : 0,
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
    fake.held++;
    fake.held_bytes += packet->size;
    if (result) { // and not the header, which needs a few packets at once
        check(fake.held <= FRAGMENT_PACKETS, "the head of this fragment is too large");
        check(fake.held_bytes - packet->size <= FRAGMENT_MAX, "the muxer holds too much");
        check_times(packet);
        const Source *source = &film.packets[number];
        if (is_healthy() && source->stream != film_stream() && length_of(source))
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
    numbers[NUMBER_WAIT_US] = WAIT * 1000;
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

static void run_header(const int64_t *numbers) {
    memset(&header, 0, sizeof header);
    result = NULL;
    int err = header_run(0, numbers);
    check(err <= 0 && (err < 0 || fake.ended || fake.over), "it does not say how it ended");
    check(err < 0 || !fake.over, "it does not end when the host does");
    bool tells = err >= 0 && options.flags & HDR && is_healthy() && film.first >= 0;
    check(!tells || fake.fact_count == 2, "the header lacks what the first picture says");
    for (unsigned i = 0; i < fake.out.nb_streams; i++)
        if (err >= 0 && fake.out_list[i]->id == film_stream() + 1)
            check_header(fake.out_list[i]->codecpar);
    free_parameters();
}

static int run_segment(const int64_t *numbers) {
    memset(&the_segment, 0, sizeof the_segment);
    int err = segment_run(0, numbers);
    bool last_one = numbers[NUMBER_TO_TIME] == NOT_SET;
    if (is_healthy() && !err)
        check(options.flags & ENDS_EARLY ? fake.cut || !last_one : !fake.cut,
              "it is wrong about the end of the file");
    free_parameters();
    return err;
}

static void forget_last(void) {
    for (int i = 0; i < 4; i++)
        last[i] = INT64_MIN;
}

static void check_whole_film(void) {
    for (int i = 0; i < film.count; i++) {
        int stream = film.packets[i].stream;
        bool wanted = stream == film_stream() ||
                      (options.wanted >> stream & 1 && options.codecs[stream] % 5 != 4);
        check(whole.count[i] == wanted, "the whole film lacks a packet or has too many");
        check(joined.count[i] == wanted, "a packet is not in exactly one segment");
        if (!wanted)
            continue;
        check(whole.pts[i] == joined.pts[i], "a packet is shown at another time in a segment");
        check(options.flags & UNEVEN || whole.dts[i] == joined.dts[i],
              "a packet is decoded at another time in a segment");
    }
}

static void run_segments(int64_t *numbers) {
    int cuts[4] = {0, options.cuts[0] % film.key_count, options.cuts[1] % film.key_count,
                   film.key_count};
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
    } else if (film.key_count) {
        run_segments(numbers);
    }
    free((void *)film.header);
    free((void *)film.picture);
    return 0;
}
