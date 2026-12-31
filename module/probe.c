// The facts about a file, and on request its tags and the headers of its codecs.
#include <math.h>
#include <stdlib.h>
#include <string.h>

#include <libavformat/internal.h>
#include <libavutil/display.h>
#include <libavutil/dovi_meta.h>
#include <libavutil/intreadwrite.h>
#include <libavutil/pixdesc.h>

#include "mediabox.h"

typedef struct Probe {
    AVFormatContext *ic;
    StreamFacts streams[MAX_STREAMS];
    int stream_count, chapter_count;
    int streams_left_out;
    int64_t base_us; // the start of the file, to which the ends and the chapters are relative
    int64_t duration_us, bit_rate;
    const char *duration_from;
    bool read_to_end;
} Probe;

// --- times ---

static int64_t to_us(int64_t ticks, const AVStream *st) {
    return av_rescale_q(ticks, st->time_base, AV_TIME_BASE_Q);
}

// Takes the times that the header of the file has. Later, FFmpeg gives the times of the whole file
// to streams that have none, and those say nothing about the stream.
static void read_header_times(Probe *probe) {
    for (int i = 0; i < MAX_STREAMS; i++) {
        const AVStream *st = i < (int)probe->ic->nb_streams ? probe->ic->streams[i] : NULL;
        StreamFacts *facts = &probe->streams[i];
        facts->start = st ? st->start_time : AV_NOPTS_VALUE;
        facts->duration = st && st->duration > 0 ? st->duration : AV_NOPTS_VALUE;
        facts->end_us = AV_NOPTS_VALUE;
    }
}

// Adds the times that FFmpeg measured. It has seen times of a stream if it knows its first one.
static void read_measured_times(Probe *probe) {
    bool measured = input_is(probe->ic, "mpegts") || input_is(probe->ic, "mpeg");
    for (int i = 0; i < probe->stream_count; i++) {
        AVStream *st = probe->ic->streams[i];
        StreamFacts *facts = &probe->streams[i];
        bool seen = cffstream(st)->first_dts != AV_NOPTS_VALUE;
        if (facts->start == AV_NOPTS_VALUE && seen)
            facts->start = st->start_time;
        // The index has the times of decoding. Those of a film are not the ones of showing, which
        // pictures_read() finds.
        else if (facts->start == AV_NOPTS_VALUE && input_is(probe->ic, "mov") &&
                 !stream_is_moving(st) && avformat_index_get_entries_count(st) > 0)
            facts->start = avformat_index_get_entry(st, 0)->timestamp;
        if (measured && seen && st->duration > 0)
            facts->duration = st->duration;
    }
}

// The header of an MP4 file knows where each track ends, and FFmpeg measures it in MPEG streams.
static void read_ends(Probe *probe) {
    if (!input_is(probe->ic, "mov") && !input_is(probe->ic, "mpegts") &&
        !input_is(probe->ic, "mpeg"))
        return;
    for (int i = 0; i < probe->stream_count; i++) {
        StreamFacts *facts = &probe->streams[i];
        if (facts->start != AV_NOPTS_VALUE && facts->duration != AV_NOPTS_VALUE)
            facts->end_us =
                to_us(av_sat_add64(facts->start, facts->duration), probe->ic->streams[i]);
    }
}

static void read_file_times(Probe *probe) {
    const AVFormatContext *ic = probe->ic;
    probe->base_us = ic->start_time != AV_NOPTS_VALUE ? ic->start_time : 0;
    probe->duration_us = ic->duration > 0 ? ic->duration : AV_NOPTS_VALUE;
    probe->bit_rate = ic->bit_rate;
    switch (ic->duration_estimation_method) {
    case AVFMT_DURATION_FROM_PTS:
        probe->duration_from = "tail";
        break;
    case AVFMT_DURATION_FROM_STREAM:
        probe->duration_from = "container";
        break;
    case AVFMT_DURATION_FROM_BITRATE:
        probe->duration_from = "estimate";
        break;
    }
}

// FFmpeg has only seen the first fragment, so its duration and bit rates are not those of the file.
static void read_fragment_times(Probe *probe) {
    for (int i = 0; i < probe->stream_count; i++)
        probe->streams[i].end_us = AV_NOPTS_VALUE;
    FragmentSource source = fragments_read_end(probe->ic, probe->streams);
    if (source == FRAGMENTS_NONE)
        return;
    int64_t end = AV_NOPTS_VALUE; // the smallest number
    for (int i = 0; i < probe->stream_count; i++) {
        AVStream *st = probe->ic->streams[i];
        StreamFacts *facts = &probe->streams[i];
        end = FFMAX(end, facts->end_us);
        st->codecpar->bit_rate = 0;
        facts->duration = AV_NOPTS_VALUE;
        if (facts->end_us != AV_NOPTS_VALUE && facts->start != AV_NOPTS_VALUE)
            facts->duration =
                av_rescale_q(facts->end_us, AV_TIME_BASE_Q, st->time_base) - facts->start;
    }
    probe->duration_us = AV_NOPTS_VALUE;
    probe->bit_rate = 0;
    if (source == FRAGMENTS_UNKNOWN || end <= probe->base_us)
        return;
    probe->duration_us = end - probe->base_us;
    probe->duration_from = source == FRAGMENTS_INDEX ? "index" : "tail";
    probe->bit_rate = av_rescale(input_size(), 8LL * AV_TIME_BASE, probe->duration_us);
}

// --- records ---

static bool is_ratio(AVRational q) {
    return q.num > 0 && q.den > 0;
}

// Without a rate in the header, the average only covers the first pictures. If their times fit an
// even rate near it, the film has that one.
static AVRational frame_rate(const AVStream *st) {
    AVRational average = st->avg_frame_rate;
    AVRational even = st->r_frame_rate;
    if (!is_ratio(even) || !is_ratio(average))
        return average;
    return fabs(av_q2d(average) - av_q2d(even)) < 0.03 * av_q2d(even) ? even : average;
}

static const char *field_order_name(enum AVFieldOrder order) {
    switch (order) {
    case AV_FIELD_PROGRESSIVE:
        return "progressive";
    case AV_FIELD_TT:
        return "tt";
    case AV_FIELD_BB:
        return "bb";
    case AV_FIELD_TB:
        return "tb";
    case AV_FIELD_BT:
        return "bt";
    default:
        return NULL;
    }
}

static void add_colour(const char *key, const char *name) {
    if (name && strcmp(name, "unknown") != 0 && strcmp(name, "reserved") != 0)
        json_name(key, name);
}

static const void *stream_side_data(const AVCodecParameters *par, enum AVPacketSideDataType type,
                                    size_t size) {
    const AVPacketSideData *side =
        av_packet_side_data_get(par->coded_side_data, par->nb_coded_side_data, type);
    return side && side->size >= size ? side->data : NULL;
}

static bool are_ratios(const AVRational *q, int count) {
    for (int i = 0; i < count; i++)
        if (q[i].num < 0 || q[i].den <= 0)
            return false;
    return true;
}

static void add_mastering(const AVMasteringDisplayMetadata *mastering) {
    const AVRational *primaries = &mastering->display_primaries[0][0];
    const AVRational *white = mastering->white_point;
    bool has_colours = mastering->has_primaries && are_ratios(primaries, 6) && are_ratios(white, 2);
    bool has_light = mastering->has_luminance && are_ratios(&mastering->min_luminance, 1) &&
                     are_ratios(&mastering->max_luminance, 1);
    if (!has_colours && !has_light)
        return;
    json_open("mastering", '{');
    if (has_colours) {
        json_open("primaries", '[');
        for (int i = 0; i < 6; i++)
            json_ratio(NULL, primaries[i]);
        json_close(']');
        json_open("white", '[');
        for (int i = 0; i < 2; i++)
            json_ratio(NULL, white[i]);
        json_close(']');
    }
    if (has_light) {
        json_ratio("min", mastering->min_luminance);
        json_ratio("max", mastering->max_luminance);
    }
    json_close('}');
}

// The host refuses what does not fit into 32 bits with a sign. 0 is unknown.
static bool is_light_level(unsigned level) {
    return level > 0 && level <= INT32_MAX;
}

static void add_hdr(const AVCodecParameters *par, const StreamFacts *facts) {
    const AVMasteringDisplayMetadata *mastering =
        stream_side_data(par, AV_PKT_DATA_MASTERING_DISPLAY_METADATA, sizeof *mastering);
    add_mastering(mastering ? mastering : &facts->mastering);

    const AVContentLightMetadata *light =
        stream_side_data(par, AV_PKT_DATA_CONTENT_LIGHT_LEVEL, sizeof *light);
    if (!light)
        light = &facts->light;
    if (is_light_level(light->MaxCLL) || is_light_level(light->MaxFALL)) {
        json_open("light", '{');
        if (is_light_level(light->MaxCLL))
            json_int("max_cll", light->MaxCLL);
        if (is_light_level(light->MaxFALL))
            json_int("max_fall", light->MaxFALL);
        json_close('}');
    }
    if (facts->hdr10_plus || stream_side_data(par, AV_PKT_DATA_DYNAMIC_HDR10_PLUS, 1))
        json_bool("hdr10_plus", true);

    const AVDOVIDecoderConfigurationRecord *dovi =
        stream_side_data(par, AV_PKT_DATA_DOVI_CONF, sizeof *dovi);
    if (dovi) {
        json_open("dolby_vision", '{');
        json_int("profile", dovi->dv_profile);
        json_int("level", dovi->dv_level);
        json_int("compatibility", dovi->dv_bl_signal_compatibility_id);
        json_bool("rpu", dovi->rpu_present_flag);
        json_bool("el", dovi->el_present_flag);
        json_bool("bl", dovi->bl_present_flag);
        json_close('}');
    }
}

static void add_video(const Probe *probe, AVStream *st, const StreamFacts *facts) {
    const AVCodecParameters *par = st->codecpar;
    json_open("video", '{');
    if (par->width > 0 && par->height > 0) {
        json_int("width", par->width);
        json_int("height", par->height);
    }
    AVRational sar = av_guess_sample_aspect_ratio(probe->ic, st, NULL);
    if (is_ratio(sar))
        json_ratio("sar", sar);
    AVRational rate = frame_rate(st);
    if (is_ratio(rate) && stream_is_moving(st))
        json_ratio("frame_rate", rate);
    const AVPixFmtDescriptor *format = av_pix_fmt_desc_get(par->format);
    if (format) {
        json_name("pixel_format", format->name);
        if (format->comp[0].depth > 0)
            json_int("depth", format->comp[0].depth);
    }
    json_name("field_order", field_order_name(par->field_order));
    const int32_t *matrix = stream_side_data(par, AV_PKT_DATA_DISPLAYMATRIX, 9 * sizeof *matrix);
    double degrees = matrix ? av_display_rotation_get(matrix) : NAN;
    if (!isnan(degrees))
        json_int("rotation", ((int)degrees % 360 + 360) % 360);
    add_colour("range", av_color_range_name(par->color_range));
    add_colour("primaries", av_color_primaries_name(par->color_primaries));
    add_colour("transfer", av_color_transfer_name(par->color_trc));
    add_colour("matrix", av_color_space_name(par->color_space));
    add_hdr(par, facts);
    json_bool("key_frame", facts->key_frame);
    json_close('}');
}

// FFmpeg describes a layout without any known channel too, such as "2 channels" or
// "2 channels (UNK+UNK)".
static bool has_known_channel(const AVChannelLayout *layout) {
    if (layout->order == AV_CHANNEL_ORDER_UNSPEC)
        return false;
    for (int i = 0; i < layout->nb_channels; i++) {
        enum AVChannel channel = av_channel_layout_channel_from_index(layout, i);
        if (channel != AV_CHAN_NONE && channel != AV_CHAN_UNKNOWN)
            return true;
    }
    return false;
}

static void add_audio(const AVCodecParameters *par) {
    json_open("audio", '{');
    if (par->sample_rate > 0)
        json_int("sample_rate", par->sample_rate);
    if (par->ch_layout.nb_channels > 0) {
        char layout[128] = "";
        json_int("channels", par->ch_layout.nb_channels);
        if (has_known_channel(&par->ch_layout) &&
            av_channel_layout_describe(&par->ch_layout, layout, sizeof layout) > 0)
            json_name("layout", layout);
    }
    int depth = par->bits_per_raw_sample;
    if (depth <= 0)
        depth = av_get_exact_bits_per_sample(par->codec_id);
    if (depth > 0)
        json_int("depth", depth);
    json_close('}');
}

static const char *kind_name(enum AVMediaType type) {
    const char *name = av_get_media_type_string(type);
    return name ? name : "unknown";
}

static void add_language(const AVDictionary *tags) {
    const AVDictionaryEntry *tag = av_dict_get(tags, "language", NULL, 0);
    if (!tag || !strcmp(tag->value, "und"))
        return;
    static const char allowed[] = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-";
    size_t length = strlen(tag->value);
    if (length <= 16 && strspn(tag->value, allowed) == length)
        json_name("language", tag->value);
}

static int send_file(const Probe *probe) {
    json_begin();
    json_name("format", probe->ic->iformat->name);
    if (probe->ic->start_time != AV_NOPTS_VALUE)
        json_int("start_us", probe->ic->start_time);
    if (probe->duration_us != AV_NOPTS_VALUE) {
        json_int("duration_us", probe->duration_us);
        json_name("duration_from", probe->duration_from);
    }
    if (probe->bit_rate > 0)
        json_int("bit_rate", probe->bit_rate);
    json_bool("read_to_end", probe->read_to_end);
    json_int("streams", probe->stream_count);
    json_int("streams_left_out", probe->streams_left_out);
    json_int("chapters", probe->chapter_count);
    return json_send(RECORD_FILE);
}

static int send_stream(const Probe *probe, int index) {
    AVStream *st = probe->ic->streams[index];
    const AVCodecParameters *par = st->codecpar;
    const StreamFacts *facts = &probe->streams[index];
    json_begin();
    json_int("index", index);
    json_name("kind", kind_name(par->codec_type));
    if (par->codec_id != AV_CODEC_ID_NONE)
        json_name("codec", avcodec_get_name(par->codec_id));
    json_name("profile", avcodec_profile_name(par->codec_id, par->profile));
    if (par->level >= 0)
        json_int("level", par->level);
    if (is_ratio(st->time_base))
        json_ratio("time_base", st->time_base);
    if (facts->start != AV_NOPTS_VALUE)
        json_int("start_us", to_us(facts->start, st));
    if (facts->duration != AV_NOPTS_VALUE && facts->duration > 0)
        json_int("duration_us", to_us(facts->duration, st));
    if (facts->end_us != AV_NOPTS_VALUE && facts->end_us >= probe->base_us)
        json_int("end_us", facts->end_us - probe->base_us);
    if (par->bit_rate > 0)
        json_int("bit_rate", par->bit_rate);
    json_open("dispositions", '[');
    for (int bit = 0; bit < 31; bit++)
        if (st->disposition & 1 << bit)
            json_name(NULL, av_disposition_to_string(1 << bit));
    json_close(']');
    add_language(st->metadata);
    if (par->codec_type == AVMEDIA_TYPE_VIDEO)
        add_video(probe, st, facts);
    else if (par->codec_type == AVMEDIA_TYPE_AUDIO)
        add_audio(par);
    return json_send(RECORD_STREAM);
}

static int send_chapter(const Probe *probe, int index) {
    const AVChapter *chapter = probe->ic->chapters[index];
    int64_t start = av_rescale_q(chapter->start, chapter->time_base, AV_TIME_BASE_Q);
    int64_t end = av_rescale_q(chapter->end, chapter->time_base, AV_TIME_BASE_Q);
    json_begin();
    json_int("index", index);
    // A chapter can start before the first picture or sound does.
    start = FFMAX(av_sat_sub64(start, probe->base_us), 0);
    json_int("start_us", start);
    if (chapter->end != AV_NOPTS_VALUE && av_sat_sub64(end, probe->base_us) >= start)
        json_int("end_us", end - probe->base_us);
    return json_send(RECORD_CHAPTER);
}

// --- tags ---

enum {
    TAG_KEY_MAX = 128,
    TAG_VALUE_MAX = 4096,
    // A character of a tag can take six in JSON.
    TAG_SPACE = 6 * (TAG_KEY_MAX + TAG_VALUE_MAX) + 64,
    // All tags together, as JSON. The host's limit for all records is 8 MiB if the caller does not
    // choose one, and the facts and the headers of the codecs have to fit in, too.
    TAGS_SPACE = 4 << 20,
};

typedef struct TagsLeft {
    int count, bytes;
} TagsLeft;

static void begin_tags(int index) {
    json_begin();
    if (index >= 0)
        json_int("index", index);
    json_open("tags", '[');
}

static int send_tags(enum RecordKind kind, int index, const AVDictionary *tags, TagsLeft *left) {
    const AVDictionaryEntry *tag = NULL;
    bool open = false;
    int err = 0;
    while (err >= 0 && (tag = av_dict_iterate(tags, tag)) != NULL) {
        if (!left->count || left->bytes < TAG_SPACE) {
            log_warning("The file has too many tags, so some are left out");
            break;
        }
        if (!open)
            begin_tags(index);
        open = true;
        size_t before = json_length();
        json_open(NULL, '[');
        bool unchanged = json_text(tag->key, TAG_KEY_MAX);
        unchanged &= json_text(tag->value, TAG_VALUE_MAX);
        json_close(']');
        if (!unchanged)
            log_warning("A tag is too long or not valid UTF-8, so it was changed");
        left->count--;
        left->bytes -= (int)(json_length() - before);
        if (json_length() > RECORD_MAX - TAG_SPACE) {
            json_close(']');
            err = json_send(kind);
            open = false;
        }
    }
    if (open) {
        json_close(']');
        err = json_send(kind);
    }
    return err;
}

static int send_all_tags(const Probe *probe) {
    TagsLeft left = {.count = MAX_TAGS, .bytes = TAGS_SPACE};
    int err = send_tags(RECORD_FILE_TAGS, -1, probe->ic->metadata, &left);
    for (int i = 0; i < probe->stream_count && err >= 0; i++)
        err = send_tags(RECORD_STREAM_TAGS, i, probe->ic->streams[i]->metadata, &left);
    for (int i = 0; i < probe->chapter_count && err >= 0; i++)
        err = send_tags(RECORD_CHAPTER_TAGS, i, probe->ic->chapters[i]->metadata, &left);
    return err;
}

// --- codec headers ---

enum { CODEC_HEADER_HEAD = 8 };

// Sends the header of one stream. If it is larger than what is left, only its size is sent. The
// padding that FFmpeg has behind it is not part of its size.
static int send_codec_header(int index, const uint8_t *data, int size, int *left) {
    if (!data || size < 1)
        size = 0;
    int rest = size <= MAX_CODEC_HEADER && size <= *left ? size : 0;
    *left -= rest;
    uint8_t *record = json_buffer();
    AV_WL32(record, index);
    AV_WL32(record + 4, size);
    do {
        int length = FFMIN(rest, RECORD_MAX - CODEC_HEADER_HEAD);
        if (length)
            memcpy(record + CODEC_HEADER_HEAD, data + (size - rest), length);
        if (mediabox_record(RECORD_CODEC_HEADER, record, CODEC_HEADER_HEAD + length) < 0)
            return AVERROR_EXIT;
        rest -= length;
    } while (rest > 0);
    return 0;
}

// Sends the headers as the file has them, and gives how many streams there are. FFmpeg changes them
// while it reads packets. They are not copied for later, because a picture that needs the last
// memory could not be decoded then, and the facts would be others.
static int send_codec_headers(const AVFormatContext *ic) {
    int count = (int)FFMIN(ic->nb_streams, MAX_STREAMS);
    int left = MAX_CODEC_HEADERS;
    int err = 0;
    for (int i = 0; i < count && err >= 0; i++) {
        const AVCodecParameters *par = ic->streams[i]->codecpar;
        err = send_codec_header(i, par->extradata, par->extradata_size, &left);
    }
    return err < 0 ? err : count;
}

// Says that there is no header for the streams that only showed up later, because the host wants an
// answer for each.
static int send_no_codec_headers(int from, int count) {
    int left = 0;
    int err = 0;
    for (int i = from; i < count && err >= 0; i++)
        err = send_codec_header(i, NULL, 0, &left);
    return err;
}

// --- the job ---

static void count_records(Probe *probe) {
    probe->stream_count = (int)FFMIN(probe->ic->nb_streams, MAX_STREAMS);
    probe->streams_left_out = (int)probe->ic->nb_streams - probe->stream_count;
    probe->chapter_count = (int)FFMIN(probe->ic->nb_chapters, MAX_CHAPTERS);
}

static int read_facts(Probe *probe) {
    AVFormatContext *ic = probe->ic;
    count_records(probe);
    read_measured_times(probe);
    read_file_times(probe);

    input_start_extra();
    int err = pictures_read(ic, probe->streams, &probe->read_to_end);
    count_records(probe); // some containers only show a stream with its first packet
    read_ends(probe);
    if (err >= 0 && fragments_present(ic))
        read_fragment_times(probe);
    if (err >= 0 && input_is(ic, "matroska"))
        err = ending_read(ic, probe->streams);
    return err;
}

int probe_run(uint64_t extension, int flags) {
    static Probe probe;
    int err = input_open(&probe.ic, extension, false);
    if (err < 0)
        return err;
    read_header_times(&probe);
    int answered = 0; // for how many streams the header was sent, or that there is none
    if (flags & FLAG_CODEC_HEADERS)
        answered = send_codec_headers(probe.ic);
    if (answered < 0)
        return answered;
    err = avformat_find_stream_info(probe.ic, NULL);
    if (err >= 0)
        err = read_facts(&probe);
    if (err < 0)
        return err;

    if (probe.streams_left_out)
        log_warning("The file has too many streams, so some are left out");
    if (probe.chapter_count < (int)probe.ic->nb_chapters)
        log_warning("The file has too many chapters, so some are left out");
    if (flags & FLAG_CODEC_HEADERS)
        err = send_no_codec_headers(answered, probe.stream_count);
    if (err >= 0)
        err = send_file(&probe);
    for (int i = 0; i < probe.stream_count && err >= 0; i++)
        err = send_stream(&probe, i);
    for (int i = 0; i < probe.chapter_count && err >= 0; i++)
        err = send_chapter(&probe, i);
    if (err >= 0 && flags & FLAG_TAGS)
        err = send_all_tags(&probe);
    return err;
}
