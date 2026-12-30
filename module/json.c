// Builds the records that are JSON.
#include <inttypes.h>
#include <stdarg.h>
#include <stdio.h>
#include <string.h>

#include <libavutil/error.h>

#include "mediabox.h"

static struct {
    char text[RECORD_MAX];
    size_t length;
    bool full;
} json;

static void append(const char *text, size_t length) {
    if (length > sizeof json.text - json.length) {
        json.full = true;
        return;
    }
    memcpy(json.text + json.length, text, length);
    json.length += length;
}

__attribute__((format(printf, 1, 2))) static void append_format(const char *format, ...) {
    char text[128];
    va_list args;
    va_start(args, format);
    int length = vsnprintf(text, sizeof text, format, args);
    va_end(args);
    append(text, FFMIN((size_t)length, sizeof text - 1));
}

static void separate(const char *key) {
    char last = json.length ? json.text[json.length - 1] : '{';
    if (last != '{' && last != '[')
        append(",", 1);
    if (key)
        append_format("\"%s\":", key);
}

void json_open(const char *key, char bracket) {
    separate(key);
    append(&bracket, 1);
}

void json_close(char bracket) {
    append(&bracket, 1);
}

void json_begin(void) {
    json.length = 0;
    json.full = false;
    append("{", 1);
}

void json_int(const char *key, int64_t value) {
    separate(key);
    append_format("%" PRId64, value);
}

void json_bool(const char *key, bool value) {
    separate(key);
    append_format("%s", value ? "true" : "false");
}

void json_ratio(const char *key, AVRational value) {
    separate(key);
    append_format("[%d,%d]", value.num, value.den);
}

static bool is_letter_or_digit(char c) {
    return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9');
}

void json_name(const char *key, const char *value) {
    size_t length = value ? strlen(value) : 0;
    if (length < 1 || length > 96 || !is_letter_or_digit(value[0]))
        return;
    for (size_t i = 0; i < length; i++)
        if (!is_letter_or_digit(value[i]) && !strchr(" ._,:+()/-", value[i]))
            return;
    separate(key);
    append_format("\"%s\"", value);
}

// Gives the length of the UTF-8 character at p, or 0 if there is none. A NUL ends the text, so
// nothing behind it is read.
static size_t character_length(const uint8_t *p) {
    if (p[0] < 0x80)
        return 1;
    size_t length = p[0] >= 0xf0 ? 4 : p[0] >= 0xe0 ? 3 : 2;
    if (p[0] < 0xc2 || p[0] > 0xf4)
        return 0;
    for (size_t i = 1; i < length; i++)
        if ((p[i] & 0xc0) != 0x80)
            return 0;
    bool overlong = (p[0] == 0xe0 && p[1] < 0xa0) || (p[0] == 0xf0 && p[1] < 0x90);
    bool surrogate = p[0] == 0xed && p[1] > 0x9f;
    bool too_large = p[0] == 0xf4 && p[1] > 0x8f;
    return overlong || surrogate || too_large ? 0 : length;
}

bool json_text(const char *value, size_t max) {
    static const char replacement[] = "\xef\xbf\xbd";
    bool unchanged = true;
    size_t used = 0;
    separate(NULL);
    append("\"", 1);
    for (const uint8_t *p = (const uint8_t *)value; *p;) {
        size_t length = character_length(p);
        const char *character = length ? (const char *)p : replacement;
        size_t added = length ? length : sizeof replacement - 1;
        if (used + added > max) {
            unchanged = false;
            break;
        }
        if (!length)
            unchanged = false;
        if (*p < 0x20 || *p == '"' || *p == '\\')
            append_format("\\u%04x", *p);
        else
            append(character, added);
        used += added;
        p += length ? length : 1;
    }
    append("\"", 1);
    return unchanged;
}

size_t json_length(void) {
    return json.length;
}

int json_send(enum RecordKind kind) {
    append("}", 1);
    if (json.full)
        return AVERROR_BUG;
    return mediabox_record(kind, json.text, (int32_t)json.length) < 0 ? AVERROR_EXIT : 0;
}

uint8_t *json_buffer(void) {
    return (uint8_t *)json.text;
}
