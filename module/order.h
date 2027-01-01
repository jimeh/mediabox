// Calculates when each picture of a film is decoded, for a container that only says when it is
// shown.
#ifndef ORDER_H
#define ORDER_H

#include <stdbool.h>

#include <libavcodec/packet.h>

enum { ORDER_WAITING = 17 }; // no picture waits for more than 16 others

typedef struct Order {
    int64_t delay; // how long a picture waits to be shown, which has to be set at first
    AVPacket *packets[ORDER_WAITING]; // in the order of the file
    int64_t times[ORDER_WAITING];     // at which these are shown, sorted
    int count;
    bool started;
    int64_t last;     // time for decoding that was given
    AVPacket *result; // has its time, but not its length
} Order;

// Adds the next packet of the file. It must have a pts, and there must be room.
void order_add(Order *order, AVPacket *packet);
// Gives the next packet with its dts and its duration, or NULL if there is none yet. Call it when
// ORDER_WAITING packets are there, and at the end until order_empty().
AVPacket *order_next(Order *order);
bool order_empty(const Order *order);

#endif
