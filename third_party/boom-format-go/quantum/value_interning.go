package quantum

// Value Interning inverse (Quantum strategy 0x08 value_dedup, 0x09 null_stripped = JSONH +
// value interning, and archetype-dict preproc 0x40). Byte-identical to the reference decoder's
// valueInterningDecode, including where it FAILS OPEN (returns the input unchanged).
//
// Wire format: STX 0x02 | varint N | N x (varint len | len bytes) | ETX 0x03 | text, where each
// 0x01 + varint(idx) in the text is replaced by table[idx].
//
// Before this file the pure-Go port had NO value-interning inverse, so 0x08 / 0x09 / archetype
// 0x40 fell through to IDENTITY and returned the interned bytes (the STX table and 0x01 refs)
// as if they were the document - a silent misread, exit 0. Proved on real reference-encoded
// frames in pact/quantum-vectors/value-interning (e.g. tabular.json: 67,691 interned bytes
// returned where the 95,432-byte document was expected).

// viReadVarint mirrors the reference readVarint exactly: little-endian base-128 into a uint32,
// shift masked to 5 bits as JS `<<` does, stopping at a byte without the continuation bit or at
// the end of input. Valid encoder varints are small, so the masking only matters for malformed
// frames, where matching the reference keeps the two decoders in agreement.
func viReadVarint(data []byte, pos *int) uint32 {
	var result uint32
	var shift uint
	for *pos < len(data) {
		b := data[*pos]
		*pos++
		result |= uint32(b&0x7F) << (shift & 31)
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}
	return result
}

// valueInterningDecodeBounded inverts value interning. The EXACT output size is computed first
// and charged against the input-tied budget before the output is allocated (two-pass, like
// libboom_lz), so a small intern table referenced many times cannot amplify without limit.
func valueInterningDecodeBounded(data []byte, budget uint64) ([]byte, error) {
	identity := func() []byte { out := make([]byte, len(data)); copy(out, data); return out }

	if len(data) == 0 || data[0] != 0x02 {
		return identity(), nil // not interned
	}
	pos := 1
	numEntries := viReadVarint(data, &pos)
	// Each entry costs >= 1 input byte, so a larger count is a lie (reference fails open here).
	if uint64(numEntries) > uint64(len(data)) {
		return identity(), nil
	}
	table := make([][]byte, numEntries)
	for i := range table {
		l := viReadVarint(data, &pos)
		if uint64(pos)+uint64(l) > uint64(len(data)) {
			return identity(), nil // corrupt table
		}
		table[i] = data[pos : pos+int(l)]
		pos += int(l)
	}
	if pos >= len(data) || data[pos] != 0x03 {
		return identity(), nil // missing ETX
	}
	pos++
	body := pos

	// Pass 1: exact output size, charged before allocating.
	var total uint64
	for p := body; p < len(data); {
		if data[p] == 0x01 {
			p++
			idx := viReadVarint(data, &p)
			if uint64(idx) < uint64(len(table)) {
				total += uint64(len(table[idx]))
			}
		} else {
			total++
			p++
		}
	}
	if total > budget {
		return nil, transformAmplificationErr("value-interning restore", total, budget)
	}

	// Pass 2: build.
	out := make([]byte, 0, total)
	for p := body; p < len(data); {
		if data[p] == 0x01 {
			p++
			idx := viReadVarint(data, &p)
			if uint64(idx) < uint64(len(table)) {
				out = append(out, table[idx]...)
			}
		} else {
			out = append(out, data[p])
			p++
		}
	}
	return out, nil
}
