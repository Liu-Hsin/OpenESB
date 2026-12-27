package password

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestHashProducesDistinctValuesForSamePassword(t *testing.T) {
	first, err := Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	second, err := Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("identical passwords produced identical hashes")
	}
	if strings.Contains(first, "correct horse") {
		t.Fatalf("hash leaked the password: %s", first)
	}
}

func TestVerifyAcceptsCorrectPassword(t *testing.T) {
	hashed, err := Hash("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify(hashed, "s3cret") {
		t.Fatal("correct password was rejected")
	}
	if Verify(hashed, "s3cret ") {
		t.Fatal("password with trailing space was accepted")
	}
	if Verify(hashed, "other") {
		t.Fatal("wrong password was accepted")
	}
}

func TestVerifyRejectsMalformedHashes(t *testing.T) {
	for _, stored := range []string{
		"", "plaintext", "pbkdf2-sha256$", "pbkdf2-sha256$abc$x$y",
		"pbkdf2-sha256$1000$!!!$!!!", "md5$1000$aaa$bbb", "pbkdf2-sha256$1000$YWJj",
	} {
		if Verify(stored, "anything") {
			t.Errorf("malformed hash %q was accepted", stored)
		}
	}
}

func TestHashRejectsEmptyPassword(t *testing.T) {
	if _, err := Hash(""); err == nil {
		t.Fatal("empty password was hashed")
	}
}

func TestHashCarriesAlgorithmParameters(t *testing.T) {
	hashed, err := Hash("value")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(hashed, "$")
	if len(parts) != 4 {
		t.Fatalf("hash format = %q", hashed)
	}
	if parts[0] != "pbkdf2-sha256" {
		t.Fatalf("algorithm = %q", parts[0])
	}
	if parts[1] != "120000" {
		t.Fatalf("iterations = %q", parts[1])
	}
}

func TestDummyHashMatchesRealWorkFactor(t *testing.T) {
	dummy := DummyHash()
	if dummy != DummyHash() {
		t.Fatal("DummyHash must be stable")
	}
	parts := strings.Split(dummy, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "120000" {
		t.Fatalf("dummy hash parameters differ from Hash: %q", dummy)
	}
	if VerifyDummy("any-password") {
		t.Fatal("VerifyDummy must always return false")
	}

	real, err := Hash("any-password")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	Verify(real, "wrong-password")
	realElapsed := time.Since(start)
	start = time.Now()
	VerifyDummy("wrong-password")
	dummyElapsed := time.Since(start)
	if realElapsed < 5*time.Millisecond || dummyElapsed < 5*time.Millisecond {
		t.Fatalf("both paths must perform full PBKDF2 work: real=%v dummy=%v", realElapsed, dummyElapsed)
	}
	ratio := float64(dummyElapsed) / float64(realElapsed)
	if ratio < 0.5 || ratio > 2.0 {
		t.Fatalf("dummy verification work differs from real verification: real=%v dummy=%v ratio=%.2f",
			realElapsed, dummyElapsed, ratio)
	}
}

func TestVerifyRejectsForgedOrOutOfRangeParameters(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	shortSalt := base64.RawStdEncoding.EncodeToString([]byte("1234567"))
	key := base64.RawStdEncoding.EncodeToString(make([]byte, keyLength))
	shortKey := base64.RawStdEncoding.EncodeToString(make([]byte, keyLength-1))
	longKey := base64.RawStdEncoding.EncodeToString(make([]byte, keyLength+1))
	longSalt := base64.RawStdEncoding.EncodeToString(make([]byte, maxStoredSaltLength+1))

	for _, tc := range []struct {
		name   string
		stored string
	}{
		{"empty derived key", "pbkdf2-sha256$120000$" + salt + "$"},
		{"short derived key", "pbkdf2-sha256$120000$" + salt + "$" + shortKey},
		{"long derived key", "pbkdf2-sha256$120000$" + salt + "$" + longKey},
		{"empty salt", "pbkdf2-sha256$120000$$" + key},
		{"short salt", "pbkdf2-sha256$120000$" + shortSalt + "$" + key},
		{"overlong salt", "pbkdf2-sha256$120000$" + longSalt + "$" + key},
		{"zero rounds", "pbkdf2-sha256$0$" + salt + "$" + key},
		{"negative rounds", "pbkdf2-sha256$-1$" + salt + "$" + key},
		{"rounds above cap", "pbkdf2-sha256$10000001$" + salt + "$" + key},
		{"overflowing rounds", "pbkdf2-sha256$999999999999999999999$" + salt + "$" + key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			if Verify(tc.stored, "anything") {
				t.Fatalf("forged hash %q was accepted", tc.stored)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("forged hash rejected too slowly: %v", elapsed)
			}
		})
	}
}
