// The C library refers to these functions of WASI. They are defined here, so the module does not
// import them, and has no way to ask its host for a file, a clock or an environment.
#include <stdint.h>
#include <string.h>

#include <wasi/api.h>

#define WASI(name) __imported_wasi_snapshot_preview1_##name

_Noreturn void WASI(proc_exit)(int32_t code) {
    (void)code;
    __builtin_trap();
}

// What the C library prints, such as before it aborts, is dropped.
int32_t WASI(fd_write)(int32_t fd, int32_t vectors, int32_t count, int32_t written) {
    const __wasi_ciovec_t *vector = (const __wasi_ciovec_t *)vectors;
    __wasi_size_t total = 0;
    (void)fd;
    for (int32_t i = 0; i < count; i++)
        total += vector[i].buf_len;
    memcpy((void *)written, &total, sizeof total);
    return 0;
}

// FFmpeg waits for the clock to move when it makes a seed, so each question moves it.
int32_t WASI(clock_time_get)(int32_t id, int64_t precision, int32_t result) {
    static uint64_t now = 1;
    (void)id, (void)precision;
    now += 1000;
    memcpy((void *)result, &now, sizeof now);
    return 0;
}

int32_t WASI(environ_sizes_get)(int32_t count, int32_t size) {
    const __wasi_size_t none = 0;
    memcpy((void *)count, &none, sizeof none);
    memcpy((void *)size, &none, sizeof none);
    return 0;
}

int32_t WASI(environ_get)(int32_t variables, int32_t text) {
    (void)variables, (void)text;
    return 0;
}

// Everything else fails, because there are no files and nothing to wait for.
#define FAILS(name, ...)                                                                           \
    int32_t WASI(name)(__VA_ARGS__) {                                                              \
        return __WASI_ERRNO_BADF;                                                                  \
    }

#pragma clang diagnostic ignored "-Wunused-parameter"

FAILS(fd_close, int32_t fd)
FAILS(fd_fdstat_get, int32_t fd, int32_t result)
FAILS(fd_fdstat_set_flags, int32_t fd, int32_t flags)
FAILS(fd_prestat_dir_name, int32_t fd, int32_t name, int32_t length)
FAILS(fd_prestat_get, int32_t fd, int32_t result)
FAILS(fd_read, int32_t fd, int32_t vectors, int32_t count, int32_t read)
FAILS(fd_seek, int32_t fd, int64_t offset, int32_t whence, int32_t result)
FAILS(path_open, int32_t fd, int32_t lookup, int32_t name, int32_t length, int32_t how,
      int64_t rights, int64_t inherited, int32_t flags, int32_t result)
FAILS(poll_oneoff, int32_t events, int32_t results, int32_t count, int32_t result)
