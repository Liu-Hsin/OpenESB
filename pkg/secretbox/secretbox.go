// Package secretbox encrypts and decrypts short-lived secrets such as the
// credentials used to authenticate against a downstream system.
//
// The master key is supplied through the environment so that it never
// reaches the configuration database. Secrets are sealed with AES-GCM which
// authenticates the ciphertext, so a tampered value fails to open instead of
// silently decrypting to garbage.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// MasterKeyEnv names the environment variable that holds the base64 encoded
// 32 byte master key.
const MasterKeyEnv = "ESB_CREDENTIAL_KEY"

// Box seals and opens secrets with a single master key.
type Box struct {
	aead cipher.AEAD
}

// New builds a Box from a base64 encoded master key.
func New(masterKey string) (*Box, error) {
	trimmed := strings.TrimSpace(masterKey)
	if trimmed == "" {
		return nil, errors.New("credential master key is required")
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("decode credential master key: %w", err)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("credential master key must decode to 32 bytes, got %d", len(raw))
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM: %w", err)
	}
	return &Box{aead: aead}, nil
}

// FromEnv builds a Box from the master key environment variable. It returns
// a nil Box when the variable is absent, which lets the administrative
// service run without downstream authentication configured.
func FromEnv() (*Box, error) {
	value := strings.TrimSpace(os.Getenv(MasterKeyEnv))
	if value == "" {
		return nil, nil
	}
	return New(value)
}

// Seal encrypts a secret and returns a base64 encoded ciphertext.
func (b *Box) Seal(plaintext string) (string, error) {
	if b == nil {
		return "", errors.New("credential encryption is not configured")
	}
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts a value produced by Seal.
func (b *Box) Open(sealed string) (string, error) {
	if b == nil {
		return "", errors.New("credential decryption is not configured")
	}
	trimmed := strings.TrimSpace(sealed)
	if trimmed == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return "", fmt.Errorf("decode sealed credential: %w", err)
	}
	nonceSize := b.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("sealed credential is too short")
	}
	nonce, payload := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := b.aead.Open(nil, nonce, payload, nil)
	if err != nil {
		return "", fmt.Errorf("open sealed credential: %w", err)
	}
	return string(plaintext), nil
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
