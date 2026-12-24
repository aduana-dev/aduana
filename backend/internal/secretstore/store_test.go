package secretstore

import (
	"bytes"
	"context"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/secure"
)

func builtin(t *testing.T, master byte) Builtin {
	t.Helper()
	keys, err := secure.NewKeys(bytes.Repeat([]byte{master}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return Builtin{Keys: keys}
}

func TestSecretsOnlyOpenWhereTheyWereStored(t *testing.T) {
	ctx := context.Background()
	s := builtin(t, 1)
	id, value := uuid.New(), []byte("s3cret-value")
	ref, err := s.Put(ctx, id, 3, value)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ref.Ciphertext, value) || bytes.Contains(ref.WrappedDEK, value) {
		t.Fatal("stored in plain text")
	}
	if got, err := s.Get(ctx, id, 3, ref); err != nil || !bytes.Equal(got, value) {
		t.Fatalf("got %q, %v", got, err)
	}

	flip := func(b []byte, at int) []byte {
		out := bytes.Clone(b)
		out[at] ^= 1
		return out
	}
	last := len(ref.Ciphertext) - 1
	for name, get := range map[string]func() ([]byte, error){
		"another secret's row": func() ([]byte, error) { return s.Get(ctx, uuid.New(), 3, ref) },
		"another version":      func() ([]byte, error) { return s.Get(ctx, id, 2, ref) },
		"another master key":   func() ([]byte, error) { return builtin(t, 2).Get(ctx, id, 3, ref) },
		"changed value": func() ([]byte, error) {
			return s.Get(ctx, id, 3, Ref{Ciphertext: flip(ref.Ciphertext, last), WrappedDEK: ref.WrappedDEK})
		},
		"changed key": func() ([]byte, error) {
			return s.Get(ctx, id, 3, Ref{Ciphertext: ref.Ciphertext, WrappedDEK: flip(ref.WrappedDEK, len(ref.WrappedDEK)-1)})
		},
		"truncated value": func() ([]byte, error) {
			return s.Get(ctx, id, 3, Ref{Ciphertext: ref.Ciphertext[:4], WrappedDEK: ref.WrappedDEK})
		},
		"empty row": func() ([]byte, error) { return s.Get(ctx, id, 3, Ref{}) },
	} {
		if got, err := get(); err == nil {
			t.Errorf("%s: opened as %q", name, got)
		}
	}
}

func TestTheSameValueIsStoredDifferentlyEachTime(t *testing.T) {
	ctx := context.Background()
	s, id := builtin(t, 1), uuid.New()
	a, errA := s.Put(ctx, id, 1, []byte("same"))
	b, errB := s.Put(ctx, id, 1, []byte("same"))
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	if bytes.Equal(a.Ciphertext, b.Ciphertext) || bytes.Equal(a.WrappedDEK, b.WrappedDEK) {
		t.Fatal("equal values can be told apart from different ones")
	}
}
