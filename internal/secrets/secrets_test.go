package secrets

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func newTestKeyring(t *testing.T) *Keyring {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	k, err := NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestEnvelopeRoundTrip(t *testing.T) {
	k := newTestKeyring(t)
	dek, err := k.NewWrappedDEK()
	if err != nil {
		t.Fatal(err)
	}
	ct, err := k.Encrypt(dek, []byte("sk-secret"), []byte("cred:1"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("sk-secret")) {
		t.Fatal("plaintext visible in ciphertext")
	}
	pt, err := k.Decrypt(dek, ct, []byte("cred:1"))
	if err != nil || string(pt) != "sk-secret" {
		t.Fatalf("got %q, %v", pt, err)
	}
}

func TestDecryptRejectsWrongContextAndTampering(t *testing.T) {
	k := newTestKeyring(t)
	dek, _ := k.NewWrappedDEK()
	ct, _ := k.Encrypt(dek, []byte("value"), []byte("cred:1"))

	if _, err := k.Decrypt(dek, ct, []byte("cred:2")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong associated data: want ErrDecrypt, got %v", err)
	}
	ct[len(ct)-1] ^= 1
	if _, err := k.Decrypt(dek, ct, []byte("cred:1")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tampered: want ErrDecrypt, got %v", err)
	}
	other := newTestKeyring(t)
	if _, err := other.Decrypt(dek, ct, []byte("cred:1")); err == nil {
		t.Fatal("foreign master key must not unwrap the DEK")
	}
}

func TestDeriveKeyIsStableAndPurposeBound(t *testing.T) {
	k := newTestKeyring(t)
	a, b := k.DeriveKey("jwt"), k.DeriveKey("jwt")
	if !bytes.Equal(a, b) {
		t.Fatal("derivation must be deterministic")
	}
	if bytes.Equal(a, k.DeriveKey("other")) {
		t.Fatal("different purposes must give different keys")
	}
}
