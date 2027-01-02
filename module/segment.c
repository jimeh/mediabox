// Copies a part of a film into fragmented MP4, without converting anything. Each segment is made on
// its own, from one key frame up to a later one, and fits behind the one header that is a job of
// its own. So nothing in a segment may depend on what is in front of it.
//
// A part can have only sound. Its film is read and goes the same way as if it was there, up to the
// muxer, which does not get it. So the sound has the same packets, times and fragments.
#include <string.h>

#include <libavcodec/ac3_parser.h>
#include <libavformat/internal.h>
#include <libavutil/dovi_meta.h>
#include <libavutil/intreadwrite.h>
#include <libavutil/mastering_display_metadata.h>
#include <libavutil/mem.h>

#include "mediabox.h"
#include "order.h"

// What the host gives for both jobs, and behind it what it gives for a segment. A number is NOT_SET
// if there is none.
enum {
    NUMBER_FILM,          // the number of its stream
    NUMBER_SOUND,         // one bit for each stream that is wanted
    NUMBER_NO_FILM = 5,   // 1 if the film only says where a segment begins and ends
    NUMBER_BEGIN = 6,     // where to start reading: time, position and fragment, as in the list
    NUMBER_FROM_TIME = 9, // of the key frame at the start, as in the list
    NUMBER_FROM_POSITION,
    NUMBER_FROM_TWICE, // 1 if the list has this time more than once
    NUMBER_FROM_US,    // where the sound starts
    NUMBER_TO_TIME,    // the same for the key frame behind the segment
    NUMBER_TO_US,
    NUMBER_OF_FRAGMENT, // the first one
};

enum {
    HEADER_WAIT_US = 3000000,
    SOUND_LATE_MAX_US = 30000000, // behind the pictures of its time
    SOUND_WAIT_US = 3000000,      // the same where FFmpeg orders the packets by their times
    EARLY_MAX_US = 1000000, // how long before its picture sound can be stored, as for the host
    FRAGMENT_MAX = 8 << 20,
    DESCRIBED_BY = 8,    // a packet of E-AC-3 can have a sixth of what the header describes
    FIRST_MAX = 512,     // packets before the first picture of a film
    HIDDEN_US = 1000,    // in which hidden pictures come, if they are not too many for that
    HIDDEN_STEP_US = 4,  // at least, because browsers round to microseconds
    BEHIND_US = 1000,    // Chromium leaves out a picture that is less than that behind another
    FINE_UNIT = 1000000, // at least so many in a second if pictures are hidden
    HELD_MAX = 16, // pictures that one can be behind for decoding and in front of when it is shown
};

typedef struct Track {
    bool wanted;
    AVStream *out;    // NULL if it is not in the result
    AVRational unit;  // of its times in the result, before the muxer makes it finer
    int64_t lead;     // how much later its times are written, in units of the stream
    int packets;      // for the header: that say what the track is
    int64_t position; // for a segment: of the last packet, and whether that was taken
    bool taken;
    bool past;         // it has a packet behind the end
    AVPacket *waiting; // until the time of the next one is known
    int64_t length;    // of the packet before that one
} Track;

typedef struct Part {
    AVFormatContext *ic, *oc;
    int film;
    bool no_film;   // it is not in the result
    int64_t origin; // the start of the file in microseconds
    bool matroska;
    Edits edits; // of the film
    HiddenTimes hidden;
    // How long all pictures take that are hidden at its start, and how far the first other one is
    // behind them.
    int64_t hidden_us, behind_us;
    Track tracks[MAX_STREAMS];
    int track_count;
} Part;

// --- records ---

// The film comes first, because the caller may not know which one it is. That is so too if the
// result does not have it.
static int send_tracks(const Part *part) {
    if (!part->oc->nb_streams)
        return AVERROR(ENOTSUP); // only sound is wanted, and there is none
    uint8_t record[4 * (MAX_STREAMS + 1)];
    int length = 4;
    AV_WL32(record, part->film);
    for (int i = 0; i < part->track_count; i++) {
        if (!part->tracks[i].out || i == part->film)
            continue;
        AV_WL32(record + length, i);
        length += 4;
    }
    return mediabox_record(RECORD_PART, record, length) < 0 ? AVERROR_EXIT : 0;
}

static void add_codecs(const Track *track, int index) {
    CodecNames names = codecs_name(track->out->codecpar);
    json_open(NULL, '{');
    json_int("index", index);
    json_name("codec", names.codec);
    json_name("supplemental", names.supplemental);
    json_close('}');
}

// Sends the names of the codecs, in the order of send_tracks().
static int send_codecs(const Part *part) {
    json_begin();
    json_open("tracks", '[');
    if (!part->no_film)
        add_codecs(&part->tracks[part->film], part->film);
    for (int i = 0; i < part->track_count; i++)
        if (part->tracks[i].out && i != part->film)
            add_codecs(&part->tracks[i], i);
    json_close(']');
    return json_send(RECORD_CODECS);
}

// The start is that of the film in the result, as the times of the list of key frames count it.
static int send_end(const Part *part, int64_t refused, bool cut) {
    const Track *film = &part->tracks[part->film];
    AVRational unit = part->ic->streams[part->film]->time_base;
    // If the list has the times at which pictures are shown, the lead is only the wait before that.
    int64_t start = film_keys_shown(part->ic) ? 0 : -av_rescale_q(film->lead, unit, AV_TIME_BASE_Q);
    uint8_t record[20];
    AV_WL64(record, refused);
    AV_WL32(record + 8, cut);
    AV_WL64(record + 12, (uint64_t)start);
    return mediabox_record(RECORD_PART_END, record, sizeof record) < 0 ? AVERROR_EXIT : 0;
}

// --- tracks ---

static bool is_ac3(const AVCodecParameters *par) {
    return par->codec_id == AV_CODEC_ID_AC3 || par->codec_id == AV_CODEC_ID_EAC3;
}

static bool can_store(const Part *part, const AVStream *st) {
    const AVCodecParameters *par = st->codecpar;
    // Matroska rounds its times to milliseconds, and packets of TrueHD are closer than that. The
    // muxer refuses packets with the same time.
    if (par->codec_id == AV_CODEC_ID_TRUEHD)
        return false;
    return avformat_query_codec(part->oc->oformat, par->codec_id, FF_COMPLIANCE_EXPERIMENTAL) > 0;
}

static bool is_wanted(const Part *part, const int64_t *numbers, int index) {
    if (index == part->film)
        return true;
    const AVCodecParameters *par = part->ic->streams[index]->codecpar;
    return (uint64_t)numbers[NUMBER_SOUND + index / 64] >> index % 64 & 1 &&
           par->codec_type == AVMEDIA_TYPE_AUDIO && par->ch_layout.nb_channels > 0 &&
           par->sample_rate > 0;
}

// Finds room for the pictures that are hidden at the start of the film, which is in front of the
// second other picture. The first one moves, because the hidden ones take its time. If it is the
// only one, it has to stay in front of those that are hidden at the end.
static bool make_room(Part *part) {
    const Edits *edits = &part->edits;
    AVRational unit = part->ic->streams[part->film]->time_base;
    int64_t count = FFMAX(edits->decoded_before, edits->shown_before);
    bool alone = edits->shown_next == INT64_MAX;
    int64_t end = alone ? edits->shown_to : edits->shown_next, room = INT64_MAX;
    if (end != INT64_MAX)
        room = av_rescale_q(av_sat_sub64(end, edits->shown_from), unit, AV_TIME_BASE_Q);
    if (alone && end != INT64_MAX)
        room = av_sat_sub64(room, HIDDEN_US);
    if (alone && room <= 0)
        return false;
    part->behind_us = FFMIN(BEHIND_US, room / 3);
    part->hidden_us = FFMAX(FFMIN(HIDDEN_US, room / 3), count * HIDDEN_STEP_US);
    return !count || (count <= EDITS_HIDDEN_MAX && part->hidden_us + part->behind_us < room);
}

// Whether each packet of a track has one time at which it is shown. An edit list with several parts
// can show some packets twice, or jump back in the file. And a film needs a picture that is shown,
// and room for what is hidden in front of it.
static bool has_clear_times(Part *part, int index) {
    AVStream *st = part->ic->streams[index];
    if (index != part->film)
        return !edits_read(part->ic, st, NULL).unclear;
    Edits edits = part->edits = edits_read(part->ic, st, &part->hidden);
    bool shows = !edits.hides || edits.shown_from != INT64_MAX;
    return !edits.unclear && shows && make_room(part);
}

// Gives the unit in which the times of a track are written. It is finer if a film has hidden
// pictures, because these come close together, and each needs a time of its own.
static AVRational unit_of(const Part *part, int index) {
    AVRational unit = part->ic->streams[index]->time_base;
    if (index != part->film || !part->edits.hides)
        return unit;
    if (unit.den < FINE_UNIT)
        unit.den *= (FINE_UNIT + unit.den - 1) / unit.den;
    return unit;
}

// Whether a track that is wanted gets into the result.
static bool is_written(const Part *part, int index) {
    return index != part->film || !part->no_film;
}

static int choose_tracks(Part *part, const int64_t *numbers) {
    for (int i = 0; i < part->track_count; i++) {
        AVStream *st = part->ic->streams[i];
        st->discard = AVDISCARD_ALL;
        if (!is_wanted(part, numbers, i))
            continue;
        if (is_written(part, i) && !can_store(part, st)) {
            if (i == part->film)
                return AVERROR(ENOTSUP);
            log_warning("A sound track cannot be stored in MP4, so it is left out");
            continue;
        }
        if (!has_clear_times(part, i)) {
            if (i == part->film)
                return AVERROR(ENOTSUP);
            log_warning("A sound track has an edit list with several parts, so it is left out");
            continue;
        }
        st->discard = AVDISCARD_DEFAULT;
        part->tracks[i].wanted = true;
        part->tracks[i].position = -1;
        part->tracks[i].unit = unit_of(part, i);
    }
    for (unsigned i = part->track_count; i < part->ic->nb_streams; i++)
        part->ic->streams[i]->discard = AVDISCARD_ALL;
    return 0;
}

// Gives the profile of Dolby Vision, or -1 if the film has none.
static int dolby_profile(const AVCodecParameters *par) {
    const AVPacketSideData *data = av_packet_side_data_get(
        par->coded_side_data, par->nb_coded_side_data, AV_PKT_DATA_DOVI_CONF);
    return data ? ((const AVDOVIDecoderConfigurationRecord *)(const void *)data->data)->dv_profile
                : -1;
}

// Chooses how the header describes a film of HEVC, so that players find its parameter sets there.
static void describe_hevc(AVCodecParameters *par) {
    int dolby = dolby_profile(par);
    // A player without Dolby Vision shows profile 5 in wrong colours, so its name must differ.
    par->codec_tag = dolby == 5 ? MKTAG('d', 'v', 'h', '1') : MKTAG('h', 'v', 'c', '1');
    // Browsers do not play profile 7, which has a second layer, and refuse the whole film if the
    // header names it. Without that, they play the first layer, which is HDR10.
    if (dolby == 7) {
        av_packet_side_data_remove(par->coded_side_data, &par->nb_coded_side_data,
                                   AV_PKT_DATA_DOVI_CONF);
        av_packet_side_data_remove(par->coded_side_data, &par->nb_coded_side_data,
                                   AV_PKT_DATA_HEVC_CONF);
    }
}

static int add_track(Part *part, int index) {
    AVStream *in = part->ic->streams[index];
    AVStream *out = avformat_new_stream(part->oc, NULL);
    if (!out)
        return AVERROR(ENOMEM);
    int err = avcodec_parameters_copy(out->codecpar, in->codecpar);
    if (err < 0)
        return err;
    out->id = index + 1;
    out->codecpar->codec_tag = 0;
    if (out->codecpar->codec_id == AV_CODEC_ID_HEVC)
        describe_hevc(out->codecpar);
    out->time_base = part->tracks[index].unit;
    out->avg_frame_rate = in->avg_frame_rate;
    out->sample_aspect_ratio = av_guess_sample_aspect_ratio(part->ic, in, NULL);
    out->codecpar->sample_aspect_ratio = out->sample_aspect_ratio;
    part->tracks[index].out = out;
    return 0;
}

// --- times ---

// How long a picture of Matroska waits to be shown, in units of the film. Its times are rounded, so
// there is one more.
static int64_t picture_delay(const AVStream *film) {
    AVRational rate = film->r_frame_rate;
    if (film->codecpar->video_delay <= 0 || rate.num <= 0 || rate.den <= 0)
        return 0;
    return av_rescale_q_rnd(film->codecpar->video_delay, av_inv_q(rate), film->time_base,
                            AV_ROUND_UP) +
           1;
}

// Gives when the packet of a sound in MP4 is decoded that begins closest to the start of the file.
// is_early() leaves out what is in front of it.
static int64_t first_sound(AVStream *st, int64_t start) {
    int count = avformat_index_get_entries_count(st);
    int64_t first = avformat_index_get_entry(st, 0)->timestamp;
    for (int i = 1; i < count; i++) {
        int64_t next = avformat_index_get_entry(st, i)->timestamp;
        if (av_sat_sub64(next, start) >= av_sat_sub64(start, first))
            break;
        first = next;
    }
    return first;
}

// Gives when the first packet of a track is decoded, as far as opening the file says it. That is
// often before the start of the film: pictures wait to be shown, and the first sound can begin
// earlier.
static int64_t first_time(const Part *part, int index) {
    AVStream *st = part->ic->streams[index];
    if (input_is(part->ic, "mov")) {
        const AVIndexEntry *first = avformat_index_get_entry(st, 0);
        if (!first)
            return AV_NOPTS_VALUE;
        if (index != part->film)
            return first_sound(st, av_rescale_q(part->origin, AV_TIME_BASE_Q, st->time_base));
        if (!part->edits.decoded_before)
            return first->timestamp;
        // All that is hidden in front of it is decoded within this time.
        return av_sat_sub64(
            part->edits.decoded_from,
            av_rescale_q_rnd(part->hidden_us, AV_TIME_BASE_Q, st->time_base, AV_ROUND_UP));
    }
    if (!part->matroska)
        return ffstream(st)->first_dts;
    int64_t start = av_rescale_q(part->origin, AV_TIME_BASE_Q, st->time_base);
    if (index == part->film)
        return av_sat_sub64(start, picture_delay(st));
    AVRational sample = {1, st->codecpar->sample_rate};
    return av_sat_sub64(
        start, av_rescale_q_rnd(st->codecpar->initial_padding, sample, st->time_base, AV_ROUND_UP));
}

// A fragment cannot start before 0. So the times of such a track are written later than they are,
// in all segments by the same time, and the header says so. Both jobs open the file in the same
// way, so they find the same.
static void find_leads(Part *part) {
    for (int i = 0; i < part->track_count; i++) {
        if (!part->tracks[i].wanted)
            continue;
        AVRational unit = part->ic->streams[i]->time_base;
        int64_t start = av_rescale_q(part->origin, AV_TIME_BASE_Q, unit);
        int64_t first = first_time(part, i);
        int64_t lead = first == AV_NOPTS_VALUE ? 0 : av_sat_sub64(start, first);
        // More than that is no delay of a decoder.
        int64_t most = av_rescale_q(60, (AVRational){1, 1}, unit);
        part->tracks[i].lead = av_clip64(lead, 0, most);
    }
}

// Gives the unit of the muxer. For a film that it does not get, every time is before 0 in the unit
// of the track if it would be in that of the muxer.
static AVRational muxer_unit(const Track *track) {
    return track->out ? track->out->time_base : track->unit;
}

// Gives the lead of a track in the unit of the muxer.
static int64_t lead_of(const Part *part, const Track *track) {
    const AVStream *in = part->ic->streams[track - part->tracks];
    return av_rescale_q(track->lead, in->time_base, muxer_unit(track));
}

// --- both jobs ---

static int open_part(Part *part, uint64_t extension, const int64_t *numbers) {
    int err = input_expect_places();
    if (err >= 0)
        err = seek_open(&part->ic, extension);
    if (err < 0)
        return err;
    const AVStream *film = film_choose(part->ic, numbers[NUMBER_FILM]);
    if (!film)
        return AVERROR_STREAM_NOT_FOUND;
    part->film = film->index;
    part->no_film = numbers[NUMBER_NO_FILM] == 1;
    part->origin = film_origin(part->ic);
    part->matroska = input_is(part->ic, "matroska");
    part->track_count = (int)FFMIN(part->ic->nb_streams, MAX_STREAMS);
    err = output_open(&part->oc);
    if (err >= 0)
        err = choose_tracks(part, numbers);
    if (err >= 0)
        find_leads(part);
    return err;
}

// Gives the track of a packet, or NULL if nobody wants it. A damaged file can get more streams
// while it is read.
static Track *track_of(Part *part, const AVPacket *packet) {
    Track *track =
        packet->stream_index < part->track_count ? &part->tracks[packet->stream_index] : NULL;
    return track && track->wanted ? track : NULL;
}

// The content of an encrypted file is only readable with what the muxer does not copy.
static bool is_encrypted(const AVPacket *packet) {
    return av_packet_side_data_get(packet->side_data, packet->side_data_elems,
                                   AV_PKT_DATA_ENCRYPTION_INFO) != NULL;
}

// Gives a packet the unit of the muxer.
static void rescale_packet(const Part *part, const Track *track, AVPacket *packet) {
    const AVStream *in = part->ic->streams[track - part->tracks];
    int64_t start = packet->dts, end = av_sat_add64(start, packet->duration);
    av_packet_rescale_ts(packet, in->time_base, muxer_unit(track));
    // A length that is rounded alone would not end where the next packet starts.
    if (start != AV_NOPTS_VALUE && packet->duration > 0)
        packet->duration =
            av_sat_sub64(av_rescale_q(end, in->time_base, muxer_unit(track)), packet->dts);
}

// --- the header ---

// Whether a packet describes its track. A file can begin in the middle of a group of pictures, and
// a program stream in the middle of a packet of AC-3, of which the muxer drops what has no header.
static bool describes(const Part *part, const AVPacket *packet) {
    const AVCodecParameters *par = part->ic->streams[packet->stream_index]->codecpar;
    uint8_t id = 0;
    uint16_t size = 0;
    if (packet->stream_index == part->film)
        return packet->flags & AV_PKT_FLAG_KEY;
    return !is_ac3(par) || av_ac3_parse_header(packet->data, packet->size, &id, &size) >= 0;
}

// Gives how many packets are needed to describe a track. Of the film it is the first key frame,
// because some facts are only there.
static int packets_needed(const Part *part, int index) {
    const AVCodecParameters *par = part->ic->streams[index]->codecpar;
    if (is_ac3(par))
        return DESCRIBED_BY;
    bool needs_one =
        index == part->film || (par->codec_id == AV_CODEC_ID_AAC && !par->extradata_size);
    return needs_one ? 1 : 0;
}

// Whether each track has this many packets, or as many as it needs if that is less.
static bool all_have(const Part *part, int packets) {
    for (int i = 0; i < part->track_count; i++)
        if (part->tracks[i].wanted &&
            part->tracks[i].packets < FFMIN(packets, packets_needed(part, i)))
            return false;
    return true;
}

typedef struct Kept {
    AVPacket *list[MAX_STREAMS * DESCRIBED_BY];
    int count;
} Kept;

// Reads on until each track can be described. A track can start late or have no packet at all, and
// looking for it must not end the run.
static int read_describing(Part *part, Kept *kept) {
    int err = 0;
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    input_start_extra();
    while (!all_have(part, DESCRIBED_BY) && (err = av_read_frame(part->ic, packet)) >= 0) {
        int index = packet->stream_index;
        Track *track = track_of(part, packet);
        const AVStream *st = part->ic->streams[index];
        int64_t us = packet->pts == AV_NOPTS_VALUE
                         ? 0
                         : av_sat_sub64(av_rescale_q(packet->pts, st->time_base, AV_TIME_BASE_Q),
                                        part->origin);
        if (track && is_encrypted(packet)) {
            av_packet_free(&packet);
            return AVERROR(ENOTSUP);
        }
        if (track && track->packets < packets_needed(part, index) && describes(part, packet)) {
            AVPacket *copy = av_packet_clone(packet);
            if (!copy)
                return AVERROR(ENOMEM);
            kept->list[kept->count++] = copy;
            track->packets++;
        }
        av_packet_unref(packet);
        // A track that is described by several packets can have only a few.
        if (us >= HEADER_WAIT_US && all_have(part, 1))
            break;
    }
    av_packet_free(&packet);
    return err == AVERROR(ENOMEM) ? err : 0;
}

static int add_fact(AVCodecParameters *par, enum AVPacketSideDataType type, const void *fact,
                    size_t size) {
    if (av_packet_side_data_get(par->coded_side_data, par->nb_coded_side_data, type))
        return 0; // the file has it in its header
    AVPacketSideData *added =
        av_packet_side_data_new(&par->coded_side_data, &par->nb_coded_side_data, type, size, 0);
    if (!added)
        return AVERROR(ENOMEM);
    memcpy(added->data, fact, size);
    return 0;
}

// Adds the film with what only its first key frame says. A player looks for that in the header, for
// example to choose how it shows HDR.
static int add_film(Part *part, const AVPacket *key) {
    AVStream *in = part->ic->streams[part->film];
    StreamFacts facts = {0};
    int err = key ? picture_read(in, &facts, key) : 0;
    if (err >= 0)
        err = add_track(part, part->film);
    if (err < 0 || !key)
        return err;
    AVCodecParameters *par = part->tracks[part->film].out->codecpar;
    err = sets_complete(par, key);
    if (err >= 0 && facts.mastering.has_primaries && facts.mastering.has_luminance)
        err = add_fact(par, AV_PKT_DATA_MASTERING_DISPLAY_METADATA, &facts.mastering,
                       sizeof facts.mastering);
    if (err >= 0 && (facts.light.MaxCLL || facts.light.MaxFALL))
        err = add_fact(par, AV_PKT_DATA_CONTENT_LIGHT_LEVEL, &facts.light, sizeof facts.light);
    return err;
}

static const AVPacket *first_of(const Kept *kept, int index) {
    for (int i = 0; i < kept->count; i++)
        if (kept->list[i]->stream_index == index)
            return kept->list[i];
    return NULL;
}

static int add_described(Part *part, const Kept *kept) {
    int err = 0;
    for (int i = 0; i < part->track_count && err >= 0; i++) {
        Track *track = &part->tracks[i];
        if (!track->wanted)
            continue;
        if (i == part->film) {
            err = is_written(part, i) ? add_film(part, first_of(kept, i)) : 0;
        } else if (track->packets || !packets_needed(part, i)) {
            err = add_track(part, i);
        } else {
            log_warning("A sound track has no packet that was read, so it is left out");
            track->wanted = false;
        }
    }
    return err;
}

static struct {
    Part part;
    Kept kept;
} header;

int header_run(uint64_t extension, const int64_t *numbers) {
    Part *part = &header.part;
    Kept *kept = &header.kept;
    int err = open_part(part, extension, numbers);
    if (err >= 0)
        err = read_describing(part, kept);
    if (err >= 0)
        err = add_described(part, kept);
    if (err >= 0)
        err = send_tracks(part);
    if (err >= 0)
        err = send_codecs(part);
    if (err >= 0)
        err = output_begin_header(part->oc);
    for (int i = 0; i < part->track_count && err >= 0; i++)
        if (part->tracks[i].out)
            output_set_lead(part->tracks[i].out, lead_of(part, &part->tracks[i]));
    for (int i = 0; i < kept->count && err >= 0; i++) {
        AVPacket *packet = kept->list[i];
        const Track *track = track_of(part, packet);
        if (!track || !track->out)
            continue;
        // Only what a packet says about its track gets into the header, and not its time. The unit
        // is that of the muxer, which can be longer than that of the file.
        packet->pts = packet->dts = i - lead_of(part, track);
        packet->duration = 1;
        packet->stream_index = track->out->index;
        err = av_write_frame(part->oc, packet);
    }
    if (err >= 0)
        err = output_header(part->oc);
    return err < 0 ? err : send_end(part, 0, false);
}

// --- which packets belong to a segment ---

typedef struct Segment {
    Part part;
    KeyPlace from;
    int64_t from_us, to_time, to_us;
    bool twice;               // the list has the time of the start more than once
    bool begun, ended;        // the film has reached the start and the end
    AVPacket *held[HELD_MAX]; // pictures that are hidden behind the end of the film
    int held_count;
    AVPacket *note;
    Order order;
    int64_t bytes; // that the muxer holds, in so many packets
    int packets;
    int64_t refused;
} Segment;

typedef enum Choice { CHOICE_TAKE, CHOICE_LEAVE, CHOICE_STOP, CHOICE_WRONG } Choice;

static int64_t shown_us(const Segment *segment, const AVPacket *packet) {
    int64_t time = packet->pts != AV_NOPTS_VALUE ? packet->pts : packet->dts;
    if (time == AV_NOPTS_VALUE)
        return NOT_SET;
    const AVStream *st = segment->part.ic->streams[packet->stream_index];
    return av_sat_sub64(av_rescale_q(time, st->time_base, AV_TIME_BASE_Q), segment->part.origin);
}

// The film goes from one key frame up to another, in the order of the file.
static Choice choose_picture(Segment *segment, const AVPacket *packet) {
    if (packet->flags & AV_PKT_FLAG_KEY) {
        int64_t time = film_key_time(segment->part.ic, packet);
        if (!segment->begun && time != AV_NOPTS_VALUE && time >= segment->from.time) {
            // A damaged file can have a wrong time in front of the right key frame, also the same
            // one. Otherwise the list does not fit to the file. The time alone is enough if it is
            // there once, because the place can be from an index that is wrong.
            bool same = time == segment->from.time;
            if ((!same || segment->twice) && packet->pos >= 0 &&
                packet->pos < segment->from.position)
                return CHOICE_LEAVE;
            if (!same)
                return CHOICE_WRONG;
            segment->begun = true;
        } else if (segment->begun && segment->to_time != NOT_SET && time >= segment->to_time) {
            segment->ended = true;
        }
    }
    return segment->begun && !segment->ended ? CHOICE_TAKE : CHOICE_LEAVE;
}

// The sound goes from the time of one key frame up to that of the other. So each packet of the file
// is in exactly one segment, but for what is_early() leaves out.
static Choice choose_sound(const Segment *segment, Track *track, const AVPacket *packet,
                           int64_t us) {
    bool take = (segment->from_us == NOT_SET || us >= segment->from_us) &&
                (segment->to_us == NOT_SET || us < segment->to_us);
    // Of several packets in one block, only the first has a time in the file. The others go where
    // it goes, because two segments would not calculate the same times for them.
    if (packet->pos >= 0 && packet->pos == track->position)
        take = track->taken;
    track->position = packet->pos;
    track->taken = take;
    track->past |= !take && segment->to_us != NOT_SET && us >= segment->to_us;
    return take ? CHOICE_TAKE : CHOICE_LEAVE;
}

static bool is_ordered(const AVFormatContext *ic) {
    return input_is(ic, "mov") && !fragments_possible(ic);
}

// Tracks can be stored far apart, and each has to reach the end. But one may have no more packets,
// so the wait for it is limited. What was read does not say how late the rest is, because that can
// change within a file. Only of MP4 with all samples in its header, FFmpeg gives the packets in the
// order of their times. The packet that tells how far the file was read can itself be early.
static bool is_complete(const Segment *segment, int64_t us) {
    if (!segment->ended)
        return false;
    bool all_past = true;
    for (int i = 0; i < segment->part.track_count; i++) {
        const Track *track = &segment->part.tracks[i];
        all_past &= !track->wanted || i == segment->part.film || track->past;
    }
    int64_t late = is_ordered(segment->part.ic) ? SOUND_WAIT_US : SOUND_LATE_MAX_US;
    return all_past || (us != NOT_SET && us >= av_sat_add64(segment->to_us, late + EARLY_MAX_US));
}

static Choice choose(Segment *segment, Track *track, const AVPacket *packet) {
    int64_t us = shown_us(segment, packet);
    Choice choice = packet->stream_index == segment->part.film
                        ? choose_picture(segment, packet)
                        : choose_sound(segment, track, packet, us);
    return choice == CHOICE_LEAVE && is_complete(segment, us) ? CHOICE_STOP : choice;
}

// --- the way of a packet ---

// Gives how much later the times of a track are in the segment than in the file.
static int64_t shift_of(const Segment *segment, const Track *track) {
    const Part *part = &segment->part;
    AVRational unit = part->ic->streams[track - part->tracks]->time_base;
    return av_sat_sub64(track->lead, av_rescale_q(part->origin, AV_TIME_BASE_Q, unit));
}

// Gives a time of the film in the unit of the muxer.
static int64_t film_time(const Segment *segment, int64_t time) {
    const Part *part = &segment->part;
    const Track *film = &part->tracks[part->film];
    return av_rescale_q(av_sat_add64(time, shift_of(segment, film)),
                        part->ic->streams[part->film]->time_base, muxer_unit(film));
}

static int64_t film_ticks(const Segment *segment, int64_t us) {
    return av_rescale_q(us, AV_TIME_BASE_Q, muxer_unit(&segment->part.tracks[segment->part.film]));
}

// Gives when a picture is decoded that the file decodes at this time. What is hidden in front of
// the first other picture takes hidden_us, in even steps, and not the time that it had, because
// some players take the times of decoding as the place in the film. The first time is exactly that
// of the lead, which is 0 in the result: browsers leave out what is decoded earlier, and a player
// can move the film by the difference.
static int64_t decoding_time(const Segment *segment, int64_t dts) {
    const Part *part = &segment->part;
    const Edits *edits = &part->edits;
    if (!edits->decoded_before || dts >= edits->decoded_from)
        return film_time(segment, dts);
    int64_t start = film_time(segment, first_time(part, part->film));
    int64_t span = av_sat_sub64(film_time(segment, edits->decoded_from), start);
    return av_sat_add64(
        start, av_rescale(edits_count_before(part->hidden.decoded, edits->decoded_before, dts),
                          span, edits->decoded_before));
}

// Gives a picture its times if the edit list hides some. Those can be needed to decode others, but
// browsers leave out what is shown before 0, and then all up to the next key frame. So the ones at
// the start are shown within the first hidden_us, in even steps, and the first picture that is not
// hidden comes behind_us later. Those at the end are shown in the last HIDDEN_US. All stay in the
// order in which a decoder gives them. Afterwards, the times are in the unit of the muxer.
static void hide(const Segment *segment, AVPacket *packet) {
    const Part *part = &segment->part;
    const Edits *edits = &part->edits;
    bool hidden = packet->flags & AV_PKT_FLAG_DISCARD;
    int64_t later = shift_of(segment, &part->tracks[part->film]);
    int64_t dts = av_sat_sub64(packet->dts, later), pts = av_sat_sub64(packet->pts, later);
    int64_t shown = film_time(segment, edits->shown_from);
    packet->dts = decoding_time(segment, dts);
    packet->duration =
        av_sat_sub64(decoding_time(segment, av_sat_add64(dts, packet->duration)), packet->dts);
    packet->pts = film_time(segment, pts);
    if (hidden && pts < edits->shown_from) {
        int64_t span = film_ticks(segment, part->hidden_us);
        packet->pts = av_sat_add64(
            shown, av_rescale(edits_count_before(part->hidden.shown, edits->shown_before, pts),
                              span, edits->shown_before));
    } else if (edits->shown_before && pts == edits->shown_from) {
        packet->pts = av_sat_add64(shown, film_ticks(segment, part->hidden_us + part->behind_us));
    } else if (hidden && pts >= edits->shown_to) {
        int64_t end = film_time(segment, edits->shown_to), span = film_ticks(segment, HIDDEN_US);
        int64_t behind = av_sat_sub64(packet->pts, end) / 1000;
        packet->pts = FFMAX(packet->dts, av_sat_sub64(end, span) + FFMIN(behind, span - 1));
    }
}

// Writes a packet whose times are those of the segment, and frees it. A film that is not in the
// result only counts here, so that the fragments of the sound end where they would with it.
static int mux(Segment *segment, AVPacket **packet) {
    const Track *track = track_of(&segment->part, *packet);
    bool edited = (*packet)->stream_index == segment->part.film && segment->part.edits.hides;
    if (track->out)
        (*packet)->stream_index = track->out->index;
    if (edited && (*packet)->pts != AV_NOPTS_VALUE && (*packet)->dts != AV_NOPTS_VALUE)
        hide(segment, *packet);
    else
        rescale_packet(&segment->part, track, *packet);
    (*packet)->flags &= ~AV_PKT_FLAG_DISCARD; // the muxer would leave it out of the lengths
    // No fragment can start there, and the muxer does not notice. Only wrong times are so far from
    // the others that the lead of the track does not help.
    int64_t time = (*packet)->dts != AV_NOPTS_VALUE ? (*packet)->dts : (*packet)->pts;
    if (time != AV_NOPTS_VALUE && time < 0) {
        segment->refused += track->out != NULL;
        av_packet_free(packet);
        return 0;
    }
    segment->bytes += (*packet)->size;
    segment->packets++;
    int err = track->out ? av_write_frame(segment->part.oc, *packet) : 0;
    av_packet_free(packet);
    if (err == AVERROR_EXIT || err == AVERROR(ENOMEM))
        return err;
    if (err < 0)
        segment->refused++;
    // The muxer keeps a fragment in memory until it is complete. So a large segment gets several.
    if (segment->bytes <= FRAGMENT_MAX && segment->packets < FRAGMENT_PACKETS)
        return 0;
    segment->bytes = segment->packets = 0;
    return output_fragment(segment->part.oc);
}

static int mux_ordered(Segment *segment, bool all) {
    int err = 0;
    while (err >= 0 &&
           (all ? !order_empty(&segment->order) : segment->order.count == ORDER_WAITING)) {
        AVPacket *next = order_next(&segment->order);
        if (next)
            err = mux(segment, &next);
    }
    return err;
}

// Whether less than half of a packet of sound is behind the start of the file, when the next one is
// decoded at this time. At the start, there is often one for the decoder, and in MP4 a whole second
// if an edit list hides some sound. Safari plays that second. And Firefox takes the packet behind
// such a one for a break, and drops all pictures from the next fragment up to a key frame.
static bool is_early(const Segment *segment, const Track *track, int64_t dts, int64_t next) {
    return track != &segment->part.tracks[segment->part.film] && dts != AV_NOPTS_VALUE &&
           next != AV_NOPTS_VALUE &&
           av_sat_sub64(track->lead, dts) > av_sat_sub64(next, track->lead);
}

// Hands the packet that waits to the muxer, when the next one of its track is decoded at this time,
// or is not known. Only inside of a fragment does the muxer take the distance to the next packet.
// The last one keeps its own length, which in a file with rounded times is up to 1 ms too long or
// too short, and a player can make a click of that. If a whole packet is missing, this is a gap of
// the file, and no length is made up. If there are no lengths, that of the packet before is used.
static int mux_waiting(Segment *segment, Track *track, int64_t next) {
    AVPacket *packet = track->waiting;
    track->waiting = NULL;
    if (!packet)
        return 0;
    int64_t usual = packet->duration > 0 ? packet->duration : track->length;
    bool known = next != AV_NOPTS_VALUE && packet->dts != AV_NOPTS_VALUE;
    int64_t length = known ? av_sat_sub64(next, packet->dts) : 0;
    if (length > 0)
        track->length = length;
    if (is_early(segment, track, packet->dts, next)) {
        av_packet_free(&packet);
        return 0;
    }
    if (length > 0 && av_sat_sub64(length, usual) < usual)
        packet->duration = length;
    else if (known && packet->duration <= 0)
        packet->duration = usual;
    return mux(segment, &packet);
}

static int mux_all_waiting(Segment *segment) {
    int err = 0;
    for (int i = 0; i < segment->part.track_count && err >= 0; i++)
        err = mux_waiting(segment, &segment->part.tracks[i], AV_NOPTS_VALUE);
    return err;
}

// Hands a packet on whose time for decoding is known.
static int mux_decoded(Segment *segment, Track *track, AVPacket *packet) {
    int err = mux_waiting(segment, track, packet->dts);
    track->waiting = packet;
    return err;
}

// Keeps a picture that is hidden behind the end of the film. It is only needed if one behind it is
// not hidden.
static void hold(Segment *segment, AVPacket *packet) {
    if (segment->held_count == HELD_MAX) {
        av_packet_free(&segment->held[0]);
        memmove((void *)segment->held, (void *)(segment->held + 1),
                sizeof segment->held - sizeof *segment->held);
        segment->held_count--;
    }
    segment->held[segment->held_count++] = packet;
}

static int mux_held(Segment *segment, Track *track) {
    int err = 0;
    for (int i = 0; i < segment->held_count && err >= 0; i++)
        err = mux_decoded(segment, track, segment->held[i]);
    segment->held_count = 0;
    return err;
}

static int take_packet(Segment *segment, Track *track, AVPacket *packet) {
    if (is_encrypted(packet))
        return AVERROR(ENOTSUP);
    bool picture = packet->stream_index == segment->part.film;
    AVPacket *copy = av_packet_clone(packet);
    if (!copy)
        return AVERROR(ENOMEM);
    // All segments have the description of the track that is in the header.
    av_packet_side_data_remove(copy->side_data, &copy->side_data_elems, AV_PKT_DATA_NEW_EXTRADATA);
    int64_t later = shift_of(segment, track);
    if (copy->pts != AV_NOPTS_VALUE)
        copy->pts = av_sat_add64(copy->pts, later);
    if (copy->dts != AV_NOPTS_VALUE)
        copy->dts = av_sat_add64(copy->dts, later);
    if (picture && segment->note) {
        int err = sets_add_note(copy, segment->note);
        av_packet_free(&segment->note);
        if (err < 0)
            return err;
    }
    if (picture && segment->part.edits.hides) {
        if (packet->flags & AV_PKT_FLAG_DISCARD && packet->pts >= segment->part.edits.shown_from) {
            hold(segment, copy);
            return 0;
        }
        int err = mux_held(segment, track);
        if (err < 0)
            return err;
    }
    if (!picture || !segment->part.matroska || copy->pts == AV_NOPTS_VALUE)
        return mux_decoded(segment, track, copy);
    order_add(&segment->order, copy);
    return mux_ordered(segment, false);
}

// Whether the file ends before it should, as far as it says where that is.
static bool ends_early(const Part *part) {
    return input_is(part->ic, "mov") ? fragments_end_early(part->ic) : log_ended_early();
}

static int read_segment(Segment *segment, bool *cut) {
    Part *part = &segment->part;
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    int err = 0;
    bool lacks = false;
    Choice choice = CHOICE_LEAVE;
    while (choice != CHOICE_STOP) {
        err = av_read_frame(part->ic, packet);
        // A file can end in the data of one track, and have more of another one in front of that.
        if (err == AVERROR_EOF && input_is(part->ic, "mov") && fragments_go_on(part->ic)) {
            lacks = true;
            continue;
        }
        if (err < 0)
            break;
        Track *track = track_of(part, packet);
        choice = track ? choose(segment, track, packet) : CHOICE_LEAVE;
        if (choice == CHOICE_TAKE)
            err = take_packet(segment, track, packet);
        else if (choice == CHOICE_WRONG)
            err = AVERROR_INVALIDDATA;
        else if (track && packet->dts != AV_NOPTS_VALUE) // the one behind the end
            err = mux_waiting(segment, track, av_sat_add64(packet->dts, shift_of(segment, track)));
        av_packet_unref(packet);
        if (err < 0)
            return err;
    }
    av_packet_free(&packet);
    if (!segment->begun)
        return AVERROR_INVALIDDATA;
    *cut = lacks ||
           (err < 0 && (err != AVERROR_EOF || (segment->to_time != NOT_SET && !segment->ended) ||
                        ends_early(part)));
    return err == AVERROR(ENOMEM) ? err : 0;
}

// --- the segment ---

// Finds what all segments but the first lack, before the file is read from somewhere else.
static int find_note(Segment *segment) {
    const Part *part = &segment->part;
    const AVCodecParameters *par = part->ic->streams[part->film]->codecpar;
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);
    int err = 0;
    bool found = false;
    for (int i = 0; i < FIRST_MAX && !found && av_read_frame(part->ic, packet) >= 0; i++) {
        found = packet->stream_index == part->film;
        if (found)
            err = sets_find_note(par, packet, &segment->note);
        av_packet_unref(packet);
    }
    av_packet_free(&packet);
    return err;
}

// Goes to where the packets of the segment begin. The first one has what comes before its key frame
// too, such as the start of the sound, so it has to begin at the start of the file.
static int go_to_start(Segment *segment, uint64_t extension, KeyPlace begin) {
    Part *part = &segment->part;
    input_expect_much();
    if (segment->from_us == NOT_SET)
        return 0;
    // That is so for sound alone, too, because the note counts for the size of a fragment.
    bool looks = sets_need_note(part->ic->streams[part->film]->codecpar);
    int err = looks ? find_note(segment) : 0;
    if (err < 0)
        return err;
    int moved = seek_to(&part->ic, extension, part->film, begin, segment->from);
    // Then the packets in front of the first picture are not read again.
    return looks && !moved ? seek_start(&part->ic, extension) : moved;
}

static int begin_segment(Segment *segment, uint64_t extension, const int64_t *numbers) {
    Part *part = &segment->part;
    int err = open_part(part, extension, numbers);
    if (err < 0)
        return err;
    segment->from = (KeyPlace){numbers[NUMBER_FROM_TIME], numbers[NUMBER_FROM_POSITION], -1};
    segment->twice = numbers[NUMBER_FROM_TWICE] == 1;
    segment->from_us = numbers[NUMBER_FROM_US];
    segment->to_time = numbers[NUMBER_TO_TIME];
    segment->to_us = numbers[NUMBER_TO_US];
    segment->order.delay = picture_delay(part->ic->streams[part->film]);

    for (int i = 0; i < part->track_count && err >= 0; i++)
        if (part->tracks[i].wanted && is_written(part, i))
            err = add_track(part, i);
    const int64_t *begin = numbers + NUMBER_BEGIN;
    if (err >= 0)
        err = go_to_start(segment, extension, (KeyPlace){begin[0], begin[1], begin[2]});
    if (err >= 0)
        err = send_tracks(part);
    return err < 0 ? err : output_begin_fragments(part->oc, numbers[NUMBER_OF_FRAGMENT]);
}

static Segment the_segment;

int segment_run(uint64_t extension, const int64_t *numbers) {
    Segment *segment = &the_segment;
    bool cut = false;
    int err = begin_segment(segment, extension, numbers);
    if (err >= 0)
        err = read_segment(segment, &cut);
    if (err >= 0)
        err = mux_ordered(segment, true);
    if (err >= 0)
        err = mux_all_waiting(segment);
    if (err >= 0)
        err = output_fragment(segment->part.oc);
    return err < 0 ? err : send_end(&segment->part, segment->refused, cut);
}
