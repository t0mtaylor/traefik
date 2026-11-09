package quantum

import "errors"

// Sentinel errors for the quantum compressor.
var (
	// ErrInvalidData indicates the compressed data is malformed or too small.
	ErrInvalidData = errors.New("quantum: invalid compressed data")

	// ErrUnsupportedCompressor indicates an unknown compressor type in the header.
	ErrUnsupportedCompressor = errors.New("quantum: unsupported compressor type")

	// ErrUnsupportedStrategy indicates an unknown strategy in the header.
	ErrUnsupportedStrategy = errors.New("quantum: unsupported strategy")

	// ErrDictNotFound indicates a dictionary file could not be loaded.
	ErrDictNotFound = errors.New("quantum: dictionary not found")

	// ErrZstd indicates a ZSTD compression or decompression failure.
	ErrZstd = errors.New("quantum: zstd error")

	// ErrDeltaDecode indicates a failure during delta decoding.
	ErrDeltaDecode = errors.New("quantum: delta decode error")
)

// QuantumError wraps a sentinel error with additional context.
type QuantumError struct {
	Err     error
	Message string
}

func (e *QuantumError) Error() string {
	if e.Message != "" {
		return e.Err.Error() + ": " + e.Message
	}
	return e.Err.Error()
}

func (e *QuantumError) Unwrap() error {
	return e.Err
}

// wrapErr creates a QuantumError wrapping a sentinel with a message.
func wrapErr(sentinel error, msg string) error {
	return &QuantumError{Err: sentinel, Message: msg}
}
