// Package sealedfile encrypts a stream with a password. docs/workspace-copy.md describes the format,
// so that a file can be opened without this program.
package sealedfile

import (
	"bufio"
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	magic = "XRAYKEEPER-COPY\n"
	// Version is the version of the format. Raise it when an older program cannot read the file.
	Version = 1

	saltSize   = 16
	headerSize = len(magic) + 2 + 4 + 4 + 1 + saltSize
	chunkSize  = 64 * 1024
	tagSize    = chacha20poly1305.Overhead
)

// Params are the costs of making the key from the password (Argon2id). They are stored in the file.
type Params struct {
	Passes    uint32
	MemoryKiB uint32
	Threads   uint8
}

// DefaultParams make every guess of a password cost 256 MiB of memory.
var DefaultParams = Params{Passes: 3, MemoryKiB: 256 * 1024, Threads: 4}

// A file can come from anybody, so its costs are bounded before they are used.
const (
	maxPasses    = 16
	maxMemoryKiB = 1024 * 1024
	maxThreads   = 16
)

func (p Params) valid() bool {
	return p.Passes >= 1 && p.Passes <= maxPasses && p.Threads >= 1 && p.Threads <= maxThreads &&
		p.MemoryKiB >= 8*uint32(p.Threads) && p.MemoryKiB <= maxMemoryKiB
}

// Error is a file that cannot be opened. Its code has a text in errtext.
type Error struct{ code, message string }

func (e *Error) Error() string { return e.message }

// Code returns the stable code of the error.
func (e *Error) Code() string { return e.code }

var (
	ErrNotCopy  = &Error{"COPY_NOT_RECOGNIZED", "this is not a copy of a workspace"}
	ErrPassword = &Error{"COPY_PASSWORD_WRONG", "the password does not open the file"}
	ErrDamaged  = &Error{"COPY_DAMAGED", "the file is damaged or not complete"}
)

// Header is the readable start of a file.
type Header struct {
	raw    []byte
	params Params
}

// ReadHeader checks what kind of file r is before a password is needed.
func ReadHeader(r io.Reader) (*Header, error) {
	raw := make([]byte, headerSize)
	n, err := io.ReadFull(r, raw)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	raw = raw[:n]
	if !bytes.HasPrefix(raw, []byte(magic)) {
		return nil, ErrNotCopy
	}
	rest := raw[len(magic):]
	if len(rest) < 2 {
		return nil, ErrDamaged
	}
	if version := binary.BigEndian.Uint16(rest); version == 0 {
		return nil, ErrDamaged
	} else if version > Version {
		return nil, &Error{"WORKSPACE_NEWER", fmt.Sprintf("a newer version of XrayKeeper made this file (format %d, this program reads up to %d)", version, Version)}
	}
	if n < headerSize {
		return nil, ErrDamaged
	}
	h := &Header{raw: raw, params: Params{
		Passes:    binary.BigEndian.Uint32(rest[2:]),
		MemoryKiB: binary.BigEndian.Uint32(rest[6:]),
		Threads:   rest[10],
	}}
	if !h.params.valid() {
		return nil, ErrDamaged
	}
	return h, nil
}

// key makes the key of this file. The random salt makes it unique, so counters can be nonces.
func (h *Header) key(password []byte) (cipher.AEAD, error) {
	salt := h.raw[headerSize-saltSize:]
	return chacha20poly1305.New(argon2.IDKey(password, salt, h.params.Passes, h.params.MemoryKiB, h.params.Threads, chacha20poly1305.KeySize))
}

// nonce is the number of the part, and 1 in the last byte for the last part. Parts can therefore not
// be moved, repeated or cut off.
func nonce(part uint64, last bool) []byte {
	value := make([]byte, chacha20poly1305.NonceSize)
	binary.BigEndian.PutUint64(value[3:], part)
	if last {
		value[11] = 1
	}
	return value
}

type writer struct {
	out    io.Writer
	box    cipher.AEAD
	header []byte
	buffer []byte
	part   uint64
	err    error
}

// NewWriter writes the header to out and returns a writer that encrypts. Without Close the file is
// not complete and does not open.
func NewWriter(out io.Writer, password []byte, params Params) (io.WriteCloser, error) {
	if !params.valid() {
		return nil, errors.New("invalid costs of the password")
	}
	raw := make([]byte, 0, headerSize)
	raw = append(raw, magic...)
	raw = binary.BigEndian.AppendUint16(raw, Version)
	raw = binary.BigEndian.AppendUint32(raw, params.Passes)
	raw = binary.BigEndian.AppendUint32(raw, params.MemoryKiB)
	raw = append(raw, params.Threads)
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	header := &Header{raw: append(raw, salt...), params: params}
	box, err := header.key(password)
	if err != nil {
		return nil, err
	}
	// Part 0 is empty. It tells a wrong password from a damaged file.
	if _, err := out.Write(append(bytes.Clone(header.raw), box.Seal(nil, nonce(0, false), nil, header.raw)...)); err != nil {
		return nil, err
	}
	return &writer{out: out, box: box, header: header.raw, buffer: make([]byte, 0, chunkSize)}, nil
}

func (w *writer) Write(data []byte) (int, error) {
	written := 0
	for len(data) > 0 && w.err == nil {
		if len(w.buffer) == chunkSize {
			w.flush(false)
			continue
		}
		n := min(chunkSize-len(w.buffer), len(data))
		w.buffer = append(w.buffer, data[:n]...)
		data = data[n:]
		written += n
	}
	return written, w.err
}

func (w *writer) flush(last bool) {
	w.part++
	_, w.err = w.out.Write(w.box.Seal(nil, nonce(w.part, last), w.buffer, w.header))
	w.buffer = w.buffer[:0]
}

func (w *writer) Close() error {
	if w.err != nil {
		return w.err
	}
	w.flush(true)
	if w.err != nil {
		return w.err
	}
	w.err = errors.New("the file is closed")
	return nil
}

type reader struct {
	in     *bufio.Reader
	box    cipher.AEAD
	header []byte
	sealed []byte
	plain  []byte
	part   uint64
	last   bool
	err    error
}

// Open returns the content that follows the header. The reader gives out nothing that was not
// checked, and ends with io.EOF only when the whole file is there.
func (h *Header) Open(in io.Reader, password []byte) (io.Reader, error) {
	box, err := h.key(password)
	if err != nil {
		return nil, err
	}
	tag := make([]byte, tagSize)
	if _, err := io.ReadFull(in, tag); err != nil {
		return nil, damaged(err)
	}
	if _, err := box.Open(nil, nonce(0, false), tag, h.raw); err != nil {
		return nil, ErrPassword
	}
	return &reader{in: bufio.NewReader(in), box: box, header: h.raw, sealed: make([]byte, chunkSize+tagSize)}, nil
}

func (r *reader) Read(target []byte) (int, error) {
	if len(target) == 0 {
		return 0, nil
	}
	for len(r.plain) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.last {
			return 0, io.EOF
		}
		r.err = r.next()
	}
	n := copy(target, r.plain)
	r.plain = r.plain[n:]
	return n, nil
}

func (r *reader) next() error {
	n, err := io.ReadFull(r.in, r.sealed)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return damaged(err)
	}
	_, err = r.in.Peek(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	last := err != nil
	r.part++
	plain, err := r.box.Open(r.sealed[:0], nonce(r.part, last), r.sealed[:n], r.header)
	if err != nil {
		return ErrDamaged
	}
	r.plain, r.last = plain, last
	return nil
}

// damaged keeps an error of the disk and names a file that ends too early.
func damaged(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrDamaged
	}
	return err
}
