/*
 * alveola_core: буфер показаний при потере связи (R1.2.4) — см.
 * include/alveola_core.h.
 */
#include <string.h>

#include "alveola_core.h"

void alveola_buffer_init(alveola_buffer_t *b)
{
    memset(b, 0, sizeof *b);
}

void alveola_buffer_push(alveola_buffer_t *b, const alveola_reading_t *r, int64_t measured_at_ms)
{
    if (b->count == ALVEOLA_BUFFER_CAPACITY) {
        /* Вытесняется самое старое: кольцо сдвигается на одну позицию. */
        b->head = (b->head + 1) % ALVEOLA_BUFFER_CAPACITY;
        b->count--;
        b->dropped++;
    }
    alveola_buffered_t *slot = &b->items[(b->head + b->count) % ALVEOLA_BUFFER_CAPACITY];
    slot->reading = *r;
    slot->measured_at_ms = measured_at_ms;
    b->count++;
}

bool alveola_buffer_peek(const alveola_buffer_t *b, alveola_buffered_t *out)
{
    if (b->count == 0) {
        return false;
    }
    *out = b->items[b->head];
    return true;
}

void alveola_buffer_pop(alveola_buffer_t *b)
{
    if (b->count == 0) {
        return;
    }
    b->head = (b->head + 1) % ALVEOLA_BUFFER_CAPACITY;
    b->count--;
}

size_t alveola_buffer_count(const alveola_buffer_t *b)
{
    return b->count;
}
