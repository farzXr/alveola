/*
 * Тесты alveola_pki на машине разработчика (R1.1.7): make -C test.
 *
 * Проверяется то, что проверит точка входа устройств (domain.ParseCSR):
 * подпись запроса ключом запроса, CN = device_id, отсутствие расширений,
 * RSA-3072; и операнды DS — независимым путём вычисления.
 */
#define MBEDTLS_ALLOW_PRIVATE_ACCESS
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "alveola_pki.h"
#include "mbedtls/bignum.h"
#include "mbedtls/ctr_drbg.h"
#include "mbedtls/entropy.h"
#include "mbedtls/md.h"
#include "mbedtls/rsa.h"
#include "mbedtls/x509_crt.h"
#include "mbedtls/x509_csr.h"

static int failures;

#define CHECK(cond)                                                              \
    do {                                                                         \
        if (!(cond)) {                                                           \
            fprintf(stderr, "%s:%d: не выполнено: %s\n", __FILE__, __LINE__, #cond); \
            failures++;                                                          \
        }                                                                        \
    } while (0)

static mbedtls_entropy_context entropy;
static mbedtls_ctr_drbg_context drbg;

static const char device_id[] = "0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d0e";

static void test_csr(mbedtls_pk_context *key)
{
    static char pem[4096];
    CHECK(alveola_pki_csr_pem(key, device_id, pem, sizeof pem, mbedtls_ctr_drbg_random, &drbg) == 0);
    CHECK(strncmp(pem, "-----BEGIN CERTIFICATE REQUEST-----", 35) == 0);

    mbedtls_x509_csr csr;
    mbedtls_x509_csr_init(&csr);
    CHECK(mbedtls_x509_csr_parse(&csr, (const unsigned char *)pem, strlen(pem) + 1) == 0);
    char dn[128];
    CHECK(mbedtls_x509_dn_gets(dn, sizeof dn, &csr.subject) > 0);
    CHECK(strcmp(dn, "CN=0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d0e") == 0);
    CHECK(csr.ext_types == 0); /* ни назначения ключа, ни альтернативных имён */
    CHECK(mbedtls_pk_get_type(&csr.pk) == MBEDTLS_PK_RSA);
    CHECK(mbedtls_pk_get_bitlen(&csr.pk) == ALVEOLA_PKI_RSA_BITS);
    CHECK(csr.sig_md == MBEDTLS_MD_SHA256);
    /* Доказательство владения: подпись запроса проверяется ключом запроса. */
    unsigned char hash[32];
    CHECK(mbedtls_md(mbedtls_md_info_from_type(MBEDTLS_MD_SHA256), csr.cri.p, csr.cri.len, hash) == 0);
    CHECK(mbedtls_pk_verify(&csr.pk, MBEDTLS_MD_SHA256, hash, sizeof hash, csr.sig.p, csr.sig.len) == 0);
    mbedtls_x509_csr_free(&csr);

    /* ALVEOLA_CSR_OUT=<файл> — сохранить запрос: им проверяется разбор
     * точкой входа (domain.ParseCSR) — раздел «Проверка» R1.1.7. */
    const char *out = getenv("ALVEOLA_CSR_OUT");
    if (out != NULL) {
        FILE *f = fopen(out, "w");
        CHECK(f != NULL);
        if (f != NULL) {
            fputs(pem, f);
            fclose(f);
        }
    }

    char small[64];
    CHECK(alveola_pki_csr_pem(key, device_id, small, sizeof small, mbedtls_ctr_drbg_random, &drbg) != 0);
}

/* self_signed — сертификат на ключ key (как ответ центра в тесте). */
static void self_signed(mbedtls_pk_context *key, const char *cn, char *out, size_t size)
{
    mbedtls_x509write_cert crt;
    mbedtls_x509write_crt_init(&crt);
    char subject[96];
    snprintf(subject, sizeof subject, "CN=%s", cn);
    unsigned char serial[] = {0x01, 0x02};
    mbedtls_x509write_crt_set_subject_key(&crt, key);
    mbedtls_x509write_crt_set_issuer_key(&crt, key);
    CHECK(mbedtls_x509write_crt_set_subject_name(&crt, subject) == 0);
    CHECK(mbedtls_x509write_crt_set_issuer_name(&crt, subject) == 0);
    CHECK(mbedtls_x509write_crt_set_serial_raw(&crt, serial, sizeof serial) == 0);
    CHECK(mbedtls_x509write_crt_set_validity(&crt, "20260101000000", "20270101000000") == 0);
    mbedtls_x509write_crt_set_md_alg(&crt, MBEDTLS_MD_SHA256);
    CHECK(mbedtls_x509write_crt_pem(&crt, (unsigned char *)out, size, mbedtls_ctr_drbg_random, &drbg) == 0);
    mbedtls_x509write_crt_free(&crt);
}

static void test_cert(mbedtls_pk_context *key, mbedtls_pk_context *other)
{
    static char pem[4096];
    self_signed(key, device_id, pem, sizeof pem);
    char cn[64];
    CHECK(alveola_pki_cert_cn(pem, cn, sizeof cn) == 0 && strcmp(cn, device_id) == 0);
    CHECK(alveola_pki_cert_cn(pem, cn, 8) == MBEDTLS_ERR_X509_BUFFER_TOO_SMALL);
    CHECK(alveola_pki_cert_matches(pem, key) == 1);
    CHECK(alveola_pki_cert_matches(pem, other) == 0);
    CHECK(alveola_pki_cert_matches("не сертификат", key) < 0);
}

static void test_key_pem(mbedtls_pk_context *key)
{
    static char pem[4096];
    CHECK(alveola_pki_key_pem(key, pem, sizeof pem) == 0);
    mbedtls_pk_context loaded;
    mbedtls_pk_init(&loaded);
    CHECK(alveola_pki_key_load(&loaded, pem, mbedtls_ctr_drbg_random, &drbg) == 0);
    CHECK(mbedtls_pk_check_pair(key, &loaded, mbedtls_ctr_drbg_random, &drbg) == 0);
    mbedtls_pk_free(&loaded);
}

/* test_ds — операнды DS: Y и M читаются обратно в D и N; M'·M ≡ −1 по
 * модулю 2³²; Rb = (R mod M)² mod M — другим путём, чем в коде. */
static void test_ds(mbedtls_pk_context *key)
{
    enum { WORDS = ALVEOLA_PKI_RSA_BITS / 32 };
    static uint32_t y[WORDS], m[WORDS], rb[WORDS];
    uint32_t m_prime = 0;
    CHECK(alveola_pki_ds_operands(key, y, m, rb, &m_prime, WORDS) == 0);
    CHECK((uint32_t)(m_prime * m[0]) == 0xFFFFFFFFu);

    mbedtls_mpi n, d, y_mpi, m_mpi, rb_mpi, r;
    mbedtls_mpi_init(&n);
    mbedtls_mpi_init(&d);
    mbedtls_mpi_init(&y_mpi);
    mbedtls_mpi_init(&m_mpi);
    mbedtls_mpi_init(&rb_mpi);
    mbedtls_mpi_init(&r);
    CHECK(mbedtls_rsa_export(mbedtls_pk_rsa(*key), &n, NULL, NULL, &d, NULL) == 0);
    CHECK(mbedtls_mpi_read_binary_le(&y_mpi, (const unsigned char *)y, sizeof y) == 0);
    CHECK(mbedtls_mpi_read_binary_le(&m_mpi, (const unsigned char *)m, sizeof m) == 0);
    CHECK(mbedtls_mpi_read_binary_le(&rb_mpi, (const unsigned char *)rb, sizeof rb) == 0);
    CHECK(mbedtls_mpi_cmp_mpi(&y_mpi, &d) == 0);
    CHECK(mbedtls_mpi_cmp_mpi(&m_mpi, &n) == 0);
    CHECK(mbedtls_mpi_lset(&r, 1) == 0);
    CHECK(mbedtls_mpi_shift_l(&r, ALVEOLA_PKI_RSA_BITS) == 0);
    CHECK(mbedtls_mpi_mod_mpi(&r, &r, &n) == 0);
    CHECK(mbedtls_mpi_mul_mpi(&r, &r, &r) == 0);
    CHECK(mbedtls_mpi_mod_mpi(&r, &r, &n) == 0);
    CHECK(mbedtls_mpi_cmp_mpi(&r, &rb_mpi) == 0);
    mbedtls_mpi_free(&n);
    mbedtls_mpi_free(&d);
    mbedtls_mpi_free(&y_mpi);
    mbedtls_mpi_free(&m_mpi);
    mbedtls_mpi_free(&rb_mpi);
    mbedtls_mpi_free(&r);

    CHECK(alveola_pki_ds_operands(key, y, m, rb, &m_prime, WORDS - 1) != 0); /* длина не та */
}

int main(void)
{
    mbedtls_entropy_init(&entropy);
    mbedtls_ctr_drbg_init(&drbg);
    if (mbedtls_ctr_drbg_seed(&drbg, mbedtls_entropy_func, &entropy, (const unsigned char *)"alveola", 7) != 0) {
        fprintf(stderr, "ГСЧ не инициализирован\n");
        return 2;
    }
    mbedtls_pk_context key, other;
    mbedtls_pk_init(&key);
    mbedtls_pk_init(&other);
    CHECK(alveola_pki_rsa_generate(&key, ALVEOLA_PKI_RSA_BITS, mbedtls_ctr_drbg_random, &drbg) == 0);
    CHECK(alveola_pki_rsa_generate(&other, ALVEOLA_PKI_RSA_BITS, mbedtls_ctr_drbg_random, &drbg) == 0);
    CHECK(mbedtls_pk_get_bitlen(&key) == ALVEOLA_PKI_RSA_BITS);
    test_csr(&key);
    test_cert(&key, &other);
    test_key_pem(&key);
    test_ds(&key);
    mbedtls_pk_free(&key);
    mbedtls_pk_free(&other);
    mbedtls_ctr_drbg_free(&drbg);
    mbedtls_entropy_free(&entropy);
    if (failures > 0) {
        fprintf(stderr, "провалено проверок: %d\n", failures);
        return 1;
    }
    printf("alveola_pki: все проверки пройдены\n");
    return 0;
}
