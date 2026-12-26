package sealedfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"testing"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

var quick = Params{Passes: 1, MemoryKiB: 64, Threads: 1}

func seal(t *testing.T, content []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out, []byte("correct horse"), quick)
	if err != nil {
		t.Fatal(err)
	}
	// Pieces that do not match the parts of the format.
	for rest := content; len(rest) > 0; {
		n := min(len(rest), 10_007)
		if _, err := w.Write(rest[:n]); err != nil {
			t.Fatal(err)
		}
		rest = rest[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func open(sealed []byte, password string) ([]byte, error) {
	in := bytes.NewReader(sealed)
	header, err := ReadHeader(in)
	if err != nil {
		return nil, err
	}
	r, err := header.Open(in, []byte(password))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func content(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i * 7 >> 3)
	}
	return data
}

func TestRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3 * chunkSize} {
		want := content(size)
		sealed := seal(t, want)
		got, err := open(sealed, "correct horse")
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%d bytes: got %d, %v", size, len(got), err)
		}
		if _, err := open(sealed, "wrong"); !errors.Is(err, ErrPassword) {
			t.Errorf("%d bytes with a wrong password: %v", size, err)
		}
	}
}

func TestEveryChangeOfTheFileIsFound(t *testing.T) {
	part := chunkSize + tagSize
	start := headerSize + tagSize
	good := seal(t, content(2*chunkSize+100))
	edit := func(change func([]byte) []byte) []byte { return change(bytes.Clone(good)) }
	for name, bad := range map[string][]byte{
		"cut in a part":         good[:len(good)-1],
		"cut between parts":     good[:start+part],
		"cut after the header":  good[:start],
		"cut in the header":     good[:headerSize-3],
		"data at the end":       append(bytes.Clone(good), 0),
		"another copy appended": append(bytes.Clone(good), good...),
		"changed byte":          edit(func(b []byte) []byte { b[start+part+5] ^= 1; return b }),
		"exchanged parts": edit(func(b []byte) []byte {
			first := bytes.Clone(b[start : start+part])
			copy(b[start:], b[start+part:start+2*part])
			copy(b[start+part:], first)
			return b
		}),
		"repeated part": edit(func(b []byte) []byte { copy(b[start+part:], b[start:start+part]); return b }),
	} {
		got, err := open(bad, "correct horse")
		if !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
		if !bytes.HasPrefix(content(2*chunkSize+100), got) {
			t.Errorf("%s: gave out content that was not checked", name)
		}
	}
}

func TestHeaderIsCheckedBeforeThePassword(t *testing.T) {
	good := seal(t, nil)
	set := func(at int, value uint32) []byte {
		b := bytes.Clone(good)
		binary.BigEndian.PutUint32(b[at:], value)
		return b
	}
	costs := len(magic) + 2
	newer := bytes.Clone(good)
	binary.BigEndian.PutUint16(newer[len(magic):], Version+1)
	for name, c := range map[string]struct {
		file []byte
		code string
	}{
		"empty":           {nil, "COPY_NOT_RECOGNIZED"},
		"another file":    {[]byte("PK\x03\x04 something else that is long enough"), "COPY_NOT_RECOGNIZED"},
		"newer format":    {newer, "WORKSPACE_NEWER"},
		"no passes":       {set(costs, 0), "COPY_DAMAGED"},
		"too many passes": {set(costs, maxPasses+1), "COPY_DAMAGED"},
		"too much memory": {set(costs+4, maxMemoryKiB+1), "COPY_DAMAGED"},
	} {
		_, err := ReadHeader(bytes.NewReader(c.file))
		var coded *Error
		if !errors.As(err, &coded) || coded.Code() != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Costs within the bounds are still protected: the file does not open with others.
	if _, err := open(set(costs, 2), "correct horse"); !errors.Is(err, ErrPassword) {
		t.Errorf("changed costs: %v", err)
	}
	if !DefaultParams.valid() {
		t.Error("this program would refuse its own files")
	}
}

// TestFormatAsDocumented opens a file with nothing but the description in docs/workspace-copy.md.
func TestFormatAsDocumented(t *testing.T) {
	want := content(chunkSize + 10)
	file := seal(t, want)
	header, rest := file[:43], file[43:]
	if string(header[:16]) != "XRAYKEEPER-COPY\n" || binary.BigEndian.Uint16(header[16:]) != 1 {
		t.Fatalf("header %q", header)
	}
	key := argon2.IDKey([]byte("correct horse"), header[27:43], binary.BigEndian.Uint32(header[18:]), binary.BigEndian.Uint32(header[22:]), header[26], 32)
	box, err := chacha20poly1305.New(key)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	for number, size := range []int{16, 65552, len(rest) - 16 - 65552} {
		nonce := make([]byte, 12)
		nonce[10] = byte(number)
		if number == 2 {
			nonce[11] = 1
		}
		plain, err := box.Open(nil, nonce, rest[:size], header)
		if err != nil {
			t.Fatalf("part %d: %v", number, err)
		}
		got, rest = append(got, plain...), rest[size:]
	}
	if !bytes.Equal(got, want) {
		sum := sha256.Sum256(got)
		t.Fatalf("content differs: %d bytes, %s", len(got), hex.EncodeToString(sum[:]))
	}
}
