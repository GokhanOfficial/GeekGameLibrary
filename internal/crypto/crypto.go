// SPDX-License-Identifier: AGPL-3.0-or-later

// Package crypto derives purpose-specific subkeys from the master key and
// seals small secrets (store tokens, link-flow state) with AES-256-GCM.
//
// Subkeys come from HKDF-SHA256 over the master key with a distinct label per
// purpose, so a key never serves two roles and the master key itself is never
// used directly.
//
// Sealed format: 1-byte key version || 12-byte random nonce || GCM ciphertext
// and tag. The version byte is also authenticated (it is part of the AAD), so
// it cannot be swapped. Callers bind each ciphertext to the row it belongs to
// by passing AAD(table, id), for example AAD("store_credentials", accountID):
// a ciphertext copied into another row then fails to open.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
)

// HKDF labels. Changing one invalidates everything derived from it.
const (
	LabelTokenEncryption = "token-encryption"
	LabelImageSigning    = "image-signing"
	LabelCSRF            = "csrf"
)

// KeyLen is the length of the master key and of every derived subkey.
const KeyLen = 32

// KeyVersion is the version byte written by Seal. A future key rotation adds
// a new version and keeps the old key for Open.
const KeyVersion byte = 1

// ErrDecrypt is returned for any ciphertext that cannot be opened: wrong key,
// wrong AAD, unknown version, truncation or tampering. The cause is
// deliberately not distinguished.
var ErrDecrypt = errors.New("crypto: message authentication failed")

// Keys holds the subkeys derived from the master key.
type Keys struct {
	// TokenEncryption is the AES-256-GCM key for store credentials and
	// pending link-flow state (use with NewSealer).
	TokenEncryption []byte
	// ImageSigning is the HMAC-SHA256 key for image proxy URLs.
	ImageSigning []byte
	// CSRF is the HMAC-SHA256 key for session-bound CSRF tokens.
	CSRF []byte
}

// DeriveKeys derives all subkeys from the 32-byte master key. Call it once at
// startup.
func DeriveKeys(master []byte) (Keys, error) {
	if len(master) != KeyLen {
		return Keys{}, fmt.Errorf("crypto: master key must be %d bytes", KeyLen)
	}
	var k Keys
	var err error
	if k.TokenEncryption, err = DeriveKey(master, LabelTokenEncryption); err != nil {
		return Keys{}, err
	}
	if k.ImageSigning, err = DeriveKey(master, LabelImageSigning); err != nil {
		return Keys{}, err
	}
	if k.CSRF, err = DeriveKey(master, LabelCSRF); err != nil {
		return Keys{}, err
	}
	return k, nil
}

// DeriveKey derives one 32-byte subkey with HKDF-SHA256. The master key is
// uniformly random, so no salt is needed; the label is the HKDF info.
func DeriveKey(master []byte, label string) ([]byte, error) {
	if len(master) != KeyLen {
		return nil, fmt.Errorf("crypto: master key must be %d bytes", KeyLen)
	}
	key, err := hkdf.Key(sha256.New, master, nil, "geekgamelibrary/"+label, KeyLen)
	if err != nil {
		return nil, fmt.Errorf("crypto: derive %s key: %w", label, err)
	}
	return key, nil
}

// AAD builds the associated data that binds a ciphertext to one row, for
// example AAD("store_credentials", 42) = "store_credentials:42".
func AAD(table string, id int64) []byte {
	return []byte(table + ":" + strconv.FormatInt(id, 10))
}

// Sealer encrypts and decrypts with AES-256-GCM. It is safe for concurrent use.
type Sealer struct {
	aeads map[byte]cipher.AEAD
}

// NewSealer returns a Sealer that seals with key under KeyVersion.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != KeyLen {
		return nil, fmt.Errorf("crypto: sealing key must be %d bytes", KeyLen)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: %w", err)
	}
	return &Sealer{aeads: map[byte]cipher.AEAD{KeyVersion: aead}}, nil
}

// Version is the key version Seal writes; store it next to the ciphertext
// (store_credentials.key_version).
func (s *Sealer) Version() byte { return KeyVersion }

// Seal encrypts plaintext and authenticates it together with aad.
func (s *Sealer) Seal(plaintext, aad []byte) ([]byte, error) {
	aead := s.aeads[KeyVersion]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("crypto: nonce: %w", err)
	}
	out := make([]byte, 0, 1+len(nonce)+len(plaintext)+aead.Overhead())
	out = append(out, KeyVersion)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plaintext, fullAAD(KeyVersion, aad)), nil
}

// Open decrypts a value produced by Seal with the same aad.
func (s *Sealer) Open(sealed, aad []byte) ([]byte, error) {
	if len(sealed) < 1 {
		return nil, ErrDecrypt
	}
	aead, ok := s.aeads[sealed[0]]
	if !ok {
		return nil, ErrDecrypt
	}
	ns := aead.NonceSize()
	if len(sealed) < 1+ns+aead.Overhead() {
		return nil, ErrDecrypt
	}
	pt, err := aead.Open(nil, sealed[1:1+ns], sealed[1+ns:], fullAAD(sealed[0], aad))
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

func fullAAD(version byte, aad []byte) []byte {
	out := make([]byte, 0, 1+len(aad))
	out = append(out, version)
	return append(out, aad...)
}

// tokenBytes is the size of a link token: enough that it cannot be guessed.
const tokenBytes = 32

// NewToken returns a random token for a link. Store only its HashToken.
func NewToken() (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("crypto: token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// HashToken returns what the database stores of a token.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// ValidToken reports whether s has the shape of a token, so malformed input
// never reaches a query or a URL.
func ValidToken(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == tokenBytes
}
