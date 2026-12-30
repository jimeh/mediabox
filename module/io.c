// The one file that the host offers, as FFmpeg's input. All reads go through one window, so that
// looking at the boxes of a file and opening it need no more requests than opening it.
#include <string.h>

#include <libavutil/dict.h>
#include <libavutil/mem.h>

#include "mediabox.h"

enum { READ_NORMAL = 64 << 10 };

static struct {
    int64_t size, position;
    int64_t left_bytes, left_requests;
    bool over;     // the host has ended the run
    bool extra;    // stop before a limit would end the run
    bool complete; // no extra read has failed
    int64_t window_start;
    int window_length;
    uint8_t window[READ_MAX];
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
    input.left_requests--;
    int read = mediabox_read(offset, buffer, length);
    if (read < 0 || read > length) {
        input.over = true;
        return AVERROR_EXIT;
    }
    input.left_bytes -= read;
    return read;
}

// Moves the window to an offset. Gives the bytes in it, 0 at the end of the file, or an error.
static int fill_window(int64_t offset, int length) {
    int least = input.extra ? READ_MAX : READ_NORMAL;
    input.window_length = 0;
    int read = request(offset, input.window, FFMAX(least, FFMIN(length, READ_MAX)));
    if (read > 0) {
        input.window_start = offset;
        input.window_length = read;
    }
    return read;
}

static int window_bytes_at(int64_t offset) {
    int64_t skip = offset - input.window_start;
    return skip >= 0 && skip < input.window_length ? input.window_length - (int)skip : 0;
}

bool input_read(int64_t offset, uint8_t *buffer, int length) {
    int got = 0;
    while (got < length) {
        int read = request(offset + got, buffer + got, length - got);
        if (read <= 0)
            return false;
        got += read;
    }
    return true;
}

const uint8_t *input_peek(int64_t offset, int length) {
    if (offset < 0 || length > PEEK_MAX || offset > input.size - length)
        return NULL;
    if (window_bytes_at(offset) < length && fill_window(offset, length) < length)
        return NULL;
    return input.window + (offset - input.window_start);
}

static int read_packet(void *opaque, uint8_t *buffer, int length) {
    (void)opaque;
    int ready = window_bytes_at(input.position);
    if (!ready) {
        ready = fill_window(input.position, length);
        if (ready <= 0)
            return ready ? ready : AVERROR_EOF;
    }
    length = FFMIN(length, ready);
    memcpy(buffer, input.window + (input.position - input.window_start), length);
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

int input_open(AVFormatContext **result, uint64_t extension) {
    // FFmpeg looks at the extension where the content does not say enough.
    char name[2 + sizeof extension + 1] = "f.";
    memcpy(name + 2, &extension, sizeof extension);

    AVFormatContext *ic = avformat_alloc_context();
    uint8_t *buffer = av_malloc(READ_NORMAL);
    if (!ic || !buffer)
        return AVERROR(ENOMEM);
    ic->pb = avio_alloc_context(buffer, READ_NORMAL, 0, NULL, read_packet, NULL, seek);
    if (!ic->pb)
        return AVERROR(ENOMEM);
    ic->io_open = refuse_open;
    // Otherwise FFmpeg reads the header of every fragment before it gives the first packet.
    if (fragments_detect())
        ic->flags |= AVFMT_FLAG_IGNIDX;

    AVDictionary *options = NULL;
    int err = av_dict_set_int(&options, "scan_all_pmts", 1, 0);
    if (err >= 0)
        err = avformat_open_input(&ic, name, NULL, &options);
    av_dict_free(&options);
    *result = ic;
    return err;
}
