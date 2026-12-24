#include "verify.h"

#include <stdlib.h>
#include <string.h>

// mldsa-native as shipped with ESP-IDF, compiled into this file
#define MLD_CONFIG_PARAMETER_SET 44
#define MLD_CONFIG_NAMESPACE_PREFIX mldsa44
#define MLD_CONFIG_REDUCE_RAM
#define MLD_CONFIG_SERIAL_FIPS202_ONLY
#define MLD_CONFIG_NO_RANDOMIZED_API
#define MLD_CONFIG_NO_SUPERCOP
#define MLD_CONFIG_MONOBUILD_KEEP_SHARED_HEADERS
#define MLD_CONFIG_EXTERNAL_API_QUALIFIER static
#define MLD_CONFIG_INTERNAL_API_QUALIFIER static
#define MLD_CONFIG_CUSTOM_ALLOC_FREE // ~22 KB, too much for our stacks
#define MLD_CUSTOM_ALLOC(v, T, N) T *v = aligned_alloc(MLD_DEFAULT_ALIGN, MLD_ALIGN_UP(sizeof(T) * (N)))
#define MLD_CUSTOM_FREE(v, T, N) free(v)
#include "mldsa_native.c"
#define MLD_NAMESPACE(s) mldsa44_##s // it cleans up this one

struct verify {
    const uint8_t *pk;
    mld_shake256ctx mu;
};

struct verify *verify_begin(const uint8_t pk[PUBKEY_LEN], const char *context)
{
    struct verify *v = malloc(sizeof *v);
    if (!v)
        return NULL;
    // mu = SHAKE256(SHAKE256(pk, 64) | 0 | len(context) | context | message, 64)
    uint8_t tr[64], prefix[2] = {0, strlen(context)};
    v->pk = pk;
    mld_shake256(tr, sizeof tr, pk, PUBKEY_LEN);
    mld_shake256_init(&v->mu);
    mld_shake256_absorb(&v->mu, tr, sizeof tr);
    mld_shake256_absorb(&v->mu, prefix, sizeof prefix);
    mld_shake256_absorb(&v->mu, (const uint8_t *)context, prefix[1]);
    return v;
}

void verify_update(struct verify *v, const void *data, size_t n)
{
    mld_shake256_absorb(&v->mu, data, n);
}

bool verify_end(struct verify *v, const uint8_t sig[SIG_LEN])
{
    uint8_t mu[64];
    mld_shake256_finalize(&v->mu);
    mld_shake256_squeeze(mu, sizeof mu, &v->mu);
    int r = mldsa44_verify_extmu(sig, SIG_LEN, mu, v->pk);
    free(v);
    return r == 0;
}
