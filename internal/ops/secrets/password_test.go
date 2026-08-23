package secrets_test

import (
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/ops/secrets"
)

type seqReader struct {
	data []byte
	i    int
}

func (s *seqReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		p[n] = s.data[s.i%len(s.data)]
		s.i++
		n++
	}
	return n, nil
}

func TestGeneratePasswordLengthAndAlphabet(t *testing.T) {
	got, err := secrets.GeneratePasswordFrom(&seqReader{data: []byte{0, 1, 2, 3, 4, 5, 6, 7}}, 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 32 {
		t.Fatalf("len=%d", len(got))
	}
	if !secrets.PasswordOK(got, 32) {
		t.Fatalf("alphabet rejected %q", got)
	}
}

func TestGeneratePasswordRejectsShort(t *testing.T) {
	if _, err := secrets.GeneratePasswordFrom(strings.NewReader(""), 0); err == nil {
		t.Fatal("expected error")
	}
}

func TestPasswordOK(t *testing.T) {
	if secrets.PasswordOK("short", 24) {
		t.Fatal("short should fail")
	}
	if secrets.PasswordOK("aaaaaaaaaaaaaaaaaaaaaaa!", 24) {
		t.Fatal("bad char should fail")
	}
	if !secrets.PasswordOK(strings.Repeat("a", 24), 24) {
		t.Fatal("expected ok")
	}
}
