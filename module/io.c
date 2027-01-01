// The one file that the host offers, as FFmpeg's input. All reads go through one window, so that
// looking at the boxes of a file and opening it need no more requests than opening it. There is a
// second range. A search through the file uses it, because its reads in between would replace the
// window.
//
// A segment is read from several places at once: in a fragment, the pictures and each sound are far
// apart, and FFmpeg goes from one to the other. So there are more ranges, and one is only given up
// when FFmpeg does not go on there in any track.
#include <string.h>

#include <libavformat/avio_internal.h>
#include <libavutil/dict.h>
#include <libavutil/mem.h>

#include "mediabox.h"

enum {
    READ_NORMAL = 64 << 10,
    READERS_MIN = 16,
    READERS_MAX = 68, // for 32 tracks and the head behind them. With more, some is read again
    AHEAD = 8 << 10,  // what FFmpeg reads ahead in a segment of MP4
};

typedef struct Range {
    int64_t start;
    int length;
    uint8_t bytes[READ_MAX];
} Range;

// What was read from one place.
typedef struct Reader {
    int64_t first; // where that began, so that no other place reads it again
    int64_t start;
    int length;
    int asked;    // the length of the last request
    int64_t used; // the last time
    uint8_t *bytes;
} Reader;

static struct {
    int64_t size, position;
    int64_t left_bytes, left_requests;
    int64_t requests; // that were made
    bool over;        // the host has ended the run
    bool extra;       // stop before a limit would end the run
    bool complete;    // no extra read has failed
    bool much;        // read on for long
    int normal;       // how much a normal read asks for
    bool places;      // it is a segment or its header, and uses the readers
    Reader readers[READERS_MAX];
    int reader_count;
    int64_t uses;
    const AVFormatContext *jumps; // FFmpeg knows where it goes on in this file
    Range window, loaded;
} input;

void input_start(int64_t size, int64_t read_bytes, int64_t requests) {
    input.size = size;
    input.left_bytes = read_bytes;
    input.left_requests = requests;
    input.complete = true;
}

void input_start_extra(void) {
    input.extra = true;
    input.complete = true;
}

void input_reset(AVFormatContext *ic) {
    ic->pb->error = 0;
    ic->pb->eof_reached = 0;
}

void input_expect_jumps(AVFormatContext *ic) {
    FFIOContext *io = ffiocontext(ic->pb);
    // The buffer itself stays as large as it is, with what is in it.
    ic->pb->buffer_size = io->orig_buffer_size = input.places ? AHEAD : READ_NORMAL;
    io->short_seek_threshold = input.places ? 0 : READ_NORMAL / 2;
    input.jumps = ic;
}

static bool add_reader(void) {
    uint8_t *bytes = av_malloc(READ_MAX);
    if (bytes)
        input.readers[input.reader_count++].bytes = bytes;
    return bytes;
}

int input_expect_places(void) {
    input.places = true;
    return add_reader() ? 0 : AVERROR(ENOMEM);
}

void input_expect_much(void) {
    input.much = true;
}

bool input_complete(void) {
    return input.complete && !input.over;
}

int64_t input_size(void) {
    return input.size;
}

bool input_can_read(int64_t bytes) {
    return bytes <= input.left_bytes && bytes / READ_MAX + 2 <= input.left_requests;
}

// Gives the bytes read, 0 at the end of the file, or an error.
static int request(int64_t offset, uint8_t *buffer, int length) {
    if (offset < 0 || offset >= input.size)
        return 0;
    length = (int)FFMIN(length, input.size - offset);
    if (input.extra) {
        length = (int)FFMIN(length, input.left_bytes);
        if (length < 1 || input.left_requests < 1)
            input.complete = false;
    }
    if (input.over || (input.extra && !input.complete))
        return AVERROR_EXIT;
    // The request can end the run, or take long.
    if (packets_send() < 0 || keys_send() < 0) {
        input.over = true;
        return AVERROR_EXIT;
    }
    input.left_requests--;
    input.requests++;
    int read = mediabox_read(offset, buffer, length);
    if (read < 0 || read > length) {
        input.over = true;
        return AVERROR_EXIT;
    }
    input.left_bytes -= read;
    return read;
}

// Gives how many bytes of a range there are from an offset on.
static int bytes_from(int64_t start, int length, int64_t offset) {
    int64_t skip = offset - start;
    return skip >= 0 && skip < length ? length - (int)skip : 0;
}

static int bytes_at(const Range *range, int64_t offset) {
    return bytes_from(range->start, range->length, offset);
}

// Storage can be slow to answer, so who reads on without a jump gets more and more at once. That is
// not more than the limit allows if a normal read is within it.
static int normal_length(int64_t offset) {
    bool goes_on = input.window.length && offset == input.window.start + input.window.length;
    int longer = FFMIN(2 * input.normal, READ_MAX);
    return goes_on && longer <= input.left_bytes ? longer : READ_NORMAL;
}

// Moves the window to an offset, perhaps with as many bytes as are wanted. Gives the bytes in it, 0
// at the end of the file, or an error.
static int fill_window(int64_t offset, int wanted) {
    input.normal = normal_length(offset);
    int length = FFMAX(input.extra ? READ_MAX : input.normal, FFMIN(wanted, READ_MAX));
    input.window.length = 0;
    int read = request(offset, input.window.bytes, length);
    if (read > 0) {
        input.window.start = offset;
        input.window.length = read;
    }
    return read;
}

// --- several places ---

// Gives the one with the most bytes from an offset on, or else one that ends there.
static Reader *reader_at(int64_t offset) {
    Reader *best = NULL;
    int most = -1;
    for (int i = 0; i < input.reader_count; i++) {
        Reader *reader = &input.readers[i];
        int length = bytes_from(reader->start, reader->length, offset);
        if (length > most &&
            (length || (reader->length && offset == reader->start + reader->length))) {
            best = reader;
            most = length;
        }
    }
    return best;
}

// Marks what has the bytes at an offset, and what goes on behind it.
static void mark_needed(bool *needed, int64_t offset) {
    for (int i = 0; i < 2 && offset >= 0; i++) {
        const Reader *reader = reader_at(offset);
        if (!reader)
            return;
        needed[reader - input.readers] = true;
        offset = reader->start + reader->length;
    }
}

// Gives the one that was not used for the longest time of those without what FFmpeg needs next, or
// one more if they all have some of it. As long as nobody knows what it needs, that is everything
// that was not passed.
static Reader *free_reader(void) {
    bool needed[READERS_MAX] = {false};
    bool known = input.jumps && fragments_places_known(input.jumps);
    if (known) {
        mark_needed(needed, fragments_next_head(input.jumps));
        for (unsigned i = 0; i < input.jumps->nb_streams; i++)
            mark_needed(needed, fragments_next_sample(input.jumps, i));
    }
    int oldest = 0;
    for (int i = 1; i < input.reader_count; i++) {
        bool older = input.readers[i].used < input.readers[oldest].used;
        if (needed[i] < needed[oldest] || (needed[i] == needed[oldest] && older))
            oldest = i;
    }
    bool keep = known ? needed[oldest] : input.readers[oldest].used > 0;
    bool more = input.reader_count < READERS_MIN || (keep && input.reader_count < READERS_MAX);
    // Without the memory for one more, some is read again.
    return &input.readers[more && add_reader() ? input.reader_count - 1 : oldest];
}

// Gives where the next bytes behind an offset begin that were read already. The first of them may
// no longer be there, but whoever reads up to them seldom needs those.
static int64_t next_read(int64_t offset) {
    int64_t next = INT64_MAX;
    for (int i = 0; i < input.reader_count; i++) {
        const Reader *reader = &input.readers[i];
        if (reader->length && reader->first > offset)
            next = FFMIN(next, reader->first);
        else if (reader->length && reader->start > offset)
            next = FFMIN(next, reader->start);
    }
    return next;
}

// How much to ask for. Storage can be slow to answer, so who reads on gets more and more at once.
static int next_length(const Reader *before) {
    int longer = before ? FFMIN(2 * before->asked, READ_MAX) : READ_NORMAL;
    if (input.much)
        longer = READ_MAX;
    return longer <= input.left_bytes ? longer : READ_NORMAL;
}

// Reads at an offset, where this reader ends if it is not NULL. Gives the one with the bytes, or
// NULL after an error.
static Reader *read_on(const Reader *before, int64_t offset, int *err) {
    // Who reads on is past the one in front of this, so that is given up first. Otherwise a long
    // table would replace all others.
    for (int i = 0; before && i < input.reader_count; i++)
        if (input.readers[i].start + input.readers[i].length == before->start)
            input.readers[i].used = 0;
    int length = (int)FFMIN(next_length(before), next_read(offset) - offset);
    int64_t first = before ? before->first : offset;
    Reader *reader = free_reader(); // which can be the same one
    reader->length = 0;
    *err = request(offset, reader->bytes, length);
    if (*err < 0)
        return NULL;
    reader->first = first;
    reader->start = offset;
    reader->length = *err;
    reader->asked = length;
    // What was read before may begin where this ends. Then it all belongs together.
    for (int i = 0; i < input.reader_count; i++)
        if (input.readers[i].length && input.readers[i].first == offset + *err)
            input.readers[i].first = first;
    return reader;
}

// Gives the bytes at an offset and how many there are, or NULL at the end of the file or after an
// error.
static const uint8_t *read_place(int64_t offset, int *ready) {
    input.uses++;
    Reader *reader = reader_at(offset);
    *ready = reader ? bytes_from(reader->start, reader->length, offset) : 0;
    if (!*ready)
        reader = read_on(reader, offset, ready);
    if (!reader || *ready <= 0)
        return NULL;
    reader->used = input.uses;
    return reader->bytes + (offset - reader->start);
}

// Looks at a few bytes, which can be in more than one of them.
static const uint8_t *peek_places(int64_t offset, int length) {
    static uint8_t joined[PEEK_MAX];
    for (int done = 0, ready; done < length; done += ready) {
        const uint8_t *bytes = read_place(offset + done, &ready);
        if (!bytes)
            return NULL;
        ready = FFMIN(ready, length - done);
        memcpy(joined + done, bytes, ready);
    }
    return joined;
}

const uint8_t *input_load(int64_t offset, int length) {
    Range *loaded = &input.loaded;
    loaded->start = offset;
    loaded->length = 0;
    while (loaded->length < length) {
        int read = request(offset + loaded->length, loaded->bytes + loaded->length,
                           length - loaded->length);
        if (read <= 0)
            return NULL;
        loaded->length += read;
    }
    return loaded->bytes;
}

int64_t input_requests(void) {
    return input.requests;
}

const uint8_t *input_peek(int64_t offset, int length) {
    if (offset < 0 || length > PEEK_MAX || offset > input.size - length)
        return NULL;
    if (input.places)
        return peek_places(offset, length);
    if (bytes_at(&input.loaded, offset) >= length)
        return input.loaded.bytes + (offset - input.loaded.start);
    if (bytes_at(&input.window, offset) < length && fill_window(offset, length) < length)
        return NULL;
    return input.window.bytes + (offset - input.window.start);
}

static int read_packet(void *opaque, uint8_t *buffer, int length) {
    (void)opaque;
    const uint8_t *from;
    int ready;
    if (input.places) {
        from = read_place(input.position, &ready);
    } else {
        ready = bytes_at(&input.window, input.position);
        if (!ready)
            ready = fill_window(input.position, length);
        from = ready > 0 ? input.window.bytes + (input.position - input.window.start) : NULL;
    }
    if (ready <= 0)
        return ready ? ready : AVERROR_EOF;
    length = FFMIN(length, ready);
    memcpy(buffer, from, length);
    input.position += length;
    return length;
}

static int64_t seek(void *opaque, int64_t offset, int whence) {
    (void)opaque;
    if (whence & AVSEEK_SIZE)
        return input.size;
    switch (whence & ~AVSEEK_FORCE) {
    case SEEK_SET:
        break;
    case SEEK_CUR:
        offset = av_sat_add64(input.position, offset);
        break;
    case SEEK_END:
        offset = av_sat_add64(input.size, offset);
        break;
    default:
        return AVERROR(EINVAL);
    }
    if (offset < 0)
        return AVERROR(EINVAL);
    input.position = offset;
    return offset;
}

// Some containers name other files. There are none.
static int refuse_open(AVFormatContext *ic, AVIOContext **pb, const char *url, int flags,
                       AVDictionary **options) {
    (void)ic, (void)pb, (void)url, (void)flags, (void)options;
    return AVERROR(EPERM);
}

bool input_is(const AVFormatContext *ic, const char *name) {
    const char *names = ic->iformat->name;
    size_t length = strlen(name);
    return !strncmp(names, name, length) && (!names[length] || names[length] == ',');
}

// Frees what FFmpeg leaves to us, so that the file can be opened again.
static void forget_file(AVIOContext *pb) {
    av_freep((void *)&pb->buffer);
    avio_context_free(&pb);
    input.position = 0;
    input.normal = 0;
    input.jumps = NULL;
    // A segment goes on in the same file, and can need again what was read.
    if (input.places)
        return;
    input.window.length = input.loaded.length = 0;
    fragments_forget();
}

int input_open(AVFormatContext **result, uint64_t extension) {
    // FFmpeg looks at the extension where the content does not say enough.
    char name[2 + sizeof extension + 1] = "f.";
    memcpy(name + 2, &extension, sizeof extension);

    *result = NULL;
    AVFormatContext *ic = avformat_alloc_context();
    uint8_t *buffer = av_malloc(READ_NORMAL);
    if (!ic || !buffer)
        return AVERROR(ENOMEM);
    ic->pb = avio_alloc_context(buffer, READ_NORMAL, 0, NULL, read_packet, NULL, seek);
    AVIOContext *pb = ic->pb;
    if (!pb)
        return AVERROR(ENOMEM);
    ic->io_open = refuse_open;
    // Otherwise FFmpeg reads the header of every fragment before it gives the first packet. With
    // the flag, it stops behind the first samples, and goes on there when it needs more packets.
    if (fragments_detect())
        ic->flags |= AVFMT_FLAG_IGNIDX;

    AVDictionary *options = NULL;
    int err = av_dict_set_int(&options, "scan_all_pmts", 1, 0);
    if (err >= 0)
        err = avformat_open_input(&ic, name, NULL, &options);
    av_dict_free(&options);
    if (err < 0)
        forget_file(pb); // FFmpeg has freed its context
    else
        *result = ic;
    return err;
}

void input_close(AVFormatContext **ic) {
    AVIOContext *pb = (*ic)->pb;
    avformat_close_input(ic); // which leaves ours open
    forget_file(pb);
}
