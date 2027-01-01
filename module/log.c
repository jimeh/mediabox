// Hands FFmpeg's warnings to the host. Its message is a constant format string and arguments. The
// arguments can contain text of the file, so only the format string is given away.
#include <string.h>

#include <libavutil/log.h>

#include "mediabox.h"

enum {
    TEXT_MAX = 200,
    TEMPLATES_MAX = 64,
    REPEATS_MAX = 256, // a damaged file can cause the same warning for each packet
};

// The linker puts the constants first, from this address on, and then what can be written, in the
// order of the object files. This one is the first, so the constants end before writable.
extern const char __global_base[]; // NOLINT(bugprone-reserved-identifier)
__attribute__((used)) static char writable[4] = "end";

static bool is_constant(const char *text) {
    return text >= __global_base && text < writable;
}

// Copies the printable start of a constant text.
static size_t copy_text(char *to, const char *text) {
    size_t length = 0;
    while (length < TEXT_MAX && text[length] >= ' ' && text[length] <= '~') {
        to[length] = text[length];
        length++;
    }
    return length;
}

static void send(int level, const char *component, const char *template) {
    char message[2 * TEXT_MAX + 1];
    size_t length = copy_text(message, component);
    message[length++] = 0;
    size_t start = length;
    length += copy_text(message + length, template);
    if (length > start)
        mediabox_warn(level, message, (int32_t)length);
}

static bool repeats_too_often(const char *template) {
    static struct {
        const char *template;
        int count;
    } seen[TEMPLATES_MAX];
    for (int i = 0; i < TEMPLATES_MAX; i++) {
        if (!seen[i].template)
            seen[i].template = template;
        if (seen[i].template == template)
            return ++seen[i].count > REPEATS_MAX;
    }
    return true;
}

static bool ended_early;

bool log_ended_early(void) {
    return ended_early;
}

static void on_message(void *context, int level, const char *format, va_list args) {
    static const char early[] = "File ended prematurely";
    (void)args;
    ended_early |= is_constant(format) && !strncmp(format, early, sizeof early - 1);
    level &= 0xff; // the rest is a colour
    if (level > AV_LOG_WARNING || !is_constant(format) || !strcmp(format, "%s") ||
        repeats_too_often(format))
        return;
    const AVClass *class = context ? *(const AVClass **)context : NULL;
    const char *component = NULL;
    if (class)
        component = class->item_name ? class->item_name(context) : class->class_name;
    if (!component || !is_constant(component))
        component = "FFmpeg";
    send(level, component, format);
}

void log_start(void) {
    av_log_set_level(AV_LOG_WARNING);
    av_log_set_callback(on_message);
}

void log_read_error(int err) {
    if (err == AVERROR(ENOMEM))
        log_warning("A packet is damaged or too large for the memory, so some facts are unknown");
}

void log_warning(const char *text) {
    if (!repeats_too_often(text))
        send(AV_LOG_WARNING, "mediabox", text);
}
