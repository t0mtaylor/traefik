/* Interface.h -- byte-stream and allocator interfaces for the vendored Ppmd8 codec.
 *
 * Original, minimal replacement for the stream/alloc typedefs the 7-Zip LZMA
 * SDK keeps in 7zTypes.h, written for BOOM. The Ppmd8 decoder pulls input one
 * byte at a time through IByteIn and allocates its model arena through IAlloc;
 * these are the only two interfaces it needs.
 */

#ifndef BOOM_PPMD8_INTERFACE_H
#define BOOM_PPMD8_INTERFACE_H

#include "Arch.h"

/* One-byte input source. Read() returns 0 at end-of-input or on error; the
 * decoder treats a premature end as a data error via its own EndMarker logic. */
typedef struct IByteIn IByteIn;
struct IByteIn
{
  Byte (*Read)(const IByteIn *p);
};
#define IByteIn_Read(p) (p)->Read(p)

/* One-byte output sink (used only by the encoder, kept for API completeness). */
typedef struct IByteOut IByteOut;
struct IByteOut
{
  void (*Write)(const IByteOut *p, Byte b);
};
#define IByteOut_Write(p, b) (p)->Write(p, b)

/* Model-arena allocator. The decoder makes exactly one Alloc (the PPMd memory
 * pool) and one matching Free. */
typedef struct IAlloc IAlloc;
typedef const IAlloc *IAllocPtr;

struct IAlloc
{
  void *(*Alloc)(size_t size);
  void  (*Free)(void *address); /* address may be NULL */
};

#define IAlloc_Alloc(p, size) (p)->Alloc(size)
#define IAlloc_Free(p, a)     (p)->Free(a)

#endif /* BOOM_PPMD8_INTERFACE_H */
