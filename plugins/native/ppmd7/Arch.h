/* Arch.h -- fixed-width integer typedefs for the vendored Ppmd8 codec.
 *
 * This is an original, minimal replacement for the 7-Zip LZMA SDK's
 * CpuArch.h / 7zTypes.h, written for BOOM so the vendored public-domain
 * Ppmd8 sources compile against standard <stdint.h> with no SDK dependency.
 * It introduces nothing beyond the type names the codec expects.
 */

#ifndef BOOM_PPMD8_ARCH_H
#define BOOM_PPMD8_ARCH_H

#include <stddef.h>
#include <stdint.h>
#include <stdbool.h>

typedef uint8_t  Byte;
typedef int16_t  Int16;
typedef uint16_t UInt16;
typedef int32_t  Int32;
typedef uint32_t UInt32;
typedef int64_t  Int64;
typedef uint64_t UInt64;

#define UINT64_CONST(n) UINT64_C(n)

typedef bool Bool;
#define True  true
#define False false

/* The codec has a 32-bit-pointer fast path (PPMD_32BIT) that stores model
 * references as raw pointers instead of arena offsets. BOOM always builds the
 * 64-bit-safe variant (offsets), so PPMD_32BIT is left undefined on every
 * target, including wasm32 — see the note in NOTICE. */

#endif /* BOOM_PPMD8_ARCH_H */
