// Package seal encrypts what is kept in the database of Kontiner Cargo and must
// be read again, so that a copy of that database is not enough to read it.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
)

// Key encrypts and decrypts. A nil Key does neither.
type Key struct{ aead cipher.AEAD }

// ErrKey means that a key is not valid. It does not hold the key.
var ErrKey = errors.New("must be 32 random bytes in base64, such as from openssl rand -base64 32")

// ErrOpen means that a text was encrypted with another key or for something
// else, or was changed.
var ErrOpen = errors.New("cannot be decrypted with this key")

// New reads a key. Without one it returns nil.
func New(text string) (*Key, error) {
	if text == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(b) != 32 {
		return nil, ErrKey
	}
	block, err := aes.NewCipher(b)
	if err != nil {
		return nil, ErrKey
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Key{aead}, nil
}

// Seal encrypts a text for an owner. Only with the same owner can it be read.
func (k *Key) Seal(text, owner string) []byte {
	return k.aead.Seal(nil, nil, []byte(text), []byte(owner))
}

// Open decrypts what Seal returned.
func (k *Key) Open(sealed []byte, owner string) (string, error) {
	b, err := k.aead.Open(nil, nil, sealed, []byte(owner))
	if err != nil {
		return "", ErrOpen
	}
	return string(b), nil
}
