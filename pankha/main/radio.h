// nRF905 radio, set up the way Zehnder uses it: 868.4 MHz, 16-byte frames.
#pragma once
#include <stdbool.h>
#include <stdint.h>

#define FRAME_LEN 16

bool radio_init(void);                 // false: the chip doesn't answer
bool radio_set_address(uint32_t addr); // network to send to and listen on
bool radio_send(const uint8_t frame[FRAME_LEN]); // then listens again
bool radio_recv(uint8_t frame[FRAME_LEN], int timeout_ms);

// Waits, without using the radio, until there may be a frame; at most max_ms. For one task.
void radio_idle(int max_ms);

// Whether the DR wire is there, as of the last frame sent.
bool radio_wired(void);
