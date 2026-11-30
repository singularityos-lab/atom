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
#include <zlib.h>

#include "foundation/library.h"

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

/* Copies at most max bytes from a descriptor into a gzip file, written
 * beside its final name and renamed once it is whole and on disk. `copied`
 * gets the bytes read; `truncated` tells that more were waiting. */
int32_t atom_gzip_save(int32_t source, const fdn_string *path, uint64_t max,
                       uint64_t *copied, int32_t *truncated) {
    static unsigned char input[65536];
    static unsigned char output[65536];
    char name[PATH_MAX];
    char part[PATH_MAX + 8];
    gz_header header;
    z_stream stream;
    uint64_t total = 0;
    int target;
    int code = 0;
    int finished = 0;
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
    memset(&stream, 0, sizeof(stream));
    if (deflateInit2(&stream, Z_BEST_SPEED, Z_DEFLATED, 15 + 16, 8,
                     Z_DEFAULT_STRATEGY) != Z_OK) {
        close(target);
        unlink(part);
        return ENOMEM;
    }
    memset(&header, 0, sizeof(header));
    header.os = 255;
    (void)deflateSetHeader(&stream, &header);
    while (code == 0 && !finished) {
        size_t want = sizeof(input);
        ssize_t got = 0;
        int flush = Z_NO_FLUSH;
        if (max - total < want) {
            want = (size_t)(max - total);
        }
        if (want > 0) {
            got = atom_read_some(source, input, want);
            if (got < 0) {
                code = errno;
                break;
            }
            total += (uint64_t)got;
        }
        if (want == 0 || got == 0) {
            flush = Z_FINISH;
        }
        stream.next_in = input;
        stream.avail_in = (uInt)got;
        do {
            int state;
            stream.next_out = output;
            stream.avail_out = sizeof(output);
            state = deflate(&stream, flush);
            if (state == Z_STREAM_ERROR) {
                code = EIO;
                break;
            }
            code = atom_write_all(target, output,
                                  sizeof(output) - stream.avail_out);
            if (state == Z_STREAM_END) {
                finished = 1;
            }
        } while (code == 0 && stream.avail_out == 0);
    }
    (void)deflateEnd(&stream);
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
