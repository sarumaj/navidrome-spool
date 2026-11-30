// SPDX-License-Identifier: GPL-3.0-or-later

// Package secret encrypts what spool keeps that would let someone act as a person: provider
// tokens and Navidrome passwords. AES-256-GCM with a key derived from the operator's secret
// (SPOOL_SECRET), so that a copy of the database alone reads nothing.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// MinLength is the shortest operator secret accepted.
const MinLength = 32

// Box seals and opens values with one key.
type Box struct {
	aead cipher.AEAD
}

// New derives the key from the operator's secret.
func New(secret string) (*Box, error) {
	if len(secret) < MinLength {
		return nil, errors.New("the secret must be at least 32 characters")
	}
	key := sha256.Sum256([]byte("navidrome-spool\x00" + secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plain; what it is for (associated data, e.g. "spotify/anna") must be the same
// when opening, so that one person's sealed token cannot be swapped into another's row.
func (b *Box) Seal(plain []byte, purpose string) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plain, []byte(purpose)), nil
}

// Open decrypts what Seal made for the same purpose.
func (b *Box) Open(sealed []byte, purpose string) ([]byte, error) {
	size := b.aead.NonceSize()
	if len(sealed) < size {
		return nil, errors.New("sealed value too short")
	}
	plain, err := b.aead.Open(nil, sealed[:size], sealed[size:], []byte(purpose))
	if err != nil {
		return nil, errors.New("sealed value does not open with this secret")
	}
	return plain, nil
}
