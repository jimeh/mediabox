// Repairs what a decoder needs to know about a film, and what is only in its first picture.
#include <string.h>

#include <libavutil/mem.h>

#include "mediabox.h"

// The units of a picture, each of which has its length in front of it.
typedef struct Units {
    const uint8_t *next, *end;
    int length_size;
} Units;

static Units units_of(const AVPacket *picture, int length_size) {
    return (Units){picture->data, picture->data + picture->size, length_size};
}

static const uint8_t *next_unit(Units *units, int *size) {
    if (units->end - units->next <= units->length_size)
        return NULL;
    uint32_t length = 0;
    for (int i = 0; i < units->length_size; i++)
        length = length << 8 | *units->next++;
    if (length < 1 || (int64_t)length > units->end - units->next)
        return NULL;
    const uint8_t *unit = units->next;
    units->next += length;
    *size = (int)length;
    return unit;
}

// --- HEVC ---

enum {
    HVCC_HEAD = 23,
    HVCC_LENGTH_SIZE = 21, // where these are in it
    HVCC_ARRAYS = 22,
    HVCC_ARRAY_HEAD = 5,
    ARRAYS_MAX = 64,
    UNIT_VPS = 32,
    UNIT_PPS = 34, // between them is the SPS
};

// Matroska may have the parameter sets only in the pictures, and then says in the header that there
// are none. A player of MP4 expects them in the header, and shows nothing without them.
int sets_complete(AVCodecParameters *par, const AVPacket *picture) {
    const uint8_t *old = par->extradata;
    if (par->codec_id != AV_CODEC_ID_HEVC || par->extradata_size < HVCC_HEAD || old[0] != 1 ||
        old[HVCC_ARRAYS])
        return 0;
    size_t most = HVCC_HEAD + (size_t)picture->size + ARRAYS_MAX * HVCC_ARRAY_HEAD;
    uint8_t *header = av_mallocz(most + AV_INPUT_BUFFER_PADDING_SIZE);
    if (!header)
        return AVERROR(ENOMEM);
    memcpy(header, old, HVCC_HEAD);

    Units units = units_of(picture, (old[HVCC_LENGTH_SIZE] & 3) + 1);
    uint8_t *to = header + HVCC_HEAD;
    const uint8_t *unit = NULL;
    int size = 0;
    while (header[HVCC_ARRAYS] < ARRAYS_MAX && (unit = next_unit(&units, &size)) != NULL) {
        int type = unit[0] >> 1 & 63;
        if (type < UNIT_VPS || type > UNIT_PPS || size > UINT16_MAX)
            continue;
        to[0] = 0x80 | type; // all sets of this kind are here
        to[2] = 1;           // in a list of its own
        to[3] = (uint8_t)(size >> 8);
        to[4] = (uint8_t)size;
        memcpy(to + HVCC_ARRAY_HEAD, unit, size);
        to += HVCC_ARRAY_HEAD + size;
        header[HVCC_ARRAYS]++;
    }
    if (!header[HVCC_ARRAYS])
        log_warning("The film has no parameter sets, so it may not be decoded");
    av_freep((void *)&par->extradata);
    par->extradata = header;
    par->extradata_size = (int)(to - header);
    return 0;
}

// --- H.264 ---

enum {
    AVCC_HEAD = 5,
    AVCC_LENGTH_SIZE = 4,
    UNIT_MESSAGE = 6,
    MESSAGE_OF_USER = 5,
    MESSAGE_ID_SIZE = 16,
};

// Whether a unit is the message in which x264 names its version.
static bool is_x264_note(const uint8_t *unit, int size) {
    if (size < 3 || (unit[0] & 31) != UNIT_MESSAGE || unit[1] != MESSAGE_OF_USER)
        return false;
    int at = 2;
    while (at < size && unit[at] == 255) // the size of the message
        at++;
    at += 1 + MESSAGE_ID_SIZE;
    return at + 4 <= size && !memcmp(unit + at, "x264", 4);
}

// Up to version 150, x264 made faulty 4:4:4 video. FFmpeg corrects that if it knows the version,
// which is only in the first picture of the film. A segment that starts later has to get a copy, or
// all of its pictures are damaged for a player that begins there.
bool sets_need_note(const AVCodecParameters *par) {
    return par->codec_id == AV_CODEC_ID_H264 &&
           (par->profile & 0xff) == AV_PROFILE_H264_HIGH_444_PREDICTIVE &&
           par->extradata_size >= AVCC_HEAD && par->extradata[0] == 1;
}

int sets_find_note(const AVCodecParameters *par, const AVPacket *picture, AVPacket **note) {
    *note = NULL;
    Units units = units_of(picture, (par->extradata[AVCC_LENGTH_SIZE] & 3) + 1);
    const uint8_t *unit = NULL;
    int size = 0;
    while ((unit = next_unit(&units, &size)) != NULL) {
        if (!is_x264_note(unit, size))
            continue;
        int whole = units.length_size + size;
        *note = av_packet_alloc();
        if (!*note || av_new_packet(*note, whole) < 0)
            return AVERROR(ENOMEM);
        memcpy((*note)->data, unit - units.length_size, whole);
        break;
    }
    return 0;
}

int sets_add_note(AVPacket *picture, const AVPacket *note) {
    int size = picture->size;
    int err = av_grow_packet(picture, note->size);
    if (err < 0)
        return err;
    memmove(picture->data + note->size, picture->data, size);
    memcpy(picture->data, note->data, note->size);
    return 0;
}
