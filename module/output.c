// The muxer for MP4, whose result goes to the host. A header and the fragments that belong to it
// are made in different runs, so each of them has only its own part of the file. That needs a look
// into the muxer, which otherwise writes the header in front of the first fragment.
#include <libavformat/movenc.h>
#include <libavutil/mem.h>

#include "mediabox.h"

// The muxer writes a box and then goes back to write its size in front, and the result cannot be
// read or changed any more. So the largest head of a fragment has to fit into the buffer: each
// packet has 16 bytes in it, and each track less than 128.
enum { BUFFER = FRAGMENT_PACKETS * 16 + MAX_STREAMS * 128 + 1024 };

static int write_media(void *opaque, const uint8_t *bytes, int length) {
    (void)opaque;
    for (int sent = 0; sent < length; sent += RECORD_MAX)
        if (mediabox_record(RECORD_MEDIA, bytes + sent, FFMIN(length - sent, RECORD_MAX)) < 0)
            return AVERROR_EXIT;
    return length;
}

int output_open(AVFormatContext **oc) {
    int err = avformat_alloc_output_context2(oc, NULL, "mp4", NULL);
    if (err < 0)
        return err;
    uint8_t *buffer = av_malloc(BUFFER);
    if (!buffer)
        return AVERROR(ENOMEM);
    (*oc)->pb = avio_alloc_context(buffer, BUFFER, 1, NULL, NULL, write_media, NULL);
    if (!(*oc)->pb)
        return AVERROR(ENOMEM);
    // The same input gives the same bytes, without the version of FFmpeg or a random number.
    (*oc)->flags |= AVFMT_FLAG_BITEXACT;
    // Only what is complete goes to the host, and output_header() and output_fragment() know when.
    (*oc)->flush_packets = 0;
    // Each part keeps the times of the whole film.
    (*oc)->avoid_negative_ts = AVFMT_AVOID_NEG_TS_DISABLED;
    return 0;
}

static int begin(AVFormatContext *oc, AVDictionary **options) {
    int err = av_dict_set(options, "strict", "experimental", 0);
    // A part can lack a track, and the others have to keep their numbers.
    if (err >= 0)
        err = av_dict_set(options, "use_stream_ids_as_track_ids", "1", 0);
    if (err >= 0)
        err = avformat_write_header(oc, options);
    av_dict_free(options);
    return err;
}

int output_begin_header(AVFormatContext *oc) {
    int64_t size = 0;
    for (unsigned i = 0; i < oc->nb_streams; i++)
        size += oc->streams[i]->codecpar->extradata_size;
    if (size > BUFFER / 2) // all else is smaller than the other half
        return AVERROR(ENOTSUP);
    AVDictionary *options = NULL;
    int err =
        av_dict_set(&options, "movflags", "frag_custom+empty_moov+delay_moov+default_base_moof", 0);
    return err < 0 ? err : begin(oc, &options);
}

void output_set_lead(AVStream *out, int64_t lead) {
    MOVTrack *track = out->priv_data;
    track->start_dts = -lead;
    track->start_cts = 0;
}

int output_header(AVFormatContext *oc) {
    const MOVMuxContext *mov = oc->priv_data;
    int err = av_write_frame(oc, NULL); // the first time, this only writes the header
    // The muxer does not return that it cannot describe a track. Then the host gets nothing of the
    // header, because that stops in the middle.
    if (err >= 0 && !mov->moov_written)
        err = AVERROR_INVALIDDATA;
    if (err < 0)
        return err;
    avio_flush(oc->pb);
    return oc->pb->error;
}

int output_begin_fragments(AVFormatContext *oc, int64_t number) {
    AVDictionary *options = NULL;
    // The time of a fragment is that of its first packet, as if there were others before it.
    int err = av_dict_set(&options, "movflags",
                          "frag_custom+empty_moov+delay_moov+default_base_moof+frag_discont+"
                          "skip_trailer",
                          0);
    if (err >= 0)
        err = av_dict_set(&options, "use_editlist", "0", 0);
    if (err >= 0)
        err = av_dict_set_int(&options, "fragment_index", av_clip64(number, 1, INT32_MAX), 0);
    if (err >= 0)
        err = begin(oc, &options);
    if (err < 0)
        return err;
    // Otherwise the muxer writes a header first. For that it needs a packet of each track of AC-3,
    // E-AC-3 and AAC, and a part can have none.
    MOVMuxContext *mov = oc->priv_data;
    mov->moov_written = 1;
    for (int i = 0; i < mov->nb_tracks; i++)
        mov->tracks[i].track_id = mov->tracks[i].st->id; // as the header does it
    return 0;
}

int output_fragment(AVFormatContext *oc) {
    MOVMuxContext *mov = oc->priv_data;
    // The muxer keeps the data of each track here, and does not say if there was no memory for it.
    for (int i = 0; i < mov->nb_tracks; i++)
        if (mov->tracks[i].mdat_buf && mov->tracks[i].mdat_buf->error < 0)
            return mov->tracks[i].mdat_buf->error;
    int err = av_write_frame(oc, NULL);
    // Otherwise the next fragment of a track starts where this one ended, also after a gap.
    for (int i = 0; i < mov->nb_tracks; i++)
        mov->tracks[i].frag_discont = 1;
    avio_flush(oc->pb);
    return err < 0 ? err : oc->pb->error;
}
