// Package secretbox encrypts and decrypts short-lived secrets such as the
// credentials used to authenticate against a downstream system.
//
// The master key(s) are supplied through the environment so that they never
// reach the configuration database. Secrets are sealed with AES-GCM which
// authenticates the ciphertext, so a tampered value fails to open instead of
// silently decrypting to garbage.
//
// ESB_CREDENTIAL_KEYS configures a keyring of kid:base64key pairs whose first
// entry is the primary sealing key, producing v2:<kid>:<base64> ciphertext.
// ESB_CREDENTIAL_KEY remains the legacy single-key entry for prefixless v1
// ciphertext.
package secretbox

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
)

// MasterKeyEnv names the environment variable that holds the base64 encoded
// 32 byte legacy master key.
const MasterKeyEnv = "ESB_CREDENTIAL_KEY"

// ErrEncryptionNotConfigured is returned when sealing is attempted without a
// configured master key. Its text is unchanged from the legacy error so
// existing callers that compare messages keep working.
var ErrEncryptionNotConfigured = errors.New("credential encryption is not configured")

// Box seals and opens secrets, delegating to a Keyring so callers keep the
// original single-key API while gaining key rotation support.
type Box struct {
	ring *Keyring
}

// New builds a Box from a base64 encoded master key.
func New(masterKey string) (*Box, error) {
	ring, err := NewKeyring("", masterKey)
	if err != nil {
		return nil, err
	}
	return &Box{ring: ring}, nil
}

// FromEnv builds a Box from the credential key environment variables. It
// returns a nil Box when neither variable is set, which lets the
// administrative service run without downstream authentication configured.
func FromEnv() (*Box, error) {
	ring, err := KeyringFromEnv()
	if err != nil || ring == nil {
		return nil, err
	}
	return &Box{ring: ring}, nil
}

// Seal encrypts a secret and returns a base64 encoded ciphertext.
func (b *Box) Seal(plaintext string) (string, error) {
	if b == nil {
		return "", ErrEncryptionNotConfigured
	}
	return b.ring.SealWithKeyID(plaintext)
}

// Open decrypts a value produced by Seal.
func (b *Box) Open(sealed string) (string, error) {
	if b == nil {
		return "", errors.New("credential decryption is not configured")
	}
	return b.ring.OpenWithKeyID(sealed)
}

// GenerateMasterKey produces a fresh base64 encoded master key. It exists
// so that operators can bootstrap the deployment without guesswork.
func GenerateMasterKey() (string, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return "", fmt.Errorf("generate master key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(key), nil
}
