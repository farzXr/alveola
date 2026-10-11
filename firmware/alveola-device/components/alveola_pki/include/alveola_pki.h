/*
 * alveola_pki — ключи устройства, запрос на сертификат и операнды
 * периферии DS (R1.1.7) поверх mbedTLS 3.6.
 *
 * Без ESP-IDF: генератор случайных чисел передаёт вызывающий (в прошивке
 * — mbedtls_ctr_drbg поверх аппаратного ГСЧ, в тесте — поверх энтропии
 * ОС), и компонент проверяется на машине разработчика (test/).
 *
 * Требования к запросу — точка входа устройств (R1.1.3, domain.ParseCSR):
 * PKCS#10 в PEM, подпись ключом запроса (доказательство владения),
 * CN = device_id, без расширений и альтернативных имён; ключ — RSA не
 * короче 3072 бит (операционный ключ RSA-3072 порождается на устройстве
 * при каждом выпуске, решение ОВ-10, R1.0.3).
 */
#ifndef ALVEOLA_PKI_H
#define ALVEOLA_PKI_H

#include <stddef.h>
#include <stdint.h>

#include "mbedtls/pk.h"

#ifdef __cplusplus
extern "C" {
#endif

/* Длина ключей устройства — заводского (в DS) и операционного. */
#define ALVEOLA_PKI_RSA_BITS 3072

/* Генератор случайных чисел (сигнатура mbedTLS f_rng). */
typedef int (*alveola_rng_t)(void *p_rng, unsigned char *out, size_t len);

/* Новый ключ RSA bits бит с открытой экспонентой 65537 в pk
 * (инициализированном mbedtls_pk_init). 0 — успех, иначе код mbedTLS. */
int alveola_pki_rsa_generate(mbedtls_pk_context *pk, unsigned int bits, alveola_rng_t f_rng, void *p_rng);

/* Запрос на сертификат (PKCS#10, PEM) на ключ pk с общим именем cn, подпись
 * SHA-256, без расширений. 0 — успех, MBEDTLS_ERR_X509_BUFFER_TOO_SMALL
 * либо иной код mbedTLS. */
int alveola_pki_csr_pem(mbedtls_pk_context *pk, const char *cn, char *buf, size_t size,
                        alveola_rng_t f_rng, void *p_rng);

/* Закрытый ключ pk в PEM (PKCS#1) — для хранения в шифрованном NVS. */
int alveola_pki_key_pem(mbedtls_pk_context *pk, char *buf, size_t size);

/* Загружает закрытый ключ из PEM в pk. */
int alveola_pki_key_load(mbedtls_pk_context *pk, const char *pem, alveola_rng_t f_rng, void *p_rng);

/* Общее имя субъекта первого (листового) сертификата цепочки PEM. 0 —
 * успех; MBEDTLS_ERR_X509_BUFFER_TOO_SMALL — буфер мал. */
int alveola_pki_cert_cn(const char *chain_pem, char *cn, size_t size);

/* Открытый ключ листового сертификата цепочки совпадает с ключом pk:
 * 1 — да, 0 — нет, отрицательное — ошибка разбора. Проверка ответа точки
 * входа и заводского сертификата станции перед записью. */
int alveola_pki_cert_matches(const char *chain_pem, const mbedtls_pk_context *pk);

/* Операнды периферии DS для закрытого ключа RSA pk (esp_ds_p_data_t,
 * ESP-IDF esp_ds.h): Y — закрытая экспонента, M — модуль, Rb = R² mod M
 * при R = 2^(32·words), M' = −M⁻¹ mod 2³²; Y, M, Rb — words 32-битных слов,
 * младшее слово первым. Ключ pk должен быть ровно words·32 бит. 0 —
 * успех, иначе код mbedTLS. */
int alveola_pki_ds_operands(const mbedtls_pk_context *pk, uint32_t *y, uint32_t *m, uint32_t *rb,
                            uint32_t *m_prime, size_t words);

#ifdef __cplusplus
}
#endif

#endif /* ALVEOLA_PKI_H */
