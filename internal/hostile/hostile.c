// A module that does everything wrong, with the imports and exports of the real one. The tests put
// it in place of FFmpeg, to see that the host stops it. The size of the offered file chooses what
// it does.
#include <stdint.h>

#define IMPORT(name) __attribute__((import_module("mediabox"), import_name(name)))
#define EXPORT(name) __attribute__((export_name(name)))

IMPORT("read") int32_t host_read(int64_t offset, int32_t pointer, int32_t length);
IMPORT("record") int32_t host_record(int32_t kind, int32_t pointer, int32_t length);
IMPORT("warn") void host_warn(int32_t level, int32_t pointer, int32_t length);

#ifdef WITH_WASI
// The build makes such a module only to see that build/check-module.sh refuses it.
__attribute__((import_module("wasi_snapshot_preview1"), import_name("fd_write"))) int32_t
wasi_fd_write(int32_t fd, int32_t vectors, int32_t count, int32_t written);
#endif

enum {
    LOOP = 1,
    TAKE_ALL_MEMORY = 2,
    READ_OUTSIDE_FILE = 3,
    READ_TO_BAD_POINTER = 4,
    RECORD_FROM_BAD_POINTER = 5,
    ENDLESS_OUTPUT = 6,
    ENDLESS_WARNINGS = 7,
    WRONG_ORDER = 8,
    LARGE_INDEX = 9,
    BROKEN_JSON = 10,
    WARN_WITH_TEXT_OF_FILE = 11,
    ENDLESS_RECURSION = 12,
    UNREACHABLE = 13,
    NEGATIVE_OFFSET = 14,
    LARGE_READ = 15,
    HEALTHY = 16,
    READ_FOR_EVER = 17,
    NO_RECORDS = 18,
    NAME_WITH_TEXT_OF_FILE = 19,
};

enum { FILE_RECORD = 1, STREAM_RECORD = 2, PACKETS_RECORD = 8, PACKETS_JOB = 2 };
enum { OUT_OF_MEMORY = -12, INVALID_ARGUMENT = -22, LEVEL_WARNING = 24 };
enum { PAGE = 64 << 10, BAD_POINTER = -16 };

static uint8_t bytes[1 << 20];

static int32_t address(const void *p) {
    return (int32_t)p;
}

static int32_t length_of(const char *text) {
    int32_t length = 0;
    while (text[length])
        length++;
    return length;
}

static int32_t send(int32_t kind, const char *json) {
    return host_record(kind, address(json), length_of(json));
}

static int32_t send_file(int32_t streams) {
    return send(FILE_RECORD, streams ? "{\"format\":\"wav\",\"start_us\":0,\"duration_us\":1000000,"
                                       "\"duration_from\":\"container\",\"read_to_end\":false,"
                                       "\"streams\":1,\"chapters\":0}"
                                     : "{\"format\":\"wav\",\"read_to_end\":false,"
                                       "\"streams\":0,\"chapters\":0}");
}

static int32_t take_all_memory(void) {
    for (;;) {
        int32_t page = (int32_t)__builtin_wasm_memory_grow(0, 1);
        if (page < 0)
            return OUT_OF_MEMORY;
        *(volatile uint8_t *)((uint32_t)page * PAGE) = 1;
    }
}

// Copies what it reads from the file between two texts, and gives the length of the whole.
static int32_t wrap_text_of_file(char *to, const char *before, const char *after, int32_t size) {
    int32_t length = 0;
    for (const char *p = before; *p; p++)
        to[length++] = *p;
    int32_t read = host_read(0, address(to + length), size);
    length += read > 0 ? read : 0;
    for (const char *p = after; *p; p++)
        to[length++] = *p;
    return length;
}

static int32_t send_healthy_result(void) {
    if (host_read(0, address(bytes), HEALTHY) < 0 || send_file(1) < 0)
        return INVALID_ARGUMENT;
    return send(STREAM_RECORD, "{\"index\":0,\"kind\":\"audio\",\"codec\":\"pcm_s16le\","
                               "\"time_base\":[1,48000],\"start_us\":0,\"duration_us\":1000000,"
                               "\"dispositions\":[],\"audio\":{\"sample_rate\":48000,"
                               "\"channels\":2,\"layout\":\"stereo\",\"depth\":16}}");
}

// The condition is never true, but the compiler does not know. What each call keeps for later stops
// it from making a loop of this.
// NOLINTNEXTLINE(misc-no-recursion)
__attribute__((noinline)) static int32_t recurse(int32_t depth) {
    volatile int32_t kept = depth;
    if (kept < 0)
        return 0;
    return recurse(kept + 1) * 3 + kept;
}

EXPORT("_initialize") void initialize(void) {
#ifdef WITH_WASI
    wasi_fd_write(1, 0, 0, 0);
#endif
}

// The host asks for this only if the job has parameters.
EXPORT("parameters") int32_t parameters(void) {
    return BAD_POINTER;
}

EXPORT("run")
int32_t run(int32_t job, int32_t flags, int64_t size, int64_t extension, int64_t read_bytes,
            int64_t requests) {
    (void)flags, (void)extension, (void)read_bytes, (void)requests;
    char *text = (char *)bytes;
    switch (size) {
    case LOOP:
        for (volatile int32_t i = 0;; i++)
            ;
    case TAKE_ALL_MEMORY:
        return take_all_memory();
    case READ_OUTSIDE_FILE:
        return host_read(size, address(bytes), 16);
    case READ_TO_BAD_POINTER:
        return host_read(0, BAD_POINTER, 4);
    case RECORD_FROM_BAD_POINTER:
        return host_record(FILE_RECORD, BAD_POINTER, 64);
    case ENDLESS_OUTPUT:
        if (job != PACKETS_JOB)
            send_file(0);
        while (host_record(job == PACKETS_JOB ? PACKETS_RECORD : FILE_RECORD, address(bytes),
                           PAGE) >= 0)
            ;
        return 0;
    case ENDLESS_WARNINGS:
        for (;;)
            host_warn(LEVEL_WARNING, address("hostile\0again and again"), 23);
    case WRONG_ORDER:
        send(STREAM_RECORD, "{\"index\":0,\"kind\":\"audio\",\"dispositions\":[]}");
        return send_file(1);
    case LARGE_INDEX:
        send_file(1);
        return send(STREAM_RECORD, "{\"index\":70000,\"kind\":\"audio\",\"dispositions\":[]}");
    case BROKEN_JSON:
        return send(FILE_RECORD, "{\"format\":\"wav\",\"streams\":");
    case WARN_WITH_TEXT_OF_FILE:
        host_warn(LEVEL_WARNING, address(text), wrap_text_of_file(text, "hostile", "", 11));
        // Again, now behind the end of a component, where the template belongs.
        text[7] = 0;
        host_warn(LEVEL_WARNING, address(text), 8 + host_read(0, address(text + 8), 11));
        return send_file(0);
    case ENDLESS_RECURSION:
        return recurse(0);
    case UNREACHABLE:
        __builtin_trap();
    case NEGATIVE_OFFSET:
        return host_read(-1, address(bytes), 16);
    case LARGE_READ:
        return host_read(0, address(bytes), sizeof bytes);
    case HEALTHY:
        return send_healthy_result();
    case READ_FOR_EVER:
        while (host_read(0, address(bytes), 16) >= 0)
            ;
        return 0;
    case NO_RECORDS:
        return 0;
    case NAME_WITH_TEXT_OF_FILE:
        return host_record(FILE_RECORD, address(text),
                           wrap_text_of_file(text, "{\"format\":\"",
                                             "\",\"read_to_end\":false,\"streams\":0,"
                                             "\"chapters\":0}",
                                             NAME_WITH_TEXT_OF_FILE));
    default:
        return INVALID_ARGUMENT;
    }
}
