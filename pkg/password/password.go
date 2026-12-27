// Package password hashes and verifies administrator account passwords.
//
// The implementation uses PBKDF2-HMAC-SHA256 with a random salt so that
// identical passwords never produce identical stored values. It relies on
// the standard library only, which keeps the dependency surface of the
// deployment unchanged.
package password

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

const (
	// iterations is the PBKDF2 work factor. It is deliberately expensive
	// enough to slow down offline guessing while staying fast for an
	// interactive login.
	iterations = 120000
	// saltLength is the number of random bytes mixed into every hash.
	saltLength = 16
	// keyLength is the length of the derived key in bytes.
	keyLength = 32
	// minStoredSaltLength and maxStoredSaltLength bound the decoded salt a
	// stored hash may carry so malformed input cannot force huge allocations.
	minStoredSaltLength = 8
	maxStoredSaltLength = 1024
	// maxRounds bounds the work factor accepted by Verify. A tampered hash
	// with a huge round count must be rejected instead of pinning the CPU.
	maxRounds = 10_000_000
)

// ErrInvalidHash reports a stored value that is not a well formed hash.
var ErrInvalidHash = errors.New("invalid password hash")

// Hash derives a storable representation of the given password. The result
// carries the algorithm, work factor and salt so that the parameters can be
// raised later without invalidating existing accounts.
func Hash(plaintext string) (string, error) {
	if plaintext == "" {
		return "", errors.New("password must not be empty")
	}
	salt := make([]byte, saltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	derived := pbkdf2([]byte(plaintext), salt, iterations, keyLength)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s",
		iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(derived),
	), nil
}

// Verify reports whether the plaintext matches the stored hash. The
// comparison is constant time.
func Verify(stored, plaintext string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	if err != nil || rounds < 1 || rounds > maxRounds {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < minStoredSaltLength || len(salt) > maxStoredSaltLength {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) != keyLength {
		return false
	}
	derived := pbkdf2([]byte(plaintext), salt, rounds, keyLength)
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

var (
	dummyOnce      sync.Once
	dummyHashValue string
)

// DummyHash returns a fixed, well-formed PBKDF2 hash with the same algorithm
// and work factor as Hash. It lets a login path perform equivalent work when
// an account does not exist, closing the timing side channel that would
// otherwise reveal valid usernames.
func DummyHash() string {
	dummyOnce.Do(func() {
		salt := []byte("openesb-dummy-salt")
		derived := pbkdf2([]byte("openesb-dummy-password"), salt, iterations, keyLength)
		dummyHashValue = fmt.Sprintf("pbkdf2-sha256$%d$%s$%s",
			iterations,
			base64.RawStdEncoding.EncodeToString(salt),
			base64.RawStdEncoding.EncodeToString(derived),
		)
	})
	return dummyHashValue
}

// VerifyDummy burns the same PBKDF2 verification work as Verify against a
// dummy hash and always returns false.
func VerifyDummy(plaintext string) bool {
	return Verify(DummyHash(), plaintext)
}

// pbkdf2 derives a key using PBKDF2-HMAC-SHA256 as described by RFC 8018.
func pbkdf2(password, salt []byte, iterations, keyLength int) []byte {
	hashLength := sha256.Size
	blocks := (keyLength + hashLength - 1) / hashLength
	derived := make([]byte, 0, blocks*hashLength)
	block := make([]byte, 4)
	for counter := 1; counter <= blocks; counter++ {
		block[0] = byte(counter >> 24)
		block[1] = byte(counter >> 16)
		block[2] = byte(counter >> 8)
		block[3] = byte(counter)
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(block)
		current := mac.Sum(nil)
		result := make([]byte, len(current))
		copy(result, current)
		for i := 1; i < iterations; i++ {
			mac.Reset()
			mac.Write(current)
			current = mac.Sum(nil)
			for j := range result {
				result[j] ^= current[j]
			}
		}
		derived = append(derived, result...)
	}
	return derived[:keyLength]
}
