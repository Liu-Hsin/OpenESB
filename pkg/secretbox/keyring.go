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

const (
	// KeyringEnv holds a comma separated list of kid:base64key pairs. The
	// first pair is the primary key used for sealing; the rest are decrypt-only.
	KeyringEnv = "ESB_CREDENTIAL_KEYS"
	// v2Prefix marks a ciphertext sealed with a specific keyring key ID.
	v2Prefix = "v2:"
)

// Keyring holds a primary key for sealing and a set of keys for opening.
// A legacy single master key (ESB_CREDENTIAL_KEY) remains available to open
// prefixless v1 ciphertext.
type Keyring struct {
	primaryID string
	primary   cipher.AEAD
	keys      map[string]cipher.AEAD
	legacy    cipher.AEAD
}

// NewKeyring builds a Keyring from a kid:base64key,... specification and an
// optional legacy single master key. An empty specification with a legacy key
// keeps the v1 single-key behavior; an empty specification with no legacy key
// returns an error.
func NewKeyring(spec, legacyKey string) (*Keyring, error) {
	ring := &Keyring{keys: make(map[string]cipher.AEAD)}
	if trimmed := strings.TrimSpace(legacyKey); trimmed != "" {
		aead, err := newAEAD(trimmed)
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", MasterKeyEnv, err)
		}
		ring.legacy = aead
	}
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		kid, key, ok := strings.Cut(item, ":")
		kid = strings.TrimSpace(kid)
		if !ok || kid == "" || strings.Contains(kid, ":") {
			return nil, fmt.Errorf("invalid keyring entry %q: expected kid:base64key", item)
		}
		aead, err := newAEAD(key)
		if err != nil {
			return nil, fmt.Errorf("invalid keyring key for kid %q: %w", kid, err)
		}
		if _, exists := ring.keys[kid]; exists {
			return nil, fmt.Errorf("duplicate keyring kid %q", kid)
		}
		ring.keys[kid] = aead
		if ring.primary == nil {
			ring.primaryID = kid
			ring.primary = aead
		}
	}
	if ring.primary == nil && ring.legacy == nil {
		return nil, errors.New("credential master key is required")
	}
	return ring, nil
}

// KeyringFromEnv builds a Keyring from ESB_CREDENTIAL_KEYS and
// ESB_CREDENTIAL_KEY. It returns a nil Keyring when neither variable is set.
func KeyringFromEnv() (*Keyring, error) {
	spec := strings.TrimSpace(os.Getenv(KeyringEnv))
	legacy := strings.TrimSpace(os.Getenv(MasterKeyEnv))
	if spec == "" && legacy == "" {
		return nil, nil
	}
	return NewKeyring(spec, legacy)
}

func newAEAD(encoded string) (cipher.AEAD, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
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
	return aead, nil
}

func sealWithAEAD(aead cipher.AEAD, plaintext string, aad []byte) (string, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), aad)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func openWithAEAD(aead cipher.AEAD, payload string, aad []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
	if err != nil {
		return "", fmt.Errorf("decode sealed credential: %w", err)
	}
	nonceSize := aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("sealed credential is too short")
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return "", fmt.Errorf("open sealed credential: %w", err)
	}
	return string(plaintext), nil
}

// v2AAD binds a v2 ciphertext to its keyring key ID so a payload sealed under
// one kid cannot be re-labelled and opened as another.
func v2AAD(kid string) []byte {
	return []byte("openesb:v2:" + kid)
}

// SealWithKeyID encrypts a secret with the primary key and returns a v2
// ciphertext of the form v2:<kid>:<base64(nonce||ciphertext)>. When only a
// legacy key is configured, the v1 prefixless format is preserved.
func (k *Keyring) SealWithKeyID(plaintext string) (string, error) {
	if k == nil {
		return "", errors.New("credential encryption is not configured")
	}
	if plaintext == "" {
		return "", nil
	}
	if k.primary == nil {
		return sealWithAEAD(k.legacy, plaintext, nil)
	}
	payload, err := sealWithAEAD(k.primary, plaintext, v2AAD(k.primaryID))
	if err != nil {
		return "", err
	}
	return v2Prefix + k.primaryID + ":" + payload, nil
}

// OpenWithKeyID decrypts either a v2 ciphertext (looking up the exact kid) or
// a prefixless v1 ciphertext (using the legacy master key). Unknown key IDs
// and malformed v2 values return explicit errors and never fall back silently.
func (k *Keyring) OpenWithKeyID(sealed string) (string, error) {
	if k == nil {
		return "", errors.New("credential decryption is not configured")
	}
	trimmed := strings.TrimSpace(sealed)
	if trimmed == "" {
		return "", nil
	}
	if strings.HasPrefix(trimmed, v2Prefix) {
		rest := strings.TrimPrefix(trimmed, v2Prefix)
		kid, payload, ok := strings.Cut(rest, ":")
		if !ok || kid == "" || strings.TrimSpace(payload) == "" {
			return "", errors.New("malformed v2 sealed credential")
		}
		aead, ok := k.keys[kid]
		if !ok {
			return "", fmt.Errorf("unknown credential key id %q", kid)
		}
		plaintext, err := openWithAEAD(aead, payload, v2AAD(kid))
		if err == nil {
			return plaintext, nil
		}
		// Ciphertexts written before AAD binding carry no associated data;
		// accept them for backwards compatibility, still bound to the kid.
		if legacy, legacyErr := openWithAEAD(aead, payload, nil); legacyErr == nil {
			return legacy, nil
		}
		return "", err
	}
	if k.legacy == nil {
		return "", errors.New("v1 credential requires " + MasterKeyEnv)
	}
	return openWithAEAD(k.legacy, trimmed, nil)
}

// Seal encrypts a secret with the primary key.
func (k *Keyring) Seal(plaintext string) (string, error) {
	return k.SealWithKeyID(plaintext)
}

// Open decrypts a secret sealed by this Keyring.
func (k *Keyring) Open(sealed string) (string, error) {
	return k.OpenWithKeyID(sealed)
}
