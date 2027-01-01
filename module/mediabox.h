// What the parts of the module share, and the three functions that it imports.
#ifndef MEDIABOX_H
#define MEDIABOX_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include <libavcodec/avcodec.h>
#include <libavformat/avformat.h>
#include <libavutil/mastering_display_metadata.h>

#define MEDIABOX_IMPORT(name) __attribute__((import_module("mediabox"), import_name(name)))

// Gives the number of bytes read, 0 at the end of the file, or -1 if the run is over.
MEDIABOX_IMPORT("read") int32_t mediabox_read(int64_t offset, void *buffer, int32_t length);
// Gives 0, or -1 if the run is over.
MEDIABOX_IMPORT("record") int32_t mediabox_record(int32_t kind, const void *data, int32_t length);
MEDIABOX_IMPORT("warn") void mediabox_warn(int32_t level, const void *text, int32_t length);

enum {
    READ_MAX = 256 << 10, // the most bytes that one request may ask for
    RECORD_MAX = 64 << 10,
    PEEK_MAX = 4096,
    MAX_STREAMS = 256,
    MAX_PARAMETERS = 32,
    MAX_CHAPTERS = 4096,
    MAX_TAGS = 4096,
    MAX_CODEC_HEADER = 256 << 10,
    MAX_CODEC_HEADERS = 2 << 20, // all together
};

// The value of a parameter that the caller did not set.
#define NOT_SET INT64_MIN

// What a job is asked for beside the facts.
enum Flag {
    FLAG_TAGS = 1,
    FLAG_CODEC_HEADERS = 2,
};

enum RecordKind {
    RECORD_FILE = 1,
    RECORD_STREAM = 2,
    RECORD_CHAPTER = 3,
    RECORD_FILE_TAGS = 4,
    RECORD_STREAM_TAGS = 5,
    RECORD_CHAPTER_TAGS = 6,
    RECORD_TIME_BASE = 7,
    RECORD_PACKETS = 8,
    RECORD_CODEC_HEADER = 9,
    RECORD_KEY_FRAMES_FROM = 10,
    RECORD_KEY_FRAMES = 11,
};

// What is known about a stream beside FFmpeg's AVStream. The times are in ticks of the stream,
// except end_us, which is absolute and in microseconds. AV_NOPTS_VALUE is unknown.
typedef struct StreamFacts {
    int64_t start, duration;
    int64_t end_us;
    bool key_frame;
    bool wants_picture; // some facts can be only in its first picture
    bool undecodable;
    bool hdr10_plus;
    int decodes;
    AVCodecContext *decoder;
    AVMasteringDisplayMetadata mastering;
    AVContentLightMetadata light;
} StreamFacts;

// --- run.c ---

int probe_run(uint64_t extension, int flags);
int packets_run(uint64_t extension);
// The film that is wanted is the number of a stream, or NOT_SET for the best one.
int keys_run(uint64_t extension, int64_t wanted);

// --- packets.c ---

// Hands over the packets that were read and are not with the host yet, if there are any.
int packets_send(void);

// --- keys.c ---

// Does the same for key frames.
int keys_send(void);

// --- log.c ---

void log_start(void);
// Reports a warning of our own. The text has to be a constant.
void log_warning(const char *text);
// Reports that reading on for more facts ended because of a packet's size. FFmpeg says "not enough
// memory" for one that is too large, and also for one that is negative.
void log_read_error(int err);

// --- io.c ---

void input_start(int64_t size, int64_t read_bytes, int64_t requests);
// Opens the file. Packets were not read yet. The extension is the one that run() gets. Of an MP4
// file in fragments, FFmpeg has then only read the first ones. After an error, the result is NULL
// and the file can be opened again, as after input_close().
int input_open(AVFormatContext **result, uint64_t extension);
// Closes it, so that it can be opened again. What was read still counts for the limits.
void input_close(AVFormatContext **ic);
// Whether FFmpeg reads the file as this format.
bool input_is(const AVFormatContext *ic, const char *name);
// From here on, reads are large, and they fail before one of them would end the run.
void input_start_extra(void);
// Makes FFmpeg read on after a read has failed or the end was reached.
void input_reset(AVFormatContext *ic);
// Makes FFmpeg jump over what it does not need again. When it opens an MP4 file whose film and
// sound are far apart, it decides to read through up to 8 MiB instead.
void input_expect_jumps(AVFormatContext *ic);
// Whether every read worked, or every one since input_start_extra().
bool input_complete(void);
int64_t input_size(void);
// Whether extra reading can go through that many bytes.
bool input_can_read(int64_t bytes);
// Reads exactly these bytes, at most READ_MAX, and keeps them for input_peek() until the next call.
// NULL if they cannot be read.
const uint8_t *input_load(int64_t offset, int length);
// Gives these bytes, at most PEEK_MAX, until the next call. NULL if they cannot be read.
const uint8_t *input_peek(int64_t offset, int length);
// How many requests there were.
int64_t input_requests(void);

// --- picture.c ---

// Whether the stream is a film, and not a cover or a thumbnail.
bool stream_is_moving(const AVStream *st);
// Reads from the start until each film has a size, a key frame and the facts of its first picture.
int pictures_read(AVFormatContext *ic, StreamFacts *facts, bool *read_to_end);

// --- ending.c ---

// Finds the ends of the streams of a Matroska file, by reading on from its last indexed key frame.
int ending_read(AVFormatContext *ic, StreamFacts *facts);

// --- fragments.c ---

// Looks for the boxes of an MP4 file. True if the file has fragments, or if it can have some
// because its header takes too many requests to find or could not be read to its end.
bool fragments_detect(void);
// Forgets what was found, for a file that is opened again.
void fragments_forget(void);
// True if the file has fragments, after FFmpeg has opened it.
bool fragments_present(const AVFormatContext *ic);
// False only if nothing that FFmpeg or fragments_detect() has read of an MP4 file is about
// fragments. Then its header has all samples.
bool fragments_possible(const AVFormatContext *ic);

typedef enum SampleTable {
    SAMPLES_ELSEWHERE, // in another file, which FFmpeg does not open
    SAMPLES_UNMARKED,  // the header does not say which of its samples are key frames
    SAMPLES_MARKED,    // it does, or it has none and only the fragments have some
} SampleTable;
// Says what the header of an MP4 file knows about the samples of a track.
SampleTable fragments_sample_table(const AVFormatContext *ic, const AVStream *st);
// Lets FFmpeg read the heads of all fragments that it has not read, without their data. All streams
// have to be discarded. Returns false if one is damaged or not completely in the file, and also the
// error of FFmpeg. Afterwards, FFmpeg only knows the samples that it has read and ignores an index
// of the fragments. It has to seek before it gives the next packet.
bool fragments_read_heads(AVFormatContext *ic, const AVStream *st, AVPacket *packet, int *err);

typedef enum FragmentSource {
    FRAGMENTS_UNKNOWN, // the limits ended the search, or a fragment does not say its time
    FRAGMENTS_NONE,    // the file has none after all
    FRAGMENTS_INDEX,   // the index at the end of the file led to them
    FRAGMENTS_TAIL,    // found by reading back from the end
} FragmentSource;
// Finds the end of each track and stores it in end_us. The result says what led to it.
FragmentSource fragments_read_end(const AVFormatContext *ic, StreamFacts *facts);

// --- json.c ---

// Builds one record. A key is NULL inside of an array. Unknown values are left out by the caller,
// except for json_name(), which leaves out what is not a technical name.
void json_begin(void);
void json_open(const char *key, char bracket);
void json_close(char bracket);
void json_int(const char *key, int64_t value);
void json_bool(const char *key, bool value);
void json_ratio(const char *key, AVRational value);
void json_name(const char *key, const char *value);
// Adds any text, at most max bytes of it as UTF-8. Returns false if it had to be changed.
bool json_text(const char *value, size_t max);
size_t json_length(void);
// Closes the record and hands it over.
int json_send(enum RecordKind kind);
// Gives the RECORD_MAX bytes in which records are built, for one that is not JSON. There must be no
// record in them that was begun and not sent.
uint8_t *json_buffer(void);

#endif
