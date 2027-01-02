// Fuzzes host/main.c, the native program. For each input, a new process runs it with pipes as its
// standard input and output, and this file is its parent. The module in it is the one of
// internal/testbed, which reads a list of commands. So the input also chooses what the module does.
//
// An input starts with a byte of flags. The rest is what the parent writes: the frame that starts
// the run, and then the answers. The parent sends each answer when the program has asked for one.
//
// The timer of the fuzzer interrupts system calls, so all that wait are repeated.
#define _GNU_SOURCE // for TEMP_FAILURE_RETRY
#include <errno.h>
#include <poll.h>
#include <pthread.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/resource.h>
#include <sys/wait.h>
#include <unistd.h>

enum {
    SEND_EARLY = 1,  // does not wait for the requests
    CLOSE_EARLY = 2, // closes the input behind the last frame, and not when the program wants more
    FILL_LAST = 4,   // sends zeros behind the input until its last frame is as long as it says
};

enum { EXIT_PARENT_GONE = 3, EXIT_BAD_FRAME = 4 };

enum {
    PROTOCOL_VERSION = 4,
    HEAD_LENGTH = 5,
    ANSWER_MAX = 256 << 10,
    START_LENGTH = 40, // without its parameters
    PARAMETERS_MAX = 32,
    FILL_MAX = 1 << 20,
    OUTPUT_MAX = 1 << 20,   // after that the parent ends, because the module can write for ever
    SILENCE_MAX_MS = 50,    // the same, because it can compute for ever
    BLOCKED_MAX_MS = 10000, // how long a thread may wait although its answer was sent
};

// --- the process with the program ---
//
// The Makefile gives these functions to main.c in place of those without "host_".

int host_main(void);

static struct {
    _Atomic bool fault;  // a sanitizer has found something, or the program has called abort()
    _Atomic int blocked; // how many threads wait for the other one
    uint8_t counters[];
} *shared;

// Each byte counts how often a part of main.c ran. The process has a copy, and gives it back.
extern uint8_t counters_start[] __asm__("__start___sancov_cntrs");
extern uint8_t counters_stop[] __asm__("__stop___sancov_cntrs");

// The sanitizers call these before they write their report. That takes a while, and the other
// thread could end the program before the exit code says that there was a fault.
void __asan_on_error(void) {
    shared->fault = true;
}

void __ubsan_on_report(void) {
    shared->fault = true;
}

void __tsan_on_report(void *report) {
    (void)report;
    shared->fault = true;
}

_Noreturn void host_abort(void) {
    shared->fault = true;
    abort();
}

// Only the build that measures the coverage has this.
int __llvm_profile_write_file(void) __attribute__((weak));

// Both threads can end the program at the same time. The second one waits here for its end.
_Noreturn void host__exit(int code) {
    static pthread_mutex_t ending = PTHREAD_MUTEX_INITIALIZER;
    pthread_mutex_lock(&ending);
    while (shared->fault)
        pause(); // until the other thread has written its report, which ends the program
    memcpy(shared->counters, counters_start, counters_stop - counters_start);
    if (__llvm_profile_write_file)
        __llvm_profile_write_file();
    _exit(code);
}

// Without open files, a sanitizer could not say where a fault is.
int host_setrlimit(int resource, const struct rlimit *limit) {
    (void)resource, (void)limit;
    return 0;
}

// Relaxed, because ThreadSanitizer would otherwise take this for an order between the threads.
static void count_blocked(int change) {
    atomic_fetch_add_explicit(&shared->blocked, change, memory_order_relaxed);
}

int host_pthread_mutex_lock(pthread_mutex_t *mutex) {
    count_blocked(1);
    int err = pthread_mutex_lock(mutex);
    count_blocked(-1);
    return err;
}

int host_pthread_cond_wait(pthread_cond_t *condition, pthread_mutex_t *mutex) {
    count_blocked(1);
    int err = pthread_cond_wait(condition, mutex);
    count_blocked(-1);
    return err;
}

// --- the parent ---

typedef struct Parent {
    int to, from; // the pipes, to is -1 when it was closed
    const uint8_t *next, *end;
    bool fill;
    bool wrong;    // a frame was sent that the program must not take
    bool early;    // one was sent before it asked, so it may refuse it
    bool answered; // it has what it asked for, and did not write anything since
} Parent;

static _Noreturn void fault(const char *text, int number) {
    fprintf(stderr, "FAULT: %s: %d\n", text, number);
    abort();
}

static uint32_t get_number(const uint8_t *p) {
    return p[0] | p[1] << 8 | p[2] << 16 | (uint32_t)p[3] << 24;
}

static uint32_t get_length(const uint8_t *head) {
    return get_number(head + 1);
}

static void close_input(Parent *parent) {
    if (parent->to >= 0)
        close(parent->to);
    parent->to = -1;
}

// The program may have ended, so that is no fault here.
static void send_bytes(const Parent *parent, const uint8_t *bytes, size_t length) {
    while (length) {
        ssize_t sent = TEMP_FAILURE_RETRY(write(parent->to, bytes, length));
        if (sent <= 0)
            return;
        bytes += sent;
        length -= sent;
    }
}

// Sends the next frame, or what there is of it. True if it was whole.
static bool send_frame(Parent *parent) {
    static const uint8_t zeros[FILL_MAX];
    size_t rest = parent->end - parent->next;
    if (parent->to < 0 || !rest)
        return false;
    // Without a whole head, the length is not known, and nothing can be missing.
    bool has_head = rest >= HEAD_LENGTH;
    size_t wanted = has_head ? HEAD_LENGTH + (size_t)get_length(parent->next) : rest;
    size_t length = wanted < rest ? wanted : rest;
    send_bytes(parent, parent->next, length);
    parent->next += length;
    size_t missing = wanted - length;
    if (parent->fill && missing <= FILL_MAX) {
        send_bytes(parent, zeros, missing);
        missing = 0;
    }
    return has_head && !missing;
}

static void send_start(Parent *parent) {
    const uint8_t *head = parent->next;
    size_t rest = parent->end - parent->next;
    if (rest >= HEAD_LENGTH) {
        uint32_t length = get_length(head);
        // A second byte that is not there can be filled with a zero.
        bool ends_early = rest == HEAD_LENGTH + 1 && parent->fill;
        bool same_version = rest > HEAD_LENGTH && head[5] == PROTOCOL_VERSION &&
                            (ends_early || (rest > HEAD_LENGTH + 1 && !head[6]));
        parent->wrong =
            head[0] != 'S' || length < 2 || length > 1024 ||
            (same_version &&
             (length < START_LENGTH || length > START_LENGTH + 8 * PARAMETERS_MAX || length % 8));
    }
    send_frame(parent);
}

static void send_answer(Parent *parent, uint32_t asked) {
    const uint8_t *head = parent->next;
    uint32_t most = asked < ANSWER_MAX ? asked : ANSWER_MAX;
    if (parent->end - parent->next >= HEAD_LENGTH && (head[0] != 'D' || get_length(head) > most))
        parent->wrong = true;
    parent->answered = send_frame(parent) && !parent->wrong;
}

// False at the end of the output. An output that takes too long only loses its input.
static bool receive(Parent *parent, uint8_t *bytes, size_t length) {
    static size_t total;
    if (!bytes) {
        total = 0;
        return true;
    }
    while (length) {
        struct pollfd ready = {.fd = parent->from, .events = POLLIN};
        for (int waited = 0;
             parent->to >= 0 && TEMP_FAILURE_RETRY(poll(&ready, 1, SILENCE_MAX_MS)) == 0;
             waited += SILENCE_MAX_MS) {
            // A busy computer can be slow to run the thread that takes the answer.
            if (!parent->answered || !shared->blocked)
                close_input(parent);
            else if (waited > BLOCKED_MAX_MS)
                fault("the program waits for an answer that it has", 0);
        }
        ssize_t got = TEMP_FAILURE_RETRY(read(parent->from, bytes, length));
        if (got <= 0)
            return false;
        bytes += got;
        length -= got;
        total += got;
        if (total > OUTPUT_MAX)
            close_input(parent);
    }
    return true;
}

// Answers each request, and gives the kind of the last whole frame.
static uint8_t talk(Parent *parent, uint8_t flags) {
    uint8_t last = 0;
    uint8_t head[HEAD_LENGTH];
    receive(parent, NULL, 0);
    send_start(parent);
    while (flags & SEND_EARLY && parent->next < parent->end) {
        parent->early = true;
        send_frame(parent);
    }
    for (;;) {
        if (flags & CLOSE_EARLY && parent->next == parent->end)
            close_input(parent);
        if (!receive(parent, head, sizeof head))
            return last;
        parent->answered = false;
        uint32_t length = get_length(head);
        uint8_t payload[4096];
        bool fits = false;
        switch (head[0]) {
        case 'H':
            fits = !last && length >= 40 && length <= 72;
            break;
        case 'R':
        case 'E':
            fits = last && length == 12;
            break;
        case 'O':
        case 'W':
            fits = last && length;
            break;
        }
        if (!fits || last == 'E')
            fault("the program wrote a frame that is wrong here", head[0]);
        while (length) {
            uint32_t part = length < sizeof payload ? length : sizeof payload;
            if (!receive(parent, payload, part))
                return last;
            length -= part;
        }
        last = head[0];
        if (last != 'R')
            continue;
        if (parent->next == parent->end)
            close_input(parent);
        else // behind the offset, a request has the length that it asks for
            send_answer(parent, get_number(payload + 8));
    }
}

int LLVMFuzzerInitialize(int *argc, char ***argv) {
    (void)argc, (void)argv;
    signal(SIGPIPE, SIG_IGN);
    shared = mmap(NULL, sizeof *shared + (counters_stop - counters_start), PROT_READ | PROT_WRITE,
                  MAP_SHARED | MAP_ANONYMOUS, -1, 0);
    if (shared == MAP_FAILED)
        abort();
    return 0;
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
    if (!size)
        return -1;
    int input[2], output[2];
    if (pipe(input) || pipe(output))
        abort();
    shared->fault = false;
    shared->blocked = 0;
    pid_t process = fork();
    if (process < 0)
        abort();
    if (!process) {
        // The program closes the other files. If it did not, it would not see the end of its input.
        dup2(input[0], STDIN_FILENO);
        dup2(output[1], STDOUT_FILENO);
        host_main();
        abort();
    }
    close(input[0]);
    close(output[1]);

    Parent parent = {.to = input[1],
                     .from = output[0],
                     .next = data + 1,
                     .end = data + size,
                     .fill = data[0] & FILL_LAST};
    uint8_t last = talk(&parent, data[0]);
    bool closed = parent.to < 0;
    // If the program still runs without its output, the time limit of the fuzzer ends the test.
    int status = 0;
    if (TEMP_FAILURE_RETRY(waitpid(process, &status, 0)) != process)
        abort();
    close_input(&parent);
    close(parent.from);
    memcpy(counters_start, shared->counters, counters_stop - counters_start);

    if (shared->fault)
        fault("the log has a report from the program", status);
    if (!WIFEXITED(status))
        fault("a signal ended the program", WTERMSIG(status));
    int code = WEXITSTATUS(status);
    bool allowed = code == 0 ? last == 'E' && !parent.wrong
                   : code == EXIT_PARENT_GONE
                       ? closed
                       : code == EXIT_BAD_FRAME && (parent.wrong || parent.early);
    if (!allowed)
        fault("the program ended with the wrong code", code);
    return 0;
}
