// The entry of the module. An instance does one job, so nothing is freed that the job still needs.
#include <errno.h>

#include <libavutil/error.h>

#include "mediabox.h"

enum { JOB_PROBE = 1, JOB_PACKETS = 2 };
enum { FLAG_TAGS = 1 };

// The numbers of errno here are those of WASI. The host gets the ones that are usual elsewhere.
static int error_code(int err) {
    switch (err) {
    case AVERROR(EPERM):
        return -1;
    case AVERROR(ENOENT):
        return -2;
    case AVERROR(EIO):
        return -5;
    case AVERROR(EAGAIN):
        return -11;
    case AVERROR(ENOMEM):
        return -12;
    case AVERROR(EINVAL):
        return -22;
    case AVERROR(ENOSPC):
        return -28;
    case AVERROR(EPIPE):
        return -32;
    case AVERROR(EDOM):
        return -33;
    case AVERROR(ERANGE):
        return -34;
    case AVERROR(ENOSYS):
        return -38;
    case AVERROR(ENOTSUP):
        return -95;
    default:
        return err < 0 && err > -256 ? -5 : err; // FFmpeg's own codes are far below
    }
}

__attribute__((export_name("run"))) int32_t run(int32_t job, int32_t flags, int64_t size,
                                                int64_t extension, int64_t read_bytes,
                                                int64_t requests) {
    int err = AVERROR(EINVAL);
    log_start();
    input_start(size, read_bytes, requests);
    if (job == JOB_PROBE)
        err = probe_run((uint64_t)extension, flags & FLAG_TAGS);
    else if (job == JOB_PACKETS)
        err = packets_run((uint64_t)extension);
    return err < 0 ? error_code(err) : 0;
}
