#ifndef _GNU_SOURCE
#define _GNU_SOURCE
#endif

#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

#include "foundation/library.h"

/* A small gzip writer: deflate with the fixed Huffman codes and matches
 * found through a hash of three bytes, one block for every chunk read. It
 * trades some size for having no library to depend on. */

#define ATOM_CHUNK 32768
#define ATOM_HASH_BITS 13
#define ATOM_HASH_SIZE (1 << ATOM_HASH_BITS)
#define ATOM_MIN_MATCH 3
#define ATOM_MAX_MATCH 258

typedef struct {
    int descriptor;
    int error;
    size_t used;
    uint32_t bits;
    int count;
    unsigned char out[65536];
} atom_sink;

static const uint16_t atom_length_base[29] = {
    3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59,
    67, 83, 99, 115, 131, 163, 195, 227, 258};
static const uint8_t atom_length_extra[29] = {
    0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3,
    4, 4, 4, 4, 5, 5, 5, 5, 0};
static const uint16_t atom_distance_base[30] = {
    1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513,
    769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577};
static const uint8_t atom_distance_extra[30] = {
    0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8,
    9, 9, 10, 10, 11, 11, 12, 12, 13, 13};

static int atom_write_all(int descriptor, const unsigned char *data,
                          size_t length) {
    size_t done = 0;
    while (done < length) {
        const ssize_t put = write(descriptor, data + done, length - done);
        if (put < 0) {
            if (errno == EINTR) {
                continue;
            }
            return errno;
        }
        done += (size_t)put;
    }
    return 0;
}

static ssize_t atom_read_some(int descriptor, unsigned char *data,
                              size_t limit) {
    ssize_t got;
    do {
        got = read(descriptor, data, limit);
    } while (got < 0 && errno == EINTR);
    return got;
}

static void atom_sink_flush(atom_sink *sink) {
    if (sink->error == 0 && sink->used > 0) {
        sink->error = atom_write_all(sink->descriptor, sink->out, sink->used);
    }
    sink->used = 0;
}

static void atom_sink_byte(atom_sink *sink, unsigned char value) {
    if (sink->used == sizeof(sink->out)) {
        atom_sink_flush(sink);
    }
    sink->out[sink->used++] = value;
}

/* Adds bits, the lowest first, as deflate packs everything but codes. */
static void atom_put_bits(atom_sink *sink, uint32_t value, int count) {
    sink->bits |= value << sink->count;
    sink->count += count;
    while (sink->count >= 8) {
        atom_sink_byte(sink, (unsigned char)(sink->bits & 255));
        sink->bits >>= 8;
        sink->count -= 8;
    }
}

/* Adds a Huffman code, which deflate packs with its highest bit first. */
static void atom_put_code(atom_sink *sink, uint32_t code, int count) {
    uint32_t reversed = 0;
    int index;
    for (index = 0; index < count; index++) {
        reversed = (reversed << 1) | ((code >> index) & 1);
    }
    atom_put_bits(sink, reversed, count);
}

/* Adds a literal or length symbol in the fixed code of deflate. */
static void atom_put_symbol(atom_sink *sink, uint32_t symbol) {
    if (symbol < 144) {
        atom_put_code(sink, 0x30 + symbol, 8);
    } else if (symbol < 256) {
        atom_put_code(sink, 0x190 + (symbol - 144), 9);
    } else if (symbol < 280) {
        atom_put_code(sink, symbol - 256, 7);
    } else {
        atom_put_code(sink, 0xC0 + (symbol - 280), 8);
    }
}

static void atom_put_match(atom_sink *sink, uint32_t length,
                           uint32_t distance) {
    int index = 28;
    while (atom_length_base[index] > length) {
        index--;
    }
    atom_put_symbol(sink, 257 + (uint32_t)index);
    atom_put_bits(sink, length - atom_length_base[index],
                  atom_length_extra[index]);
    index = 29;
    while (atom_distance_base[index] > distance) {
        index--;
    }
    atom_put_code(sink, (uint32_t)index, 5);
    atom_put_bits(sink, distance - atom_distance_base[index],
                  atom_distance_extra[index]);
}

static uint32_t atom_hash(const unsigned char *data) {
    const uint32_t value = (uint32_t)data[0] | ((uint32_t)data[1] << 8) |
                           ((uint32_t)data[2] << 16);
    return (value * 2654435761u) >> (32 - ATOM_HASH_BITS);
}

/* Writes one chunk as a deflate block of its own. */
static void atom_put_block(atom_sink *sink, const unsigned char *data,
                           size_t length) {
    static int32_t heads[ATOM_HASH_SIZE];
    size_t position = 0;
    memset(heads, 0xff, sizeof(heads));
    atom_put_bits(sink, 0, 1);
    atom_put_bits(sink, 1, 2);
    while (position < length) {
        size_t found = 0;
        size_t from = 0;
        if (position + ATOM_MIN_MATCH <= length) {
            const uint32_t slot = atom_hash(data + position);
            const int32_t candidate = heads[slot];
            heads[slot] = (int32_t)position;
            if (candidate >= 0) {
                size_t limit = length - position;
                if (limit > ATOM_MAX_MATCH) {
                    limit = ATOM_MAX_MATCH;
                }
                while (found < limit &&
                       data[(size_t)candidate + found] == data[position + found]) {
                    found++;
                }
                from = (size_t)candidate;
            }
        }
        if (found >= ATOM_MIN_MATCH) {
            atom_put_match(sink, (uint32_t)found, (uint32_t)(position - from));
            position += found;
        } else {
            atom_put_symbol(sink, data[position]);
            position++;
        }
    }
    atom_put_symbol(sink, 256);
}

static uint32_t atom_crc(uint32_t crc, const unsigned char *data,
                         size_t length) {
    static uint32_t table[256];
    static int ready = 0;
    size_t index;
    if (!ready) {
        uint32_t value;
        for (value = 0; value < 256; value++) {
            uint32_t entry = value;
            int bit;
            for (bit = 0; bit < 8; bit++) {
                entry = (entry & 1) ? (entry >> 1) ^ 0xedb88320u : entry >> 1;
            }
            table[value] = entry;
        }
        ready = 1;
    }
    crc = ~crc;
    for (index = 0; index < length; index++) {
        crc = table[(crc ^ data[index]) & 255] ^ (crc >> 8);
    }
    return ~crc;
}

static void atom_put_word(atom_sink *sink, uint32_t value) {
    int index;
    for (index = 0; index < 4; index++) {
        atom_sink_byte(sink, (unsigned char)((value >> (index * 8)) & 255));
    }
}

/* Copies at most max bytes from a descriptor into a gzip file, written
 * beside its final name and renamed once it is whole and on disk. `copied`
 * gets the bytes read; `truncated` tells that more were waiting. */
int32_t atom_gzip_save(int32_t source, const fdn_string *path, uint64_t max,
                       uint64_t *copied, int32_t *truncated) {
    static unsigned char input[ATOM_CHUNK];
    static atom_sink sink;
    static const unsigned char header[10] = {0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255};
    char name[PATH_MAX];
    char part[PATH_MAX + 8];
    uint64_t total = 0;
    uint32_t crc = 0;
    int code = 0;
    int target;
    size_t index;
    *copied = 0;
    *truncated = 0;
    if (path->length >= sizeof(name) ||
        memchr(path->data, '\0', path->length) != NULL) {
        return ENAMETOOLONG;
    }
    memcpy(name, path->data, path->length);
    name[path->length] = '\0';
    snprintf(part, sizeof(part), "%s.part", name);
    target = open(part, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0600);
    if (target < 0) {
        return errno;
    }
    memset(&sink, 0, sizeof(sink));
    sink.descriptor = target;
    for (index = 0; index < sizeof(header); index++) {
        atom_sink_byte(&sink, header[index]);
    }
    while (total < max && sink.error == 0) {
        size_t want = sizeof(input);
        ssize_t got;
        if (max - total < want) {
            want = (size_t)(max - total);
        }
        got = atom_read_some(source, input, want);
        if (got < 0) {
            code = errno;
            break;
        }
        if (got == 0) {
            break;
        }
        crc = atom_crc(crc, input, (size_t)got);
        atom_put_block(&sink, input, (size_t)got);
        total += (uint64_t)got;
    }
    atom_put_bits(&sink, 1, 1);
    atom_put_bits(&sink, 1, 2);
    atom_put_symbol(&sink, 256);
    if (sink.count > 0) {
        atom_put_bits(&sink, 0, 8 - sink.count);
    }
    atom_put_word(&sink, crc);
    atom_put_word(&sink, (uint32_t)(total & 0xffffffffu));
    atom_sink_flush(&sink);
    if (code == 0) {
        code = sink.error;
    }
    if (code == 0 && total == max) {
        unsigned char one;
        if (atom_read_some(source, &one, 1) > 0) {
            *truncated = 1;
        }
    }
    if (code == 0 && fsync(target) != 0) {
        code = errno;
    }
    if (close(target) != 0 && code == 0) {
        code = errno;
    }
    if (code != 0) {
        unlink(part);
        return code;
    }
    if (rename(part, name) != 0) {
        return errno;
    }
    *copied = total;
    return 0;
}

/* Reads a descriptor to its end and throws the bytes away, so that the
 * writer at the other end is not left waiting. */
void atom_drain(int32_t source) {
    static unsigned char scratch[65536];
    while (atom_read_some(source, scratch, sizeof(scratch)) > 0) {
    }
}
