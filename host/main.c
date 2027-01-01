// The program around the module. It speaks with its parent over standard input and output, closes
// every other file that it has inherited, and opens nothing. The module is C code that wasm2c made,
// and can only call the three functions here.
//
// The first thread reads the input all the time, so that the program ends as soon as its parent
// closes the pipe or dies, also while the module computes. The second thread runs the module, and
// is the only one that writes, and that touches the memory of the module.
#include <stdbool.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#include <windows.h>
#else
#include <dirent.h>
#include <errno.h>
#include <pthread.h>
#include <signal.h>
#include <sys/mman.h>
#include <sys/resource.h>
#include <unistd.h>
#endif
#ifdef __linux__
#include <sys/syscall.h>
#endif

#include "guest.h"
#include "wasm-rt.h"

// Made by the build: MODULE_SHA256, MODULE_PAGES and FFMPEG_VERSION.
#include "module_info.h"

enum { PROTOCOL_VERSION = 3 };

enum { EXIT_PARENT_GONE = 3, EXIT_BAD_FRAME = 4 };

enum FrameKind {
    FRAME_START = 'S',
    FRAME_DATA = 'D',
    FRAME_HELLO = 'H',
    FRAME_READ = 'R',
    FRAME_RECORD = 'O',
    FRAME_WARN = 'W',
    FRAME_END = 'E',
};

enum HelloStatus {
    HELLO_READY = 0,
    HELLO_NO_ADDRESS_SPACE = 1,
    HELLO_LIMIT_TOO_LOW = 2,
    HELLO_OTHER = 3,
};

enum TrapKind { TRAP_NONE = 0, TRAP_MEMORY = 1, TRAP_DEPTH = 2, TRAP_OTHER = 3 };

enum {
    HEAD_LENGTH = 5,
    START_LENGTH = 40, // without parameters
    PARAMETERS_MAX = 32,
    START_LENGTH_MAX = 1024, // a parent of another version may send more
    READ_MAX = 256 << 10,
};

// The stack has room for as many calls as the runtime allows, with 64 KiB for each.
#define STACK_SIZE ((size_t)WASM_RT_MAX_CALL_STACK_DEPTH * (64 << 10))

// What the runtime reserves for the memory of the module and the guard pages behind it.
#define RESERVED_SIZE ((size_t)8 << 30)

typedef struct Start {
    uint16_t version;
    uint8_t job, flags;
    uint32_t max_pages;
    uint64_t size, extension, read_bytes, requests;
    uint32_t parameters_length;
    uint8_t parameters[8 * PARAMETERS_MAX]; // as in the frame
} Start;

static Start start;
static w2c_guest guest;
static bool growth_refused;
// Whether this thread runs code of the module, and not of this file.
static _Thread_local bool in_guest;

// --- the system ---

#ifdef _WIN32

static _Noreturn void quit(int code) {
    TerminateProcess(GetCurrentProcess(), (UINT)code);
    abort();
}

static size_t read_some(void *buffer, size_t length) {
    DWORD got = 0;
    BOOL ok = ReadFile(GetStdHandle(STD_INPUT_HANDLE), buffer, (DWORD)length, &got, NULL);
    return ok ? got : 0;
}

static size_t write_some(const void *buffer, size_t length) {
    DWORD sent = 0;
    BOOL ok = WriteFile(GetStdHandle(STD_OUTPUT_HANDLE), buffer, (DWORD)length, &sent, NULL);
    return ok ? sent : 0;
}

static bool can_reserve_memory(void) {
    void *memory = VirtualAlloc(NULL, RESERVED_SIZE, MEM_RESERVE, PAGE_NOACCESS);
    return memory && VirtualFree(memory, 0, MEM_RELEASE);
}

// The parent names the handles that this program gets.
static void close_inherited_files(void) {}

static void drop_rights(void) {}

static void ignore_closed_pipe(void) {}

static SRWLOCK lock = SRWLOCK_INIT;
static CONDITION_VARIABLE changed = CONDITION_VARIABLE_INIT;

static void lock_answer(void) {
    AcquireSRWLockExclusive(&lock);
}

static void unlock_answer(void) {
    ReleaseSRWLockExclusive(&lock);
}

static void wait_for_change(void) {
    SleepConditionVariableSRW(&changed, &lock, INFINITE, 0);
}

static void signal_change(void) {
    WakeConditionVariable(&changed);
}

static void run_module(void);

static DWORD WINAPI module_thread(LPVOID unused) {
    (void)unused;
    run_module();
    return 0;
}

static bool start_module_thread(void) {
    return CreateThread(NULL, STACK_SIZE, module_thread, NULL, STACK_SIZE_PARAM_IS_A_RESERVATION,
                        NULL) != NULL;
}

#else

static _Noreturn void quit(int code) {
    _exit(code);
}

static size_t read_some(void *buffer, size_t length) {
    ssize_t got = 0;
    do
        got = read(STDIN_FILENO, buffer, length);
    while (got < 0 && errno == EINTR);
    return got > 0 ? (size_t)got : 0;
}

static size_t write_some(const void *buffer, size_t length) {
    ssize_t sent = 0;
    do
        sent = write(STDOUT_FILENO, buffer, length);
    while (sent < 0 && errno == EINTR);
    return sent > 0 ? (size_t)sent : 0;
}

static bool can_reserve_memory(void) {
    void *memory = mmap(NULL, RESERVED_SIZE, PROT_NONE, MAP_ANONYMOUS | MAP_PRIVATE, -1, 0);
    return memory != MAP_FAILED && munmap(memory, RESERVED_SIZE) == 0;
}

// Lists the files that this process has open.
#ifdef __linux__
#define OPEN_FILES "/proc/self/fd"
#else
#define OPEN_FILES "/dev/fd"
#endif

enum { FIRST_OTHER_FILE = STDERR_FILENO + 1 };

// The parent can have files open that every program inherits.
static void close_inherited_files(void) {
#ifdef __linux__
    if (syscall(SYS_close_range, FIRST_OTHER_FILE, ~0U, 0) == 0)
        return;
#endif
    // This is macOS or an older kernel. Trying every number would take too long, because the limit
    // can be a billion. So that is only done if there is no list, and for the first million.
    DIR *list = opendir(OPEN_FILES);
    if (list) {
        const struct dirent *file = NULL;
        while ((file = readdir(list)) != NULL) {
            int number = (int)strtol(file->d_name, NULL, 10);
            if (number >= FIRST_OTHER_FILE && number != dirfd(list))
                close(number);
        }
        closedir(list);
        return;
    }
    for (int number = FIRST_OTHER_FILE; number < 1 << 20; number++)
        close(number);
}

// The module cannot open files anyway. This also holds if the runtime has a fault, and keeps the
// content of the memory out of core dumps.
static void drop_rights(void) {
    const struct rlimit none = {0, 0};
    setrlimit(RLIMIT_NOFILE, &none);
    setrlimit(RLIMIT_CORE, &none);
}

static void ignore_closed_pipe(void) {
    signal(SIGPIPE, SIG_IGN);
}

static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t changed = PTHREAD_COND_INITIALIZER;

static void lock_answer(void) {
    pthread_mutex_lock(&lock);
}

static void unlock_answer(void) {
    pthread_mutex_unlock(&lock);
}

static void wait_for_change(void) {
    pthread_cond_wait(&changed, &lock);
}

static void signal_change(void) {
    pthread_cond_signal(&changed);
}

static void run_module(void);

static void *module_thread(void *unused) {
    (void)unused;
    run_module();
    return NULL;
}

static bool start_module_thread(void) {
    pthread_t thread;
    pthread_attr_t attributes;
    return pthread_attr_init(&attributes) == 0 &&
           pthread_attr_setstacksize(&attributes, STACK_SIZE) == 0 &&
           pthread_create(&thread, &attributes, module_thread, NULL) == 0;
}

#endif

// --- frames ---

static void read_all(void *buffer, size_t length) {
    for (uint8_t *p = buffer; length;) {
        size_t got = read_some(p, length);
        if (!got)
            quit(EXIT_PARENT_GONE);
        p += got;
        length -= got;
    }
}

static void write_all(const void *buffer, size_t length) {
    for (const uint8_t *p = buffer; length;) {
        size_t sent = write_some(p, length < READ_MAX ? length : READ_MAX);
        if (!sent)
            quit(EXIT_PARENT_GONE);
        p += sent;
        length -= sent;
    }
}

static uint8_t *put_number(uint8_t *p, uint64_t number, int length) {
    for (int i = 0; i < length; i++)
        *p++ = (uint8_t)(number >> 8 * i);
    return p;
}

static uint64_t get_number(const uint8_t *p, int length) {
    uint64_t number = 0;
    for (int i = 0; i < length; i++)
        number |= (uint64_t)p[i] << 8 * i;
    return number;
}

static uint8_t *put_head(uint8_t *p, enum FrameKind kind, uint32_t length) {
    *p++ = (uint8_t)kind;
    return put_number(p, length, 4);
}

static uint32_t read_head(enum FrameKind kind) {
    uint8_t head[HEAD_LENGTH];
    read_all(head, sizeof head);
    if (head[0] != kind)
        quit(EXIT_BAD_FRAME);
    return (uint32_t)get_number(head + 1, 4);
}

static void read_start(void) {
    uint8_t payload[START_LENGTH_MAX] = {0};
    uint32_t length = read_head(FRAME_START);
    if (length < 2 || length > sizeof payload)
        quit(EXIT_BAD_FRAME);
    read_all(payload, length);
    start.version = (uint16_t)get_number(payload, 2);
    if (start.version != PROTOCOL_VERSION)
        return;
    if (length < START_LENGTH || length > START_LENGTH + 8 * PARAMETERS_MAX || length % 8)
        quit(EXIT_BAD_FRAME);
    start.job = payload[2];
    start.flags = payload[3];
    start.max_pages = (uint32_t)get_number(payload + 4, 4);
    start.size = get_number(payload + 8, 8);
    start.extension = get_number(payload + 16, 8);
    start.read_bytes = get_number(payload + 24, 8);
    start.requests = get_number(payload + 32, 8);
    start.parameters_length = length - START_LENGTH;
    memcpy(start.parameters, payload + START_LENGTH, start.parameters_length);
}

static void send_hello(enum HelloStatus status) {
    static const uint8_t digest[32] = {MODULE_SHA256};
    static const char version[] = FFMPEG_VERSION;
    uint8_t frame[HEAD_LENGTH + 8 + sizeof digest + sizeof version - 1];
    uint8_t *p = put_head(frame, FRAME_HELLO, sizeof frame - HEAD_LENGTH);
    p = put_number(p, PROTOCOL_VERSION, 2);
    p = put_number(p, status, 2);
    p = put_number(p, MODULE_PAGES, 4);
    memcpy(p, digest, sizeof digest);
    memcpy(p + sizeof digest, version, sizeof version - 1);
    write_all(frame, sizeof frame);
}

// Also runs in a signal handler.
static _Noreturn void send_end(enum TrapKind trap, int32_t code) {
    wasm_rt_memory_t *memory = w2c_guest_memory(&guest);
    uint8_t frame[HEAD_LENGTH + 12];
    uint8_t *p = put_head(frame, FRAME_END, sizeof frame - HEAD_LENGTH);
    p = put_number(p, trap, 1);
    p = put_number(p, growth_refused, 1);
    p = put_number(p, 0, 2);
    p = put_number(p, (uint32_t)code, 4);
    put_number(p, memory->pages, 4);
    write_all(frame, sizeof frame);
    quit(0);
}

// --- answers ---

// The answer to a read, on its way from the first thread to the second.
static struct {
    bool wanted, ready;
    uint32_t length;
    uint8_t bytes[READ_MAX];
} answer;

static _Noreturn void read_answers(void) {
    for (;;) {
        uint32_t length = read_head(FRAME_DATA);
        lock_answer();
        bool expected = answer.wanted && !answer.ready;
        unlock_answer();
        if (!expected || length > sizeof answer.bytes)
            quit(EXIT_BAD_FRAME);
        // The other thread does not look at the bytes before they are ready.
        read_all(answer.bytes, length);
        lock_answer();
        answer.length = length;
        answer.ready = true;
        signal_change();
        unlock_answer();
    }
}

// --- what the runtime and the module call ---

void on_trap(wasm_rt_trap_t trap) {
    if (!in_guest)
        abort(); // a fault of this program and not of the module
    in_guest = false;
    switch (trap) {
    case WASM_RT_TRAP_OOB:
        send_end(TRAP_MEMORY, 0);
    case WASM_RT_TRAP_EXHAUSTION:
        send_end(TRAP_DEPTH, 0);
    default:
        send_end(TRAP_OTHER, 0);
    }
}

void on_growth_refused(void) {
    growth_refused = true;
}

static uint8_t *guest_bytes(uint32_t pointer, uint32_t length) {
    wasm_rt_memory_t *memory = w2c_guest_memory(&guest);
    if ((uint64_t)pointer + length > memory->size)
        send_end(TRAP_MEMORY, 0);
    return memory->data + pointer;
}

u32 w2c_mediabox_read(struct w2c_mediabox *unused, u64 offset, u32 pointer, u32 length) {
    (void)unused;
    in_guest = false;
    uint8_t *to = guest_bytes(pointer, length);

    lock_answer();
    answer.wanted = true;
    unlock_answer();
    uint8_t frame[HEAD_LENGTH + 12];
    uint8_t *p = put_head(frame, FRAME_READ, sizeof frame - HEAD_LENGTH);
    p = put_number(p, offset, 8);
    put_number(p, length, 4);
    write_all(frame, sizeof frame);

    lock_answer();
    while (!answer.ready)
        wait_for_change();
    uint32_t got = answer.length;
    if (got > length)
        quit(EXIT_BAD_FRAME);
    memcpy(to, answer.bytes, got);
    answer.wanted = answer.ready = false;
    unlock_answer();
    in_guest = true;
    return got;
}

// The parent checks the length and the content.
static void send_output(enum FrameKind kind, u32 detail, u32 pointer, u32 length) {
    in_guest = false;
    const uint8_t *bytes = guest_bytes(pointer, length);
    uint8_t head[HEAD_LENGTH + 1];
    uint8_t *p = put_head(head, kind, length + 1);
    *p = detail < UINT8_MAX ? (uint8_t)detail : UINT8_MAX;
    write_all(head, sizeof head);
    write_all(bytes, length);
    in_guest = true;
}

u32 w2c_mediabox_record(struct w2c_mediabox *unused, u32 kind, u32 pointer, u32 length) {
    (void)unused;
    send_output(FRAME_RECORD, kind, pointer, length);
    return 0;
}

void w2c_mediabox_warn(struct w2c_mediabox *unused, u32 level, u32 pointer, u32 length) {
    (void)unused;
    send_output(FRAME_WARN, level, pointer, length);
}

// --- the run ---

static enum HelloStatus make_guest(void) {
    if (start.version != PROTOCOL_VERSION)
        return HELLO_OTHER;
    if (start.max_pages < MODULE_PAGES)
        return HELLO_LIMIT_TOO_LOW;
    // The runtime aborts if it does not get this.
    if (!can_reserve_memory())
        return HELLO_NO_ADDRESS_SPACE;
    wasm_rt_init();
    wasm2c_guest_instantiate(&guest, NULL);
    wasm_rt_memory_t *memory = w2c_guest_memory(&guest);
    if (start.max_pages < memory->max_pages)
        memory->max_pages = start.max_pages;
    drop_rights();
    return HELLO_READY;
}

static void run_module(void) {
    enum HelloStatus status = make_guest();
    send_hello(status);
    if (status != HELLO_READY || !start.job)
        send_end(TRAP_NONE, 0);
    in_guest = true;
    w2c_guest_0x5Finitialize(&guest);
    if (start.parameters_length) {
        uint32_t pointer = w2c_guest_parameters(&guest);
        in_guest = false;
        // Both the frame and the memory of a module are little-endian.
        memcpy(guest_bytes(pointer, start.parameters_length), start.parameters,
               start.parameters_length);
        in_guest = true;
    }
    int32_t code = (int32_t)w2c_guest_run(&guest, start.job, start.flags, start.size,
                                          start.extension, start.read_bytes, start.requests);
    in_guest = false;
    send_end(TRAP_NONE, code);
}

int main(void) {
    close_inherited_files();
    ignore_closed_pipe();
    read_start();
    if (!start_module_thread()) {
        send_hello(HELLO_OTHER);
        send_end(TRAP_NONE, 0);
    }
    read_answers();
}
