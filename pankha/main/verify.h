// ML-DSA-44 (FIPS 204) verification of a message that arrives in pieces.
#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define SIG_LEN 2420
#define PUBKEY_LEN 1312

struct verify;

struct verify *verify_begin(const uint8_t pk[PUBKEY_LEN], const char *context); // NULL: no memory
void verify_update(struct verify *v, const void *data, size_t n);
bool verify_end(struct verify *v, const uint8_t sig[SIG_LEN]); // frees v
