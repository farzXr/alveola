/*
 * alveola_pki — см. include/alveola_pki.h.
 */
#include "alveola_pki.h"

#include <stdio.h>
#include <string.h>

#include "mbedtls/bignum.h"
#include "mbedtls/error.h"
#include "mbedtls/md.h"
#include "mbedtls/oid.h"
#include "mbedtls/rsa.h"
#include "mbedtls/x509_crt.h"
#include "mbedtls/x509_csr.h"

int alveola_pki_rsa_generate(mbedtls_pk_context *pk, unsigned int bits, alveola_rng_t f_rng, void *p_rng)
{
    int ret = mbedtls_pk_setup(pk, mbedtls_pk_info_from_type(MBEDTLS_PK_RSA));
    if (ret != 0) {
        return ret;
    }
    return mbedtls_rsa_gen_key(mbedtls_pk_rsa(*pk), f_rng, p_rng, bits, 65537);
}

int alveola_pki_csr_pem(mbedtls_pk_context *pk, const char *cn, char *buf, size_t size,
                        alveola_rng_t f_rng, void *p_rng)
{
    char subject[96];
    if (snprintf(subject, sizeof subject, "CN=%s", cn) >= (int)sizeof subject) {
        return MBEDTLS_ERR_X509_BUFFER_TOO_SMALL;
    }
    mbedtls_x509write_csr csr;
    mbedtls_x509write_csr_init(&csr);
    mbedtls_x509write_csr_set_md_alg(&csr, MBEDTLS_MD_SHA256);
    mbedtls_x509write_csr_set_key(&csr, pk);
    /* Ни назначения ключа, ни альтернативных имён: профиль задаёт центр
     * (deploy/step-ca/device.tpl), а запрос с расширениями точка входа
     * отклоняет (код extensions-not-allowed). */
    int ret = mbedtls_x509write_csr_set_subject_name(&csr, subject);
    if (ret == 0) {
        ret = mbedtls_x509write_csr_pem(&csr, (unsigned char *)buf, size, f_rng, p_rng);
    }
    mbedtls_x509write_csr_free(&csr);
    return ret;
}

int alveola_pki_key_pem(mbedtls_pk_context *pk, char *buf, size_t size)
{
    return mbedtls_pk_write_key_pem(pk, (unsigned char *)buf, size);
}

int alveola_pki_key_load(mbedtls_pk_context *pk, const char *pem, alveola_rng_t f_rng, void *p_rng)
{
    return mbedtls_pk_parse_key(pk, (const unsigned char *)pem, strlen(pem) + 1, NULL, 0, f_rng, p_rng);
}

/* leaf разбирает цепочку и оставляет листовой сертификат первым. */
static int leaf(mbedtls_x509_crt *crt, const char *chain_pem)
{
    mbedtls_x509_crt_init(crt);
    int ret = mbedtls_x509_crt_parse(crt, (const unsigned char *)chain_pem, strlen(chain_pem) + 1);
    if (ret > 0) {
        /* Часть сертификатов цепочки не разобрана: цепочка повреждена. */
        ret = MBEDTLS_ERR_X509_INVALID_FORMAT;
    }
    if (ret != 0) {
        mbedtls_x509_crt_free(crt);
    }
    return ret;
}

int alveola_pki_cert_cn(const char *chain_pem, char *cn, size_t size)
{
    mbedtls_x509_crt crt;
    int ret = leaf(&crt, chain_pem);
    if (ret != 0) {
        return ret;
    }
    ret = MBEDTLS_ERR_X509_INVALID_NAME;
    for (const mbedtls_x509_name *n = &crt.subject; n != NULL; n = n->next) {
        if (MBEDTLS_OID_CMP(MBEDTLS_OID_AT_CN, &n->oid) == 0) {
            if (n->val.len + 1 > size) {
                ret = MBEDTLS_ERR_X509_BUFFER_TOO_SMALL;
                break;
            }
            memcpy(cn, n->val.p, n->val.len);
            cn[n->val.len] = '\0';
            ret = 0;
            break;
        }
    }
    mbedtls_x509_crt_free(&crt);
    return ret;
}

int alveola_pki_cert_matches(const char *chain_pem, const mbedtls_pk_context *pk)
{
    mbedtls_x509_crt crt;
    int ret = leaf(&crt, chain_pem);
    if (ret != 0) {
        return ret;
    }
    /* Совпадение открытых частей: сравниваются SubjectPublicKeyInfo в DER. */
    unsigned char a[1024], b[1024];
    int la = mbedtls_pk_write_pubkey_der((mbedtls_pk_context *)&crt.pk, a, sizeof a);
    int lb = mbedtls_pk_write_pubkey_der((mbedtls_pk_context *)pk, b, sizeof b);
    mbedtls_x509_crt_free(&crt);
    if (la < 0) {
        return la;
    }
    if (lb < 0) {
        return lb;
    }
    /* mbedtls_pk_write_pubkey_der пишет в конец буфера. */
    return la == lb && memcmp(a + sizeof a - (size_t)la, b + sizeof b - (size_t)lb, (size_t)la) == 0;
}

int alveola_pki_ds_operands(const mbedtls_pk_context *pk, uint32_t *y, uint32_t *m, uint32_t *rb,
                            uint32_t *m_prime, size_t words)
{
    if (mbedtls_pk_get_type(pk) != MBEDTLS_PK_RSA || mbedtls_pk_get_bitlen(pk) != words * 32) {
        return MBEDTLS_ERR_PK_BAD_INPUT_DATA;
    }
    mbedtls_rsa_context *rsa = mbedtls_pk_rsa(*pk);
    mbedtls_mpi n, d, r, two32, inv;
    mbedtls_mpi_init(&n);
    mbedtls_mpi_init(&d);
    mbedtls_mpi_init(&r);
    mbedtls_mpi_init(&two32);
    mbedtls_mpi_init(&inv);
    int ret = mbedtls_rsa_export(rsa, &n, NULL, NULL, &d, NULL);
    /* Слова — младшее первым; на Xtensa, RISC-V, x86 и ARM порядок байт в
     * слове тоже младший первым, поэтому запись байтами little-endian
     * совпадает с массивом слов. */
    if (ret == 0) {
        ret = mbedtls_mpi_write_binary_le(&d, (unsigned char *)y, words * 4);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_write_binary_le(&n, (unsigned char *)m, words * 4);
    }
    /* Rb = R² mod M, R = 2^(32·words). */
    if (ret == 0) {
        ret = mbedtls_mpi_lset(&r, 1);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_shift_l(&r, words * 32 * 2);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_mod_mpi(&r, &r, &n);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_write_binary_le(&r, (unsigned char *)rb, words * 4);
    }
    /* M' = −M⁻¹ mod 2³² = 2³² − (M⁻¹ mod 2³²). */
    if (ret == 0) {
        ret = mbedtls_mpi_lset(&two32, 1);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_shift_l(&two32, 32);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_inv_mod(&inv, &n, &two32);
    }
    if (ret == 0) {
        ret = mbedtls_mpi_sub_mpi(&inv, &two32, &inv);
    }
    if (ret == 0) {
        uint32_t v = 0;
        ret = mbedtls_mpi_write_binary_le(&inv, (unsigned char *)&v, sizeof v);
        *m_prime = v;
    }
    mbedtls_mpi_free(&n);
    mbedtls_mpi_free(&d);
    mbedtls_mpi_free(&r);
    mbedtls_mpi_free(&two32);
    mbedtls_mpi_free(&inv);
    return ret;
}
