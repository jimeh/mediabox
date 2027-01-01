// Fuzzes module/fragments.c and module/io.c. An input is an MP4 file with the Options behind it,
// which say how the host answers and what FFmpeg has found in the file.
//
// This file includes both sources, because it has to clear their variables: an instance of the
// module does one job, and here one process does them all. The functions of FFmpeg that open a file
// are stand-ins, which only read and jump.
#include <stdlib.h>

#include <sanitizer/asan_interface.h>

#include "../module/fragments.c"
#include "../module/io.c"

_Static_assert(sizeof(void *) == 4 && sizeof(size_t) == 4 && sizeof(long) == 4 &&
                   _Alignof(int64_t) == 8,
               "the types must be like those of wasm32");

typedef struct __attribute__((packed)) Options {
    uint8_t requests;    // that the run may make, 0 is REQUESTS_MAX
    uint8_t read_blocks; // of 16 KiB that it may read, 0 is READ_BLOCKS
    uint8_t last_answer; // the request after this one ends the run, 0 is none
    uint8_t missing;     // how many bytes each answer is too short
    uint8_t streams;     // that FFmpeg has found, their numbers start with 1, 255 is too many
    uint8_t sounds;      // a bit for each of the first 8 streams: a sound, and not a film
    uint16_t flags;
    uint8_t hole_bits;   // the file has a hole of 2^n zeros, 0 is none
    uint16_t hole_at;    // where it starts
    uint32_t jump;       // where FFmpeg reads, from the start and the end
    uint16_t answer_max; // the most bytes in an answer, 0 is no limit
    uint32_t go_to;      // where FFmpeg shall go on, and not look for the end, 0 is none
} Options;

enum {
    NOT_MOV = 1,      // FFmpeg took the file for something else
    HAS_DEFAULTS = 2, // FFmpeg found the box trex
    NO_TIMES = 4,     // no start and duration of the streams
    LAST_TIMES = 8,   // the largest ones
    PACKETS_FAIL = 16,
    KEYS_FAIL = 32,
    READS_HEADS = 64, // FFmpeg has read on to the end, for the heads of all fragments
    OPEN_AGAIN = 128,
    ENDS = 256,      // the whole file was read
    NO_MEMORY = 512, // for more than one range
};

enum {
    REQUESTS_MAX = 200,
    READ_BLOCKS = 128, // more would mostly search through the hole, which takes long
    READ_BLOCK = 16 << 10,
    STREAMS_MAX = MAX_STREAMS + 4,
    SAMPLES = 9, // of the first track, in the fragments that FFmpeg has read
    START_OF_FRAGMENT = 500,
};

static Options options;
static struct {
    const uint8_t *content;
    int64_t length; // of the content, without the hole
    int64_t hole;
    int64_t requests, bytes; // that are left, as the host counts them
    int answers;
} file;
static struct {
    bool on;
    int count;
    int64_t start[REQUESTS_MAX + 1], end[REQUESTS_MAX + 1];
} seen; // what was read for a segment

static int64_t file_size(void) {
    return file.length + file.hole;
}

// Copies the part of a range that lies in a piece of the file. Without bytes, the piece is the
// hole.
static void copy_piece(uint8_t *to, int64_t at, int length, int64_t start, int64_t end,
                       const uint8_t *bytes) {
    int64_t from = FFMAX(at, start), until = FFMIN(at + length, end);
    if (from >= until)
        return;
    if (bytes)
        memcpy(to + (from - at), bytes + (from - start), until - from);
    else
        memset(to + (from - at), 0, until - from);
}

static void copy_file(uint8_t *to, int64_t at, int length) {
    int64_t hole_at = file.hole ? options.hole_at : file.length;
    copy_piece(to, at, length, 0, hole_at, file.content);
    copy_piece(to, at, length, hole_at, hole_at + file.hole, NULL);
    copy_piece(to, at, length, hole_at + file.hole, file_size(), file.content + hole_at);
}

static void check(bool right, const char *text) {
    if (right)
        return;
    fprintf(stderr, "FAULT: %s\n", text);
    abort();
}

static void check_bytes(int64_t at, const uint8_t *bytes, int length) {
    uint8_t *right = malloc(length);
    copy_file(right, at, length);
    check(!memcmp(bytes, right, length), "these are not the bytes of the file");
    free(right);
}

// --- the host ---

// Gives the end of the memory that a part of the module has for bytes of the file.
static const uint8_t *end_of_buffer(const uint8_t *at) {
    Range *ranges[] = {&input.window, &input.loaded};
    for (int i = 0; i < 2; i++)
        if (at >= ranges[i]->bytes && at < ranges[i]->bytes + READ_MAX)
            return ranges[i]->bytes + READ_MAX;
    for (int i = 0; i < input.reader_count; i++)
        if (at >= input.readers[i].bytes && at < input.readers[i].bytes + READ_MAX)
            return input.readers[i].bytes + READ_MAX;
    return NULL;
}

int32_t mediabox_read(int64_t offset, void *buffer, int32_t length) {
    check(offset >= 0 && offset < file_size() && length > 0 && length <= READ_MAX &&
              length <= file_size() - offset,
          "this is not in the file");
    uint8_t *start = buffer;
    const uint8_t *end = end_of_buffer(start);
    check(end && end - start >= length, "the answer can be larger than its buffer");
    // Nothing may look at what the host did not write, and at the rest of an older answer.
    __asan_poison_memory_region(start, end - start);

    if (--file.requests < 0 || length > file.bytes) {
        check(!input.extra, "an extra read ends the run");
        return -1;
    }
    if (options.last_answer && ++file.answers > options.last_answer)
        return -1;
    int32_t read = length > options.missing ? length - options.missing : 1;
    if (options.answer_max)
        read = FFMIN(read, options.answer_max);
    file.bytes -= read;
    __asan_unpoison_memory_region(start, read);
    copy_file(start, offset, read);
    // It can end in what another track had long ago. That needs no more requests.
    for (int i = 0; seen.on && i < seen.count; i++)
        check(offset >= seen.end[i] || offset < seen.start[i], "it reads this twice");
    if (seen.on && seen.count <= REQUESTS_MAX) {
        seen.start[seen.count] = offset;
        seen.end[seen.count++] = offset + read;
    }
    return read;
}

// --- the other parts of the module ---

int packets_send(void) {
    return options.flags & PACKETS_FAIL ? -1 : 0;
}

int keys_send(void) {
    return options.flags & KEYS_FAIL ? -1 : 0;
}

void log_warning(const char *text) {
    (void)text;
}

bool stream_is_moving(const AVStream *st) {
    return st->codecpar->codec_type == AVMEDIA_TYPE_VIDEO;
}

// --- FFmpeg ---

void av_log(void *context, int level, const char *format, ...) {
    (void)context, (void)level, (void)format;
}

static struct {
    AVFormatContext context;
    FFInputFormat format;
    MOVContext mov;
    FFIOContext io;
    uint8_t buffer[READ_NORMAL];
    FFStream streams[STREAMS_MAX];
    AVStream *list[STREAMS_MAX];
    AVCodecParameters parameters[STREAMS_MAX];
    MOVStreamContext samples; // of all streams
    AVPacket packet;
    bool failed;          // once
    bool sound;           // the samples are IAMF, and FFmpeg still has what it reads them with
    AVIndexEntry *sample; // if the module looks at each of them
    AVIndexEntry *next;   // for each stream, the one that FFmpeg reads next
} fake;

// What the header says about the samples is in the lowest bits of the jump, and then that the first
// opening fails.
enum {
    SAMPLES_HERE = 1,
    HAS_SAMPLES = 2,
    HAS_KEYS = 4,
    ONLY_KEYS = 8,
    EMPTY_LIST = 16,
    FAILS_ONCE = 32,
};

const AVCodecDescriptor *avcodec_descriptor_get(enum AVCodecID id) {
    static const AVCodecDescriptor only_keys = {.props = AV_CODEC_PROP_INTRA_ONLY};
    (void)id;
    return options.jump & ONLY_KEYS ? &only_keys : NULL;
}

AVFormatContext *avformat_alloc_context(void) {
    return &fake.context;
}

void *av_mallocz(size_t size) {
    return calloc(1, size);
}

void *av_malloc(size_t size) {
    if (input.places && size == READ_MAX)
        return options.flags & NO_MEMORY && input.reader_count ? NULL : malloc(size);
    check(size == sizeof fake.buffer, "this is another buffer");
    return fake.buffer;
}

int av_dict_set_int(AVDictionary **options_, const char *key, int64_t value, int flags) {
    (void)options_, (void)key, (void)value, (void)flags;
    return 0;
}

void av_dict_free(AVDictionary **options_) {
    (void)options_;
}

AVIOContext *avio_alloc_context(unsigned char *buffer, int size, int write_flag, void *opaque,
                                int (*read_)(void *, uint8_t *, int),
                                int (*write_)(void *, const uint8_t *, int),
                                int64_t (*seek_)(void *, int64_t, int)) {
    fake.io.pub.buffer = buffer;
    (void)size, (void)write_flag, (void)opaque, (void)write_;
    fake.io.pub.read_packet = read_;
    fake.io.pub.seek = seek_;
    return &fake.io.pub;
}

void avformat_close_input(AVFormatContext **context) {
    check(*context == &fake.context, "it closes another file");
    memset(*context, 0, sizeof **context);
    *context = NULL;
}

void av_freep(void *pointer) {
    bool sound = pointer == (void *)&fake.samples.iamf && !fake.sound;
    check(sound || *(void **)pointer == fake.buffer, "it frees another buffer");
    *(void **)pointer = NULL;
}

void avio_context_free(AVIOContext **io) {
    check(*io == &fake.io.pub && !fake.io.pub.buffer,
          "it frees something else, or before the buffer");
    memset(&fake.io, 0, sizeof fake.io);
    *io = NULL;
}

static void read_at(int64_t offset, int whence, int length) {
    int64_t at = fake.io.pub.seek(NULL, offset, whence);
    check(at < 0 || whence != SEEK_SET || at == offset, "it went to another place");
    // Of the right size, so that reading too much is found.
    uint8_t *bytes = malloc(length);
    for (int i = 0; at >= 0 && i < 2; i++) {
        int read = fake.io.pub.read_packet(NULL, bytes, length);
        if (read <= 0)
            break;
        check(read <= length, "it read more than it was asked for");
        check_bytes(at, bytes, read);
        at += read;
    }
    free(bytes);
}

int avformat_open_input(AVFormatContext **context, const char *name, const AVInputFormat *format,
                        AVDictionary **options_) {
    (void)format, (void)options_;
    check(strlen(name) <= 10, "the name is too long");
    check(fake.io.pub.seek(NULL, 0, AVSEEK_SIZE) == file_size(), "this is not the size");
    read_at(0, SEEK_SET, 2048);
    read_at(options.jump, SEEK_SET, 1 + options.jump % (100 << 10));
    read_at(-(int64_t)options.jump, SEEK_END, 1 + options.jump % 5000);
    read_at((int32_t)options.jump, SEEK_CUR | AVSEEK_FORCE, 32 << 10);
    read_at(INT64_MAX, SEEK_CUR, 1);
    read_at(INT64_MIN, SEEK_END, 1);

    if (options.jump & FAILS_ONCE && !fake.failed) {
        fake.failed = true;
        avformat_close_input(context); // but nobody frees what is read with
        return AVERROR_INVALIDDATA;
    }
    AVFormatContext *ic = *context;
    fake.format.p.name = options.flags & NOT_MOV ? "matroska,webm" : "mov,mp4,m4a,3gp,3g2,mj2";
    fake.mov.trex_count = options.flags & HAS_DEFAULTS ? 1 : 0;
    fake.samples.pb = options.jump & SAMPLES_HERE ? ic->pb : NULL;
    fake.samples.sample_count = options.jump & HAS_SAMPLES ? 9 : 0;
    fake.samples.keyframe_count = options.jump & HAS_KEYS ? 1 : 0;
    fake.samples.keyframe_absent = options.jump & EMPTY_LIST ? 1 : 0;
    ic->iformat = &fake.format.p;
    ic->priv_data = &fake.mov;
    ic->streams = fake.list;
    ic->nb_streams = options.streams == UINT8_MAX ? STREAMS_MAX : options.streams;
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        AVStream *st = fake.list[i] = &fake.streams[i].pub;
        st->id = (int)i + 1;
        st->priv_data = &fake.samples;
        st->time_base = (AVRational){1, 48000};
        st->codecpar = &fake.parameters[i];
        st->codecpar->codec_type =
            i < 8 && options.sounds >> i & 1 ? AVMEDIA_TYPE_AUDIO : AVMEDIA_TYPE_VIDEO;
    }
    return 0;
}

int avformat_index_get_entries_count(const AVStream *st) {
    check(fake.sample || st == &fake.streams[0].pub, "this is another stream");
    return SAMPLES;
}

const AVIndexEntry *avformat_index_get_entry(AVStream *st, int index) {
    if (fake.next) {
        check(!fake.mov.atom_depth, "this sample has no place yet");
        const AVIndexEntry *next = &fake.next[st->id - 1];
        return next->size ? next : NULL;
    }
    check(fake.sample || input.places, "nothing needs a sample here");
    return fake.sample && index >= 0 && index < SAMPLES ? fake.sample : NULL;
}

// --- the job, as far as probe.c does it with a fragmented file, and the part of keys.c ---

void ff_iamf_read_deinit(IAMFDemuxContext *iamf) {
    check(iamf && iamf == fake.samples.iamf && fake.sound, "it frees something else");
    fake.sound = false;
}

void av_packet_unref(AVPacket *packet) {
    check(packet == &fake.packet, "this is another packet");
}

// What the jump says about the heads. Above that, it has the place where the last fragment starts.
enum {
    ALL_GIVEN = 1,
    FOUND_DATA = 2,
    GOES_BEHIND = 4,
    NO_ERROR = 8,
    IS_IAMF = 16,
    GOES_ON = 32, // FFmpeg knows another fragment, or what comes behind the last one
    HEAD_BITS = 6,
};

// Where FFmpeg would go on, which is 0 if it does not know a place.
static int64_t next_place(void) {
    return options.jump & GOES_ON ? file_size() + (options.jump & GOES_BEHIND ? 1 : 0) : 0;
}

// Reads on to the end, or to a damaged head.
static int read_all_heads(AVFormatContext *ic, AVPacket *packet) {
    (void)packet;
    check(!fake.samples.iamf, "FFmpeg reads the sound");
    check(ic->streams[0]->discard == AVDISCARD_ALL, "FFmpeg reads the data");
    fake.samples.current_sample = options.jump & ALL_GIVEN ? SAMPLES : SAMPLES - 1;
    fake.mov.found_mdat = options.jump & FOUND_DATA ? 1 : 0;
    fake.mov.next_root_atom = next_place();
    fake.mov.frag_index.complete = 1;
    fake.mov.fragment.moof_offset = options.jump >> HEAD_BITS;
    return options.jump & NO_ERROR ? AVERROR_EOF : AVERROR_INVALIDDATA;
}

static void read_heads(AVFormatContext *ic) {
    int64_t last = options.jump >> HEAD_BITS;
    fake.io.pub.buffer_size = 9 << 20;
    input_expect_jumps(ic);
    check(fake.io.pub.buffer_size == (input.places ? AHEAD : (int)sizeof fake.buffer),
          "FFmpeg reads more than it has to");

    fake.format.read_packet = read_all_heads;
    if (options.jump & IS_IAMF) {
        fake.samples.iamf = (void *)&fake.samples; // nobody looks at it
        fake.sound = true;
    }
    ic->streams[0]->discard = AVDISCARD_ALL;
    int err = 0;
    bool all_read = fragments_read_heads(ic, &fake.streams[0].pub, &fake.packet, &err);
    check(!fake.sound && err == (options.jump & NO_ERROR ? AVERROR_EOF : AVERROR_INVALIDDATA),
          "it does not say how this ended");
    check(!fake.mov.next_root_atom && !fake.mov.frag_index.complete,
          "FFmpeg can still go to a wrong place");
    bool goes_behind = next_place() > file_size();
    bool at_end = goes_behind && options.jump & FOUND_DATA;
    at_end |= options.jump & NO_ERROR && (goes_behind || !next_place());
    if (!at_end || options.jump & ALL_GIVEN) {
        check(all_read == at_end, "it is wrong about the end");
        return;
    }
    uint8_t size[4] = {0}, type[4] = {0};
    if (last <= file_size() - 4)
        copy_file(size, last, 4);
    // A size of 1 stands for a longer one behind it.
    if (!all_read || AV_RB32(size) == 1)
        return;
    int64_t end = last + AV_RB32(size);
    check(end > last && end <= file_size() - 8, "the file ends inside the last head");
    copy_file(type, end + 4, 4);
    check(!memcmp(type, "mdat", 4), "there is no data behind the last head");
}

void ff_read_frame_flush(AVFormatContext *ic) {
    check(ic == &fake.context, "this is another file");
}

static void go_to_fragment(AVFormatContext *ic) {
    // FFmpeg has read the first fragment, and an index at the end of the file names another one.
    MOVFragmentStreamInfo read = {.index_entry = 0}, named = {.index_entry = -1};
    MOVFragmentIndexItem items[] = {
        {.moof_offset = START_OF_FRAGMENT, .stream_info = &read, .nb_stream_info = 1},
        {.moof_offset = 2 * START_OF_FRAGMENT, .stream_info = &named, .nb_stream_info = 1},
    };
    fake.mov.frag_index = (MOVFragmentIndex){.item = items, .nb_items = 2};
    fake.streams[0].nb_index_entries = SAMPLES;
    int64_t place = (int32_t)options.go_to;
    FragmentJump jump = fragments_go_to(ic, place);
    check((jump == JUMP_NOT_NEEDED) == (place == START_OF_FRAGMENT), "it is wrong about the first");
    check((jump == JUMP_DONE) == !fake.streams[0].nb_index_entries, "it keeps or loses samples");
    int64_t start = fake.mov.next_root_atom;
    check(jump == JUMP_DONE || !start, "FFmpeg goes elsewhere");
    if (jump == JUMP_DONE) {
        uint8_t head[8];
        check(start >= 0 && start <= file_size() - 8, "this is not in the file");
        copy_file(head, start, 8);
        check(!memcmp(head + 4, "moof", 4), "there is no fragment");
        check(start == place || (start == place - 8 && AV_RB32(head) == 1), "this is another one");
    }
    check(fragments_place(ic, START_OF_FRAGMENT - 1) == -1, "this is in front of all fragments");
    check(fragments_place(ic, INT64_MAX) == START_OF_FRAGMENT, "FFmpeg has not read this one");
    fragments_seek_time(ic->streams[0], place);
    fake.mov.frag_index = (MOVFragmentIndex){0};
}

// FFmpeg has given all packets, and the samples of the last fragment if its head was complete.
static void look_at_end(AVFormatContext *ic) {
    AVIndexEntry sample = {.pos = options.go_to, .size = options.jump % (1 << 20)};
    int64_t head = options.jump >> HEAD_BITS;
    fake.sample = &sample;
    fake.mov.fragment.moof_offset = head;
    for (unsigned i = 0; i < ic->nb_streams; i++)
        ic->streams[i]->discard = options.sounds & 1 ? AVDISCARD_ALL : AVDISCARD_DEFAULT;
    bool early = fragments_end_early(ic);
    bool more = fragments_go_on(ic);
    check(!more || (!(options.sounds & 1) && options.jump & SAMPLES_HERE &&
                    sample.pos + sample.size <= file_size()),
          "there is nothing more in the file");
    fake.sample = NULL;
    if (!(options.sounds & 1) && sample.pos + sample.size > file_size()) {
        check(early, "a sample is behind the end");
        return;
    }
    uint8_t box[8] = {0}, before[8] = {0};
    if (head <= file_size() - 8)
        copy_file(box, head, 8);
    if (head >= 8 && head <= file_size() - 8)
        copy_file(before, head - 8, 8);
    bool starts = !memcmp(box + 4, "moof", 4);
    bool longer = AV_RB32(before) == 1 && !memcmp(before + 4, "moof", 4);
    if (head <= sample.pos || !head || (!starts && !longer))
        check(!early, "there is nothing that was cut off");
    else if (starts && AV_RB32(box) > 1 && !input.over) // others say it elsewhere
        check(early == (AV_RB32(box) >= 8 && head + AV_RB32(box) > file_size()) || longer,
              "it is wrong about the last head");
    else if (!starts && !input.over)
        check(early == (AV_RB64(box) >= 16 && AV_RB64(box) > (uint64_t)(file_size() - head + 8)),
              "it is wrong about the last long head");
}

// Fills the buffer of FFmpeg until there is enough. That can give more, which FFmpeg forgets when
// it jumps.
static void read_enough(int64_t offset, int64_t length) {
    static uint8_t bytes[AHEAD];
    fake.io.pub.seek(NULL, offset, SEEK_SET);
    while (length > 0) {
        int read = fake.io.pub.read_packet(NULL, bytes, sizeof bytes);
        if (read <= 0)
            break;
        check_bytes(offset, bytes, read);
        offset += read;
        length -= read;
    }
}

// Reads fragments as FFmpeg does: some of the first track, then of each other one, and again.
static void read_fragments(AVFormatContext *ic) {
    enum { TRACKS = 10, FRAGMENTS = 4, TURNS = 16, HEAD = 3000 };
    AVIndexEntry next[TRACKS] = {0};
    int count = 1 + options.sounds % TRACKS;
    ic->nb_streams = count;
    for (int k = 0; k < count; k++) {
        AVStream *st = fake.list[k] = &fake.streams[k].pub;
        *st = (AVStream){.id = k + 1, .priv_data = &fake.samples};
    }
    fake.samples.pb = ic->pb;
    fake.next = next;
    input_expect_jumps(ic);
    input_expect_much();
    memset(&seen, 0, sizeof seen);
    seen.on = !(options.flags & NO_MEMORY);
    uint32_t random = options.jump;
    int64_t start = options.go_to & INT32_MAX;
    for (int i = 0; i < FRAGMENTS; i++) {
        fake.mov.atom_depth = 1;
        read_enough(start, HEAD);
        fake.mov.atom_depth = 0;
        int64_t first[TRACKS + 1] = {start + HEAD};
        for (int k = 0; k < count; k++) {
            random = (uint32_t)(random * UINT64_C(1664525) + 1013904223);
            next[k].pos = first[k];
            next[k].size = 1 + (random >> 8) % (random >> 31 ? 3 * READ_MAX : READ_NORMAL);
            first[k + 1] = first[k] + next[k].size;
        }
        start = fake.mov.next_root_atom = first[count];
        int turns = 1 + (random >> 8) % TURNS;
        for (int turn = 1; turn <= turns; turn++)
            for (int k = 0; k < count; k++) {
                int64_t from = next[k].pos;
                next[k].pos = first[k] + (first[k + 1] - first[k]) * turn / turns;
                next[k].size = (int)(first[k + 1] - next[k].pos); // none after the last turn
                read_enough(from, next[k].pos - from);
            }
    }
    seen.on = false;
    fake.next = NULL;
}

static void clear(void) {
    for (int i = 0; i < input.reader_count; i++)
        free(input.readers[i].bytes);
    memset(&film, 0, sizeof film);
    // The two ranges are large and cannot be read before a request has filled them.
    memset(&input, 0, offsetof(typeof(input), window));
    Range *ranges[] = {&input.window, &input.loaded};
    for (int i = 0; i < 2; i++) {
        ranges[i]->start = ranges[i]->length = 0;
        __asan_poison_memory_region(ranges[i]->bytes, sizeof ranges[i]->bytes);
    }
    memset(&fake, 0, sizeof fake);
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
    if (size < sizeof options)
        return -1;
    memcpy(&options, data + size - sizeof options, sizeof options);
    file.content = data;
    file.length = (int64_t)(size - sizeof options);
    file.hole = options.hole_bits % 63 && options.hole_at <= file.length
                    ? INT64_C(1) << options.hole_bits % 63
                    : 0;
    file.answers = 0;
    clear();

    file.bytes = (options.read_blocks ? options.read_blocks : READ_BLOCKS) * READ_BLOCK;
    file.requests = options.requests ? options.requests : REQUESTS_MAX;
    input_start(file_size(), file.bytes, file.requests);
    if (options.go_to && !(options.flags & ENDS))
        check(input_expect_places() >= 0, "there is no memory");
    AVFormatContext *ic = NULL;
    if (input_open(&ic, 0x34706d) < 0) {
        check(!ic && !fake.io.pub.read_packet, "it did not free everything");
        check(!input.position && (input.places || (!input.window.length && !film.known)),
              "something of the file is still there");
        if (input_open(&ic, 0x34706d) < 0)
            return 0;
    }
    if (options.flags & OPEN_AGAIN) {
        int64_t made = input_requests();
        // Finding the header must not depend on how much was read before.
        for (int i = 0; i < HEAD_REQUESTS_MAX; i++)
            input_load(0, 1);
        typeof(film) before = film;
        input_close(&ic);
        check(!ic && (input.places || !film.known), "something of the file is still there");
        if (input_open(&ic, 0x34706d) < 0)
            return 0;
        check(input_requests() >= made, "it forgot some requests");
        check(input.over || !memcmp(&before, &film, sizeof film), "it found another header");
    }
    check(!fragments_present(ic) || ic->flags & AVFMT_FLAG_IGNIDX,
          "FFmpeg reads the heads of all fragments when it opens the file");
    check(input_is(ic, options.flags & NOT_MOV ? "matroska" : "mov") && !input_is(ic, "mo"),
          "this is another format");
    if (!(options.flags & NOT_MOV) && ic->nb_streams) {
        check(fragments_possible(ic) || !fragments_present(ic), "it forgot the fragments");
        SampleTable table = fragments_sample_table(ic, &fake.streams[0].pub);
        bool here = options.jump & SAMPLES_HERE;
        // An empty list makes FFmpeg mark only the first sample, whatever else there is.
        bool marked = options.jump & (HAS_KEYS | ONLY_KEYS) && !(options.jump & EMPTY_LIST);
        marked |= !(options.jump & HAS_SAMPLES);
        check(table == (here ? marked ? SAMPLES_MARKED : SAMPLES_UNMARKED : SAMPLES_ELSEWHERE),
              "it says something else about the samples");
    }
    StreamFacts facts[MAX_STREAMS];
    for (int i = 0; i < MAX_STREAMS; i++)
        facts[i] = (StreamFacts){
            .start = options.flags & NO_TIMES ? AV_NOPTS_VALUE : 0,
            .duration = options.flags & LAST_TIMES ? INT64_MAX : 48000,
            .end_us = AV_NOPTS_VALUE,
        };
    // The parts that only other files of the module use.
    input_reset(ic);
    input_can_read(options.jump);
    check(ic->io_open(ic, NULL, "other.mp4", 0, NULL) < 0, "it opens another file");

    if (options.flags & READS_HEADS && !(options.flags & NOT_MOV) && ic->nb_streams)
        read_heads(ic);

    if (options.go_to && options.flags & ENDS && !(options.flags & NOT_MOV) && ic->nb_streams) {
        look_at_end(ic);
        return 0;
    }
    if (options.go_to && !(options.flags & NOT_MOV) && ic->nb_streams) {
        go_to_fragment(ic);
        read_fragments(ic);
        return 0;
    }
    input_start_extra();
    if (fragments_present(ic))
        fragments_read_end(ic, facts);
    return 0;
}
