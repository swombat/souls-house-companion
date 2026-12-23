package browser

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	// MaxToExtensionBytes is Chrome's 1 MiB limit for Native Messaging host -> extension messages.
	MaxToExtensionBytes uint32 = 1 << 20
	// MaxFromExtensionBytes is Chrome's 64 MiB limit for extension -> Native Messaging host messages.
	MaxFromExtensionBytes uint32 = 64 << 20
)

var ErrFrameTooLarge = errors.New("native messaging frame exceeds size limit")

// ReadFrame reads one 4-byte little-endian length-prefixed JSON frame.
func ReadFrame(r io.Reader, maxBytes uint32) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[:])
	if n == 0 {
		return nil, errors.New("empty native messaging frame")
	}
	if n > maxBytes {
		return nil, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, n, maxBytes)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// WriteFrame writes one 4-byte little-endian length-prefixed JSON frame.
func WriteFrame(w io.Writer, payload []byte, maxBytes uint32) error {
	if len(payload) == 0 {
		return errors.New("empty native messaging frame")
	}
	if uint64(len(payload)) > uint64(maxBytes) {
		return fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(payload), maxBytes)
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}
