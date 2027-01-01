// The one file that the host offers, as FFmpeg's input. All reads go through one window, so that
// looking at the boxes of a file and opening it need no more requests than opening it. There is a
// second range. A search through the file uses it, because its reads in between would replace the
// window. Reading on for long keeps the window before the current one there, because the pictures
// and the sound of a fragment are in two places, and FFmpeg goes from one to the other.
#include <string.h>

#include <libavformat/avio_internal.h>
#include <libavutil/dict.h>
#include <libavutil/mem.h>

#include "mediabox.h"

enum { READ_NORMAL = 64 << 10 };

typedef struct Range {
    int64_t start;
    int length;
    uint8_t bytes[READ_MAX];
} Range;

static struct {
    int64_t size, position;
    int64_t left_bytes, left_requests;
    int64_t requests; // that were made
    bool over;        // the host has ended the run
    bool extra;       // stop before a limit would end the run
    bool complete;    // no extra read has failed
    bool much;        // read on for long
    int normal;       // how much a normal read asks for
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
    ic->pb->buffer_size = io->orig_buffer_size = READ_NORMAL;
    io->short_seek_threshold = READ_NORMAL / 2;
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

// Gives how many bytes of the range there are from an offset on.
static int bytes_at(const Range *range, int64_t offset) {
    int64_t skip = offset - range->start;
    return skip >= 0 && skip < range->length ? range->length - (int)skip : 0;
}

// Storage can be slow to answer, so who reads on without a jump gets more and more at once. That is
// not more than the limit allows if a normal read is within it.
static int normal_length(int64_t offset) {
    bool goes_on = input.window.length && offset == input.window.start + input.window.length;
    int longer = FFMIN(2 * input.normal, READ_MAX);
    if (input.much && input.left_bytes >= READ_MAX)
        return READ_MAX;
    return goes_on && longer <= input.left_bytes ? longer : READ_NORMAL;
}

// Moves the window to an offset, with at least so many bytes if the file has them, and perhaps with
// as many as are wanted. Gives the bytes in it, 0 at the end of the file, or an error.
static int fill_window(int64_t offset, int least, int wanted) {
    input.normal = normal_length(offset);
    int length = FFMAX(input.extra ? READ_MAX : input.normal, FFMIN(wanted, READ_MAX));
    if (input.much && input.window.length) {
        input.loaded.start = input.window.start;
        input.loaded.length = input.window.length;
        memcpy(input.loaded.bytes, input.window.bytes, input.window.length);
    }
    input.window.length = 0;
    // What the other range has is not read again.
    if (input.much && input.loaded.length && input.loaded.start >= offset + least)
        length = (int)FFMIN(length, input.loaded.start - offset);
    int read = request(offset, input.window.bytes, length);
    if (read > 0) {
        input.window.start = offset;
        input.window.length = read;
    }
    return read;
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
    if (bytes_at(&input.loaded, offset) >= length)
        return input.loaded.bytes + (offset - input.loaded.start);
    if (bytes_at(&input.window, offset) < length && fill_window(offset, length, length) < length)
        return NULL;
    return input.window.bytes + (offset - input.window.start);
}

static int read_packet(void *opaque, uint8_t *buffer, int length) {
    (void)opaque;
    const Range *from = &input.window;
    int ready = bytes_at(from, input.position);
    if (!ready && input.much) {
        from = &input.loaded;
        ready = bytes_at(from, input.position);
    }
    if (!ready) {
        from = &input.window;
        ready = fill_window(input.position, 1, length);
        if (ready <= 0)
            return ready ? ready : AVERROR_EOF;
    }
    length = FFMIN(length, ready);
    memcpy(buffer, from->bytes + (input.position - from->start), length);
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
    input.window.length = 0;
    input.loaded.length = 0;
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
