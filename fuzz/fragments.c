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
    uint8_t flags;
    uint8_t hole_bits;   // the file has a hole of 2^n zeros, 0 is none
    uint16_t hole_at;    // where it starts
    uint32_t jump;       // where FFmpeg reads, from the start and the end
    uint16_t answer_max; // the most bytes in an answer, 0 is no limit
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
};

enum {
    REQUESTS_MAX = 200,
    READ_BLOCKS = 128, // more would mostly search through the hole, which takes long
    READ_BLOCK = 16 << 10,
    STREAMS_MAX = MAX_STREAMS + 4,
    SAMPLES = 9, // of the first track, in the fragments that FFmpeg has read
};

static Options options;
static struct {
    const uint8_t *content;
    int64_t length; // of the content, without the hole
    int64_t hole;
    int64_t requests, bytes; // that are left, as the host counts them
    int answers;
} file;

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

int32_t mediabox_read(int64_t offset, void *buffer, int32_t length) {
    check(offset >= 0 && offset < file_size() && length > 0 && length <= READ_MAX &&
              length <= file_size() - offset,
          "this is not in the file");
    uint8_t *start = buffer;
    const Range *range = start >= input.loaded.bytes ? &input.loaded : &input.window;
    const uint8_t *end = range->bytes + READ_MAX;
    check(start >= range->bytes && start <= end && end - start >= length,
          "the answer can be larger than its buffer");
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
    AVInputFormat format;
    MOVContext mov;
    FFIOContext io;
    uint8_t buffer[READ_NORMAL];
    AVStream streams[STREAMS_MAX], *list[STREAMS_MAX];
    AVCodecParameters parameters[STREAMS_MAX];
    MOVStreamContext samples; // of all streams
    bool failed;              // once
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

void *av_malloc(size_t size) {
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
    check(*(void **)pointer == fake.buffer, "it frees another buffer");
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
    fake.format.name = options.flags & NOT_MOV ? "matroska,webm" : "mov,mp4,m4a,3gp,3g2,mj2";
    fake.mov.trex_count = options.flags & HAS_DEFAULTS ? 1 : 0;
    fake.samples.pb = options.jump & SAMPLES_HERE ? ic->pb : NULL;
    fake.samples.sample_count = options.jump & HAS_SAMPLES ? 9 : 0;
    fake.samples.keyframe_count = options.jump & HAS_KEYS ? 1 : 0;
    fake.samples.keyframe_absent = options.jump & EMPTY_LIST ? 1 : 0;
    ic->iformat = &fake.format;
    ic->priv_data = &fake.mov;
    ic->streams = fake.list;
    ic->nb_streams = options.streams == UINT8_MAX ? STREAMS_MAX : options.streams;
    for (unsigned i = 0; i < ic->nb_streams; i++) {
        AVStream *st = fake.list[i] = &fake.streams[i];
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
    check(st == &fake.streams[0], "this is another stream");
    return SAMPLES;
}

// --- the job, as far as probe.c does it with a fragmented file, and the part of keys.c ---

// FFmpeg has read on to the end, or to a damaged head. The jump says how, and where the last
// fragment starts.
static void end_of_heads(AVFormatContext *ic) {
    bool all_given = options.jump & 1, found_data = options.jump & 2;
    bool goes_behind = options.jump & 4, no_error = options.jump & 8;
    int64_t last = options.jump >> 4;
    fake.io.pub.buffer_size = 9 << 20;
    input_expect_jumps(ic);
    check(fake.io.pub.buffer_size == sizeof fake.buffer, "FFmpeg reads more than it has to");

    fake.samples.current_sample = all_given ? SAMPLES : SAMPLES - 1;
    fake.mov.found_mdat = found_data;
    fake.mov.next_root_atom = file_size() + goes_behind;
    fake.mov.frag_index.complete = 1;
    fake.mov.fragment.moof_offset = last;
    bool all_read =
        fragments_heads_read(ic, &fake.streams[0], no_error ? AVERROR_EOF : AVERROR_INVALIDDATA);
    check(!fake.mov.next_root_atom && !fake.mov.frag_index.complete,
          "FFmpeg can still go to a wrong place");
    bool at_end = no_error || (found_data && goes_behind);
    if (!at_end || all_given) {
        check(all_read == at_end, "it is wrong about the end");
        return;
    }
    uint8_t size[4] = {0};
    if (last <= file_size() - 4)
        copy_file(size, last, 4);
    // A size of 1 stands for a longer one behind it.
    check(!all_read || AV_RB32(size) < 2 || last + AV_RB32(size) <= file_size(),
          "the file ends inside the last head");
}

static void clear(void) {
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
    AVFormatContext *ic = NULL;
    if (input_open(&ic, 0x34706d) < 0) {
        check(!ic && !fake.io.pub.read_packet, "it did not free everything");
        check(!input.position && !input.window.length && !film.track_count && !film.fragmented,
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
        check(!ic && !film.track_count && !film.fragmented, "something of the file is still there");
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
        SampleTable table = fragments_sample_table(ic, &fake.streams[0]);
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
        end_of_heads(ic);

    input_start_extra();
    if (fragments_present(ic))
        fragments_read_end(ic, facts);
    return 0;
}
