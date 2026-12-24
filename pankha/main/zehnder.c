#include "zehnder.h"

#include <stdio.h>
#include <string.h>

#include "esp_random.h"
#include "esp_timer.h"
#include "radio.h"

#define LINK_NET 0xa55a5aa5 // where unpaired devices meet
#define TTL 250
#define REPLY_MS 1000
#define TRIES 5

enum { TYPE_FAN = 0x01, TYPE_REMOTE = 0x03, TYPE_UNPAIRED = 0x04 };

enum {
    SET_PERCENT = 0x01,  // percent
    SET_SPEED = 0x02,    // speed
    SET_TIMER = 0x03,    // speed, minutes
    JOIN_REQUEST = 0x04, // network
    SET_ACK = 0x05,
    JOIN_OPEN = 0x06,    // network
    SETTINGS = 0x07,     // speed, percent, whether a timer runs, 0x0d
    LINKED = 0x0b,
    HELLO = 0x0c,        // network
    JOINED = 0x0d,
    QUERY = 0x10,
};

struct frame {
    uint8_t to_type, to_id, from_type, from_id, ttl, cmd, nargs, args[9];
};
_Static_assert(sizeof(struct frame) == FRAME_LEN, "frame size");

static struct pairing us;

static struct trace {
    int64_t us;
    char dir;
    uint8_t data[FRAME_LEN];
} trace[48];
static unsigned ntrace;

static void record(char dir, const void *f)
{
    struct trace *t = &trace[ntrace++ % 48];
    t->us = esp_timer_get_time();
    t->dir = dir;
    memcpy(t->data, f, FRAME_LEN);
}

size_t zehnder_trace(char *buf, size_t n)
{
    size_t len = 0;
    buf[0] = 0;
    for (unsigned i = ntrace > 48 ? ntrace - 48 : 0; i < ntrace && len + 64 < n; i++) {
        struct trace *t = &trace[i % 48];
        len += snprintf(buf + len, n - len, "%10.3f %c", t->us / 1e6, t->dir);
        for (int j = 0; j < FRAME_LEN; j++)
            len += snprintf(buf + len, n - len, " %02x", t->data[j]);
        len += snprintf(buf + len, n - len, "\n");
    }
    return len;
}

static bool send(uint8_t to_type, uint8_t to_id, uint8_t cmd, const void *args, uint8_t nargs)
{
    struct frame f = {to_type, to_id, TYPE_REMOTE, us.me, TTL, cmd, nargs, {0}};
    if (nargs)
        memcpy(f.args, args, nargs);
    bool ok = radio_send((uint8_t *)&f);
    record(ok ? '>' : '!', &f);
    return ok;
}

static bool recv(struct frame *f, int timeout_ms)
{
    if (!radio_recv((uint8_t *)f, timeout_ms))
        return false;
    record('<', f);
    return true;
}

// The fan repeats a reply ~10 times in 250 ms, counting down ttl. Let that pass,
// or we'd take it for the answer to the next question.
static void wait_quiet(void)
{
    struct frame f;
    for (int i = 0; i < 40 && recv(&f, 60); i++)
        ;
}

// Sends until the fan answers with want, addressed to to_type/to_id.
static bool ask(uint8_t dst_type, uint8_t dst, uint8_t cmd, const void *args, uint8_t nargs,
                uint8_t want, uint8_t to_type, uint8_t to_id, struct frame *f, int tries)
{
    while (tries--) {
        wait_quiet();
        send(dst_type, dst, cmd, args, nargs);
        int64_t end = esp_timer_get_time() + REPLY_MS * 1000;
        for (int64_t left; (left = end - esp_timer_get_time()) > 0;) {
            if (recv(f, left / 1000) && f->cmd == want && f->from_type == TYPE_FAN &&
                (want == JOIN_OPEN ||
                 (f->from_id == us.fan && f->to_type == to_type && f->to_id == to_id)))
                return true;
        }
    }
    return false;
}

static bool ask_settings(uint8_t cmd, const void *args, uint8_t nargs, struct fan_state *s,
                         int tries)
{
    struct frame f;
    if (!ask(TYPE_FAN, us.fan, cmd, args, nargs, SETTINGS, TYPE_REMOTE, us.me, &f, tries))
        return false;
    *s = (struct fan_state){f.args[0], f.args[1], f.args[2]};
    return true;
}

void zehnder_use(const struct pairing *p)
{
    us = *p;
    radio_set_address(us.net);
}

bool zehnder_query(struct fan_state *s)
{
    return ask_settings(QUERY, NULL, 0, s, TRIES);
}

static bool set(uint8_t cmd, const void *args, uint8_t nargs, struct fan_state *s,
                const uint8_t *got, uint8_t want)
{
    for (int i = 0; i < TRIES; i++) {
        if (!ask_settings(cmd, args, nargs, s, 1))
            continue;
        send(TYPE_FAN, us.fan, SET_ACK, (uint8_t[]){0x54, 0x03, 0x20}, 3);
        if (*got == want)
            return true;
    }
    return false;
}

bool zehnder_set(uint8_t speed, uint8_t timer, struct fan_state *s)
{
    uint8_t args[] = {speed, timer};
    return set(timer ? SET_TIMER : SET_SPEED, args, timer ? 2 : 1, s, &s->speed, speed);
}

bool zehnder_set_percent(uint8_t percent, struct fan_state *s)
{
    return set(SET_PERCENT, &percent, 1, s, &s->percent, percent);
}

bool zehnder_overhear(int timeout_ms)
{
    struct frame f;
    return recv(&f, timeout_ms) && !(f.to_type == TYPE_REMOTE && f.to_id == us.me);
}

// The fan answers for a minute after its power comes on.
bool zehnder_pair(struct pairing *p, int tries)
{
    struct pairing old = us;
    uint32_t net = LINK_NET;
    struct frame f;

    us = (struct pairing){.net = LINK_NET, .me = 1 + esp_random() % 0xfe};
    radio_set_address(LINK_NET);
    if (!ask(TYPE_UNPAIRED, 0, HELLO, &net, 4, JOIN_OPEN, 0, 0, &f, tries))
        goto fail;
    memcpy(&us.net, f.args, 4);
    us.fan = f.from_id;
    radio_set_address(us.net);
    if (!ask(TYPE_FAN, us.fan, JOIN_REQUEST, &us.net, 4, LINKED, TYPE_REMOTE, us.me, &f, 10) ||
        !ask(TYPE_FAN, us.fan, LINKED, NULL, 0, JOINED, TYPE_FAN, us.fan, &f, 10))
        goto fail;
    *p = us;
    return true;
fail:
    us = old;
    radio_set_address(us.net);
    return false;
}
