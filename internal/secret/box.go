// Package secret seals small values with AES-256-GCM (SEC-41).
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// Box seals and opens values under one key.
type Box struct{ aead cipher.AEAD }

// New builds a Box for a 32-byte key.
func New(key [32]byte) (*Box, error) {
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

// Seal returns nonce || ciphertext, with a fresh random nonce.
func (b *Box) Seal(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Open reverses Seal; it fails on any change to the sealed bytes.
func (b *Box) Open(sealed []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(sealed) < n {
		return nil, errors.New("secret: sealed value too short")
	}
	return b.aead.Open(nil, sealed[:n], sealed[n:], nil)
}

// ForUser builds the Box of one user, whose key is derived from the server's
// master key: what is sealed for one user opens for no other.
func ForUser(master [32]byte, userID string) (*Box, error) {
	if userID == "" {
		return nil, errors.New("secret: no user")
	}
	return New([32]byte(Derive(master, "user "+userID)))
}

// Derive makes a key for one purpose from the server's master key. Keys for
// different purposes tell nothing about each other or the master key.
func Derive(master [32]byte, purpose string) []byte {
	b, err := hkdf.Key(sha256.New, master[:], nil, "eve-mcp "+purpose, len(master))
	if err != nil {
		panic(err) // only for a length SHA-256 cannot give
	}
	return b
}
