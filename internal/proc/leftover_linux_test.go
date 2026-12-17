package proc

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

type fakeEnvironReader struct {
	chunks    [][]byte
	readErr   error
	readAt    []byte
	readAtErr error
	index     int
}

func (reader *fakeEnvironReader) Read(p []byte) (int, error) {
	if reader.index < len(reader.chunks) {
		n := copy(p, reader.chunks[reader.index])
		reader.index++
		return n, nil
	}
	if reader.readErr != nil {
		return 0, reader.readErr
	}
	return 0, io.EOF
}

func (reader *fakeEnvironReader) ReadAt(p []byte, off int64) (int, error) {
	if reader.readAtErr != nil {
		return 0, reader.readAtErr
	}
	if off >= int64(len(reader.readAt)) {
		return 0, io.EOF
	}
	n := copy(p, reader.readAt[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func TestReadCompleteEnviron(t *testing.T) {
	t.Parallel()

	big := append(bytes.Repeat([]byte("A=1\x00"), 20000), []byte("INKUNA_INSTANCE=abc\x00")...)
	cases := []struct {
		name   string
		reader *fakeEnvironReader
		wantOK bool
		want   []byte
	}{
		{
			name:   "complete single read",
			reader: &fakeEnvironReader{chunks: [][]byte{[]byte("A=1\x00B=2\x00")}, readAt: []byte("A")},
			wantOK: true,
			want:   []byte("A=1\x00B=2\x00"),
		},
		{
			name:   "complete multi-chunk read",
			reader: &fakeEnvironReader{chunks: [][]byte{big[:64<<10], big[64<<10:]}, readAt: []byte("A")},
			wantOK: true,
			want:   big,
		},
		{
			name:   "empty environment of a zombie",
			reader: &fakeEnvironReader{},
			wantOK: true,
			want:   nil,
		},
		{
			name:   "truncated mid-entry",
			reader: &fakeEnvironReader{chunks: [][]byte{[]byte("HOME=/root\x00PATH=/usr")}, readAt: []byte("H")},
			wantOK: false,
		},
		{
			name:   "truncated at NUL boundary when process exited before next read",
			reader: &fakeEnvironReader{chunks: [][]byte{[]byte("HOME=/root\x00")}, readAt: nil},
			wantOK: false,
		},
		{
			name:   "read error",
			reader: &fakeEnvironReader{readErr: errors.New("boom")},
			wantOK: false,
		},
		{
			name:   "ReadAt error",
			reader: &fakeEnvironReader{chunks: [][]byte{[]byte("A=1\x00")}, readAtErr: errors.New("boom")},
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := readCompleteEnviron(tc.reader)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (got %q)", ok, tc.wantOK, got)
			}
			if tc.wantOK && !bytes.Equal(got, tc.want) {
				t.Fatalf("got %d bytes, want %d bytes", len(got), len(tc.want))
			}
		})
	}
}

func TestEnvironmentOfSelf(t *testing.T) {
	t.Parallel()

	variables, readable := environmentOf(os.Getpid())
	if !readable {
		t.Fatal("expected own process environment to be readable")
	}
	if len(variables) == 0 {
		t.Fatal("expected own process environment to be non-empty")
	}
}
