// Matroska does not say when a picture is decoded. FFmpeg guesses, and where it guesses wrong after
// a jump, the muxer refuses pictures. But pictures are decoded in the order of the file. So the
// times at which they are shown, sorted and moved back by the longest delay, are times for
// decoding. A segment has all pictures between two key frames, so the times of the next one go on
// where it ends.
//
// This file only uses packets, so that its test needs nothing else of FFmpeg.
#include <string.h>

#include <libavutil/common.h>

#include "order.h"

void order_add(Order *order, AVPacket *packet) {
    int i = order->count;
    for (; i > 0 && order->times[i - 1] > packet->pts; i--)
        order->times[i] = order->times[i - 1];
    order->times[i] = packet->pts;
    order->packets[order->count++] = packet;
}

bool order_empty(const Order *order) {
    return !order->count && !order->result;
}

// When the first waiting picture is decoded. If the pictures are not evenly spaced, a later one can
// wait for longer than the delay. So there has to be room to decode all before it, and it, in time.
static int64_t next_time(const Order *order) {
    int64_t dts = av_sat_sub64(order->times[0], order->delay);
    for (int i = 0; i < order->count; i++)
        dts = FFMIN(dts, av_sat_sub64(order->packets[i]->pts, i));
    return order->started ? FFMAX(dts, av_sat_add64(order->last, 1)) : dts;
}

// The muxer starts a fragment where the last picture ended, so its length has to be exact. It is
// only known with the time of the next one, so that one stays behind.
AVPacket *order_next(Order *order) {
    AVPacket *before = order->result;
    order->result = NULL;
    if (!order->count)
        return before;

    AVPacket *packet = order->packets[0];
    packet->dts = next_time(order);
    order->last = packet->dts;
    order->started = true;
    if (before)
        before->duration = av_sat_sub64(packet->dts, before->dts);

    order->count--;
    memmove((void *)order->packets, (void *)(order->packets + 1),
            order->count * sizeof(AVPacket *));
    memmove(order->times, order->times + 1, order->count * sizeof *order->times);
    order->result = packet;
    return before;
}
