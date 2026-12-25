package password

import (
	"strings"
	"testing"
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
