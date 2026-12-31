// Lists the packets of the file, in its order.
#include <libavutil/intreadwrite.h>

#include "mediabox.h"

enum {
    ENTRY_SIZE = 48,
    ENTRIES_MAX = 128, // so many are lost if a record is more than the host takes
    FLAGS_KNOWN = AV_PKT_FLAG_KEY | AV_PKT_FLAG_CORRUPT | AV_PKT_FLAG_DISCARD |
        AV_PKT_FLAG_DISPOSABLE,
};

static uint8_t entries[ENTRIES_MAX * ENTRY_SIZE];
static int entry_count;

int packets_send(void) {
    if (!entry_count)
        return 0;
    int length = entry_count * ENTRY_SIZE;
    entry_count = 0;
    return mediabox_record(RECORD_PACKETS, entries, length) < 0 ? AVERROR_EXIT : 0;
}

static int send_time_base(const AVStream *st) {
    uint8_t record[12];
    AV_WL32(record, st->index);
    AV_WL32(record + 4, st->time_base.num);
    AV_WL32(record + 8, st->time_base.den);
    return mediabox_record(RECORD_TIME_BASE, record, sizeof record) < 0 ? AVERROR_EXIT : 0;
}

static int add_entry(const AVPacket *packet) {
    uint8_t *entry = entries + (ptrdiff_t)entry_count * ENTRY_SIZE;
    AV_WL32(entry, packet->stream_index);
    AV_WL32(entry + 4, packet->flags & FLAGS_KNOWN);
    AV_WL64(entry + 8, packet->pts);
    AV_WL64(entry + 16, packet->dts);
    AV_WL64(entry + 24, packet->duration > 0 ? packet->duration : AV_NOPTS_VALUE);
    AV_WL64(entry + 32, packet->pos >= 0 ? packet->pos : -1);
    AV_WL32(entry + 40, packet->size);
    AV_WL32(entry + 44, 0);
    return ++entry_count == ENTRIES_MAX ? packets_send() : 0;
}

int packets_run(uint64_t extension) {
    AVFormatContext *ic = NULL;
    int err = input_open(&ic, extension, false);
    if (err >= 0)
        err = avformat_find_stream_info(ic, NULL);
    if (err < 0)
        return err;
    AVPacket *packet = av_packet_alloc();
    if (!packet)
        return AVERROR(ENOMEM);

    bool known[MAX_STREAMS] = {false};
    while ((err = av_read_frame(ic, packet)) >= 0) {
        int index = packet->stream_index;
        if (index >= MAX_STREAMS) {
            log_warning("The file has too many streams, so some are left out");
            av_packet_unref(packet);
            continue;
        }
        if (!known[index])
            err = send_time_base(ic->streams[index]);
        known[index] = true;
        if (err >= 0)
            err = add_entry(packet);
        av_packet_unref(packet);
        if (err < 0)
            return err;
    }
    int sent = packets_send();
    return err == AVERROR_EOF ? sent : err;
}
