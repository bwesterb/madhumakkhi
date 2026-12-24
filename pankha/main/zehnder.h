// Zehnder's RF protocol, as a remote control. Not thread-safe.
#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

struct pairing {
    uint32_t net;
    uint8_t me, fan; // device IDs
};

struct fan_state {
    uint8_t speed;   // 1-4, 0: set by percentage
    uint8_t percent; // of full power
    bool timer;      // running? The fan doesn't say for how long
};

void zehnder_use(const struct pairing *p);
bool zehnder_pair(struct pairing *p, int tries); // ~1 s per try
bool zehnder_query(struct fan_state *s);
bool zehnder_set(uint8_t speed, uint8_t timer, struct fan_state *s); // true: the fan confirmed it
bool zehnder_set_percent(uint8_t percent, struct fan_state *s);
bool zehnder_overhear(int timeout_ms); // true: someone else's frame passed by
size_t zehnder_trace(char *buf, size_t n); // the last frames, as text
