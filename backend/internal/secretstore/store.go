// Package secretstore keeps app secret values, envelope-encrypted in Postgres.
package secretstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"aduana/backend/internal/secure"
)

// Ref holds one stored version of a secret.
type Ref struct {
	Ciphertext []byte
	WrappedDEK []byte
	KEKID      string
}

type Store interface {
	Put(ctx context.Context, id uuid.UUID, version int32, value []byte) (Ref, error)
	Get(ctx context.Context, id uuid.UUID, version int32, ref Ref) ([]byte, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

func aad(id uuid.UUID, version int32) []byte { return fmt.Appendf(nil, "secret:%s:%d", id, version) }

// Builtin is envelope encryption into Postgres.
type Builtin struct{ Keys *secure.Keys }

func (b Builtin) Put(_ context.Context, id uuid.UUID, version int32, value []byte) (Ref, error) {
	ciphertext, wrapped, err := b.Keys.EncryptSecret(value, aad(id, version))
	return Ref{Ciphertext: ciphertext, WrappedDEK: wrapped, KEKID: secure.KEKID}, err
}

func (b Builtin) Get(_ context.Context, id uuid.UUID, version int32, ref Ref) ([]byte, error) {
	return b.Keys.DecryptSecret(ref.Ciphertext, ref.WrappedDEK, aad(id, version))
}

func (Builtin) Delete(context.Context, uuid.UUID) error { return nil } // Rows go with the secret.
