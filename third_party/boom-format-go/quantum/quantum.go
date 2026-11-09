// Package quantum implements the Quantum V3 JSON compressor in pure Go.
//
// This is a native Go reimplementation (not a C++ wrapper) of the V3 binary
// compression format, achieving byte-level compatibility with the Rust and
// C++ implementations.
//
// Usage:
//
//	quantum.Init("/path/to/project/root")
//	compressed, stats, err := quantum.CompressDefault(jsonBytes)
//	original, err := quantum.DecompressToString(compressed)
package quantum

// Init initializes the quantum compressor with the base path for dictionary files.
// The basePath should be the project root directory containing the dicts/ subdirectory.
func Init(basePath string) {
	SetDictBasePath(basePath)
}

// CompressDefault compresses input bytes using the default configuration
// (ZSTD level 19, all preprocessing enabled).
func CompressDefault(input []byte) ([]byte, *Stats, error) {
	return Compress(input, DefaultConfig())
}

// DecompressToString decompresses V3 compressed data and returns it as a string.
func DecompressToString(compressed []byte) (string, error) {
	bytes, err := Decompress(compressed)
	if err != nil {
		return "", err
	}
	return string(bytes), nil
}
