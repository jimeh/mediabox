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

// The host refuses times that are further from the start of the file, in microseconds.
#define MOMENT_MAX (INT64_MAX / 1000 / 2)

// Later than any time in a file, but not where FFmpeg keeps its own marks.
#define LATE (INT64_MAX / 4)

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
    RECORD_PART = 12,
    RECORD_MEDIA = 13,
    RECORD_PART_END = 14,
    RECORD_CODECS = 15,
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
// The numbers of these two are described in segment.c.
int header_run(uint64_t extension, const int64_t *numbers);
int segment_run(uint64_t extension, const int64_t *numbers);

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
// Whether FFmpeg has said that the file ends too early. It only does so for Matroska.
bool log_ended_early(void);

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
// Before the file is opened: it will be read from several places at once. Gives a negative error.
int input_expect_places(void);
// From here on, each read is as large as it can be, because the file is read on for long. Only
// after input_expect_places().
void input_expect_much(void);

// --- film.c ---

// Gives the film with this number, or the best one for NOT_SET. NULL if there is none.
AVStream *film_choose(AVFormatContext *ic, int64_t wanted);
// Gives the start of the file in microseconds, which the times of the host count from.
int64_t film_origin(const AVFormatContext *ic);
// Whether that list has the times at which key frames are shown, and not those of decoding.
bool film_keys_shown(const AVFormatContext *ic);
// Gives the time of a key frame as the list of key frames has it, which is that of the index of the
// format.
int64_t film_key_time(const AVFormatContext *ic, const AVPacket *packet);
// Makes FFmpeg forget its index, so that afterwards it only has what is read from here on.
void film_empty_index(AVStream *st);

// --- picture.c ---

// Whether the stream is a film, and not a cover or a thumbnail.
bool stream_is_moving(const AVStream *st);
// Reads from the start until each film has a size, a key frame and the facts of its first picture.
int pictures_read(AVFormatContext *ic, StreamFacts *facts, bool *read_to_end);
// Finds the facts of a film that only this key frame has. Without any, nothing changes.
int picture_read(AVStream *st, StreamFacts *facts, const AVPacket *packet);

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

// Gives the place of the fragment whose data has this position, or -1 if FFmpeg has read none
// there.
int64_t fragments_place(const AVFormatContext *ic, int64_t position);
typedef enum FragmentJump {
    JUMP_DONE,
    JUMP_NOT_NEEDED,   // FFmpeg has read this fragment when it opened the file
    JUMP_NOWHERE,      // there is no fragment
    JUMP_WITHOUT_TIME, // its times follow from all fragments before it
} FragmentJump;
// Makes FFmpeg go on with the fragment at this place. Then the next packet comes from there, and
// FFmpeg forgets the samples that it knows.
FragmentJump fragments_go_to(AVFormatContext *ic, int64_t place);
// Gives the time for a seek in an MP4 file that ends at the sample which is decoded at this time.
int64_t fragments_seek_time(const AVStream *st, int64_t decoded);
// Whether FFmpeg knows its next places. While it reads a box, it has samples without a place.
bool fragments_places_known(const AVFormatContext *ic);
// Gives where the next sample of a stream is that FFmpeg will read, or -1 if it knows none or the
// stream is discarded.
int64_t fragments_next_sample(const AVFormatContext *ic, unsigned stream);
// Gives where FFmpeg goes on behind the samples that it knows, or -1.
int64_t fragments_next_head(const AVFormatContext *ic);
// Whether FFmpeg knows a next sample in the file, of a stream that is not discarded, after one was
// behind the end of the file.
bool fragments_go_on(const AVFormatContext *ic);
// Whether an MP4 file that was read to its end, with fragments or without, ends before the last
// sample of a stream that is not discarded, or in the head of a fragment.
bool fragments_end_early(const AVFormatContext *ic);

typedef enum FragmentSource {
    FRAGMENTS_UNKNOWN, // the limits ended the search, or a fragment does not say its time
    FRAGMENTS_NONE,    // the file has none after all
    FRAGMENTS_INDEX,   // the index at the end of the file led to them
    FRAGMENTS_TAIL,    // found by reading back from the end
} FragmentSource;
// Finds the end of each track and stores it in end_us. The result says what led to it.
FragmentSource fragments_read_end(const AVFormatContext *ic, StreamFacts *facts);

// --- edits.c ---

// What the edit list of a track does, in units of the stream.
typedef struct Edits {
    bool hides;   // some packets are only there for the decoder, and have AV_PKT_FLAG_DISCARD
    bool unclear; // it has several parts that do not simply follow each other
    // The first time of a packet that is not hidden and of the next such packet, and the first of a
    // hidden one that is behind all others. INT64_MAX if there is none.
    int64_t shown_from, shown_next, shown_to;
    // When the first packet that is not hidden is decoded.
    int64_t decoded_from;
    // How many packets are hidden in front of that, in the order of decoding, and how many in front
    // of shown_from, in the order of showing. More than EDITS_HIDDEN_MAX are counted as one more.
    int decoded_before, shown_before;
} Edits;
// The times of these packets, sorted.
enum { EDITS_HIDDEN_MAX = 5000 };
typedef struct HiddenTimes {
    int64_t decoded[EDITS_HIDDEN_MAX], shown[EDITS_HIDDEN_MAX];
} HiddenTimes;
// Gives how many of the sorted times are before this one.
int edits_count_before(const int64_t *times, int count, int64_t time);
// Without an edit list that FFmpeg has applied to all packets, nothing is hidden or unclear.
// The times can be NULL if nobody needs them.
Edits edits_read(const AVFormatContext *ic, AVStream *st, HiddenTimes *times);

// --- seek.c ---

// A key frame of the list that the host gets from keys_run() and gives back. It can be wrong, or
// belong to another file.
typedef struct KeyPlace {
    int64_t time;     // in units of the film, or NOT_SET if there is none
    int64_t position; // negative if it is not known
    int64_t fragment; // of an MP4 file, negative if it is in none
} KeyPlace;

// Goes to a key frame of the film, or further back, so that the packets of all tracks come from
// there. Begin is an earlier one, for files in which the sound of a picture can be stored before
// it. If that is not set, the packets go on where they are. Gives 1 if it has moved, 0 if that is
// not needed, or an error. This can open the file again, and then the streams have the same numbers
// and are discarded as before.
int seek_to(AVFormatContext **ic, uint64_t extension, int film, KeyPlace begin, KeyPlace from);
// Opens the file, for a job that reads it from several places, and finds its streams.
int seek_open(AVFormatContext **ic, uint64_t extension);
// Goes back to the start of the file by opening it again, in the same way.
int seek_start(AVFormatContext **ic, uint64_t extension);

// --- sets.c ---

// Copies the parameter sets of HEVC from a picture into the header of the film, if that has none.
int sets_complete(AVCodecParameters *par, const AVPacket *picture);
// Whether each part of the film needs the note of an old x264 that is only in its first picture.
bool sets_need_note(const AVCodecParameters *par);
// Gives a copy of that note, or NULL if the picture has none.
int sets_find_note(const AVCodecParameters *par, const AVPacket *picture, AVPacket **note);
int sets_add_note(AVPacket *picture, const AVPacket *note);

// --- codecs.c ---

enum { CODEC_NAME_MAX = 64 };
// The names of a codec that a playlist for HLS and browsers want. An empty one is not known.
typedef struct CodecNames {
    char codec[CODEC_NAME_MAX];
    char supplemental[CODEC_NAME_MAX]; // what a player with Dolby Vision can play instead
} CodecNames;
// Names the codec of a track of the muxer, as the header describes it.
CodecNames codecs_name(const AVCodecParameters *par);

// --- output.c ---

enum { FRAGMENT_PACKETS = 1 << 15 }; // that output_fragment() can write at once

// Makes a muxer for MP4 whose result goes to the host. Its tracks have to be added before
// output_begin_header() or output_begin_fragments().
int output_open(AVFormatContext **oc);
// Begins the header that fits all segments, without fragments.
int output_begin_header(AVFormatContext *oc);
// Adds an edit list for a track whose times are written later than they are, by this much in its
// own units. The header is the same then for a track that has packets and for one without.
void output_set_lead(AVStream *out, int64_t lead);
// Writes the header, after the packets that describe the tracks.
int output_header(AVFormatContext *oc);
// Begins with fragments alone. The first one has this number.
int output_begin_fragments(AVFormatContext *oc, int64_t number);
// Writes what the muxer holds as a fragment.
int output_fragment(AVFormatContext *oc);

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
