// Package secrets implements envelope encryption.
//
// The master key (32 bytes, from env or <data>/master.key) never encrypts user data
// directly: it wraps one data encryption key (DEK) per orbit, and the DEK encrypts
// the orbit's secrets (model API keys, connector credentials). Rotating the master key
// only re-wraps DEKs.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

const version byte = 1

// ErrDecrypt is returned for tampered, truncated or foreign ciphertext.
var ErrDecrypt = errors.New("secrets: cannot decrypt")

// Keyring holds the master key.
type Keyring struct {
	master cipher.AEAD
	raw    []byte
}

// NewKeyring builds a keyring from a 32-byte master key.
func NewKeyring(masterKey []byte) (*Keyring, error) {
	if len(masterKey) != 32 {
		return nil, errors.New("secrets: master key must be 32 bytes")
	}
	aead, err := newAEAD(masterKey)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 32)
	copy(raw, masterKey)
	return &Keyring{master: aead, raw: raw}, nil
}

// DeriveKey derives an independent 32-byte key for purpose (e.g. "jwt-signing-v1").
func (k *Keyring) DeriveKey(purpose string) []byte {
	out := make([]byte, 32)
	r := hkdf.New(sha256.New, k.raw, nil, []byte("mercury:"+purpose))
	if _, err := io.ReadFull(r, out); err != nil {
		panic(err) // hkdf cannot fail for 32 bytes
	}
	return out
}

// NewWrappedDEK creates a random data key and returns it wrapped by the master key.
func (k *Keyring) NewWrappedDEK() ([]byte, error) {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	return seal(k.master, dek, []byte("dek"))
}

// Encrypt encrypts plaintext with the orbit's wrapped DEK. ad binds the ciphertext
// to its context (for example "model_credentials:<id>"), so it cannot be moved.
func (k *Keyring) Encrypt(wrappedDEK, plaintext, ad []byte) ([]byte, error) {
	aead, err := k.unwrap(wrappedDEK)
	if err != nil {
		return nil, err
	}
	return seal(aead, plaintext, ad)
}

// Decrypt reverses Encrypt.
func (k *Keyring) Decrypt(wrappedDEK, ciphertext, ad []byte) ([]byte, error) {
	aead, err := k.unwrap(wrappedDEK)
	if err != nil {
		return nil, err
	}
	return open(aead, ciphertext, ad)
}

func (k *Keyring) unwrap(wrappedDEK []byte) (cipher.AEAD, error) {
	dek, err := open(k.master, wrappedDEK, []byte("dek"))
	if err != nil {
		return nil, fmt.Errorf("unwrap data key: %w", err)
	}
	return newAEAD(dek)
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Format: version(1) | nonce(12) | ciphertext+tag.
func seal(aead cipher.AEAD, plaintext, ad []byte) ([]byte, error) {
	out := make([]byte, 1+aead.NonceSize(), 1+aead.NonceSize()+len(plaintext)+aead.Overhead())
	out[0] = version
	if _, err := rand.Read(out[1:]); err != nil {
		return nil, err
	}
	return aead.Seal(out, out[1:], plaintext, ad), nil //nolint:gosec // the nonce is random: it is read from crypto/rand just above
}

func open(aead cipher.AEAD, data, ad []byte) ([]byte, error) {
	ns := aead.NonceSize()
	if len(data) < 1+ns+aead.Overhead() || data[0] != version {
		return nil, ErrDecrypt
	}
	pt, err := aead.Open(nil, data[1:1+ns], data[1+ns:], ad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}
