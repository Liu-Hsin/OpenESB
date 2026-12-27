package secretbox

import (
	"encoding/base64"
	"strings"
	"testing"
)

func mustGenerateKey(t *testing.T) string {
	t.Helper()
	key, err := GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestV1SingleKeyCompatibility(t *testing.T) {
	key := mustGenerateKey(t)
	box, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("downstream-secret")
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(sealed, v2Prefix) {
		t.Fatalf("single-key Box should produce v1 ciphertext, got %q", sealed)
	}
	if _, err := base64.StdEncoding.DecodeString(sealed); err != nil {
		t.Fatalf("v1 ciphertext is not base64: %v", err)
	}
	plaintext, err := box.Open(sealed)
	if err != nil || plaintext != "downstream-secret" {
		t.Fatalf("Open(v1) = %q, %v", plaintext, err)
	}
	if got, err := box.Seal(""); err != nil || got != "" {
		t.Fatalf("Seal(empty) = %q, %v", got, err)
	}
	if got, err := box.Open(""); err != nil || got != "" {
		t.Fatalf("Open(empty) = %q, %v", got, err)
	}

	t.Setenv(MasterKeyEnv, key)
	t.Setenv(KeyringEnv, "")
	fromEnv, err := FromEnv()
	if err != nil || fromEnv == nil {
		t.Fatalf("FromEnv = %v, %v", fromEnv, err)
	}
	if plaintext, err := fromEnv.Open(sealed); err != nil || plaintext != "downstream-secret" {
		t.Fatalf("FromEnv().Open(v1) = %q, %v", plaintext, err)
	}
}

func TestKeyringV2FormatAndEnv(t *testing.T) {
	key1 := mustGenerateKey(t)
	key2 := mustGenerateKey(t)
	legacy := mustGenerateKey(t)
	spec := "k1:" + key1 + ",k2:" + key2

	t.Setenv(KeyringEnv, spec)
	t.Setenv(MasterKeyEnv, legacy)
	box, err := FromEnv()
	if err != nil || box == nil {
		t.Fatalf("FromEnv = %v, %v", box, err)
	}
	sealed, err := box.Seal("primary-secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "v2:k1:") {
		t.Fatalf("Seal did not use primary kid: %q", sealed)
	}
	payload := strings.TrimPrefix(sealed, "v2:k1:")
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("v2 payload is not base64: %v", err)
	}
	if len(raw) < 12+16 { // GCM nonce (12) + tag (16)
		t.Fatalf("v2 payload too short: %d bytes", len(raw))
	}
	if plaintext, err := box.Open(sealed); err != nil || plaintext != "primary-secret" {
		t.Fatalf("Open(v2) = %q, %v", plaintext, err)
	}

	ring, err := NewKeyring(spec, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if plaintext, err := ring.OpenWithKeyID(sealed); err != nil || plaintext != "primary-secret" {
		t.Fatalf("Keyring.OpenWithKeyID(v2) = %q, %v", plaintext, err)
	}
	if got, err := ring.SealWithKeyID(""); err != nil || got != "" {
		t.Fatalf("SealWithKeyID(empty) = %q, %v", got, err)
	}
}

func TestKeyringRotationAndV1Decryption(t *testing.T) {
	key1 := mustGenerateKey(t)
	key2 := mustGenerateKey(t)
	legacy := mustGenerateKey(t)

	oldRing, err := NewKeyring("k1:"+key1, legacy)
	if err != nil {
		t.Fatal(err)
	}
	oldV2, err := oldRing.SealWithKeyID("secret-from-k1")
	if err != nil {
		t.Fatal(err)
	}
	legacyBox, err := New(legacy)
	if err != nil {
		t.Fatal(err)
	}
	oldV1, err := legacyBox.Seal("secret-from-v1")
	if err != nil {
		t.Fatal(err)
	}

	// Rotate: put k2 first as primary, keep k1 for decryption.
	rotated, err := NewKeyring("k2:"+key2+",k1:"+key1, legacy)
	if err != nil {
		t.Fatal(err)
	}
	newV2, err := rotated.SealWithKeyID("secret-from-k2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(newV2, "v2:k2:") {
		t.Fatalf("rotated primary not used: %q", newV2)
	}
	for _, tc := range []struct {
		sealed string
		want   string
	}{
		{oldV2, "secret-from-k1"},
		{newV2, "secret-from-k2"},
		{oldV1, "secret-from-v1"},
	} {
		got, err := rotated.OpenWithKeyID(tc.sealed)
		if err != nil || got != tc.want {
			t.Fatalf("Open(%q) = %q, %v; want %q", tc.sealed, got, err, tc.want)
		}
	}

	// After removing k1, its ciphertext must fail explicitly.
	finalRing, err := NewKeyring("k2:"+key2, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := finalRing.OpenWithKeyID(oldV2); err == nil || !strings.Contains(err.Error(), "unknown credential key id") {
		t.Fatalf("expected explicit unknown kid error, got %v", err)
	}
	if got, err := finalRing.OpenWithKeyID(newV2); err != nil || got != "secret-from-k2" {
		t.Fatalf("current kid failed: %q, %v", got, err)
	}
}

func TestKeyringErrorPaths(t *testing.T) {
	key1 := mustGenerateKey(t)
	key2 := mustGenerateKey(t)
	ring, err := NewKeyring("k1:"+key1, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := ring.SealWithKeyID("secret")
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.TrimPrefix(sealed, "v2:k1:")

	for _, tc := range []struct {
		name   string
		sealed string
		want   string
	}{
		{"unknown kid", "v2:k9:" + payload, "unknown credential key id"},
		{"empty kid", "v2::" + payload, "malformed v2"},
		{"missing payload", "v2:k1:", "malformed v2"},
		{"only prefix", "v2:", "malformed v2"},
		{"invalid base64", "v2:k1:!!!not-base64!!!", "decode sealed credential"},
		{"wrong key for kid", "v2:k1:" + base64.StdEncoding.EncodeToString([]byte("short")), "too short"},
		{"v1 without legacy key", "YWJjZGVmZ2hpamts", "requires " + MasterKeyEnv},
		{"tampered v2 payload", "v2:k1:" + payload[:len(payload)-4] + "AAAA", "open sealed credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ring.OpenWithKeyID(tc.sealed)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("OpenWithKeyID(%q) error = %v, want containing %q", tc.sealed, err, tc.want)
			}
		})
	}

	// Wrong key of correct length but different kid must fail authentication.
	other, err := NewKeyring("k1:"+key2, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.OpenWithKeyID(sealed); err == nil || !strings.Contains(err.Error(), "open sealed credential") {
		t.Fatalf("wrong key opened ciphertext: %v", err)
	}
}

func TestNewKeyringRejectsMalformedSpecifications(t *testing.T) {
	key := mustGenerateKey(t)
	for _, spec := range []string{
		"no-colon",
		":" + key,
		"k1:",
		"k1:" + key + ",k1:" + key,
		"k1:not-base64!!",
		"k1:c2hvcnQ=",
		"k1:a:b",
	} {
		if _, err := NewKeyring(spec, ""); err == nil {
			t.Errorf("spec %q was accepted", spec)
		}
	}
	if _, err := NewKeyring("", ""); err == nil {
		t.Fatal("empty keyring accepted")
	}
	if _, err := NewKeyring("", "not-base64!!"); err == nil {
		t.Fatal("invalid legacy key accepted")
	}

	t.Setenv(MasterKeyEnv, "")
	t.Setenv(KeyringEnv, "")
	ring, err := KeyringFromEnv()
	if err != nil || ring != nil {
		t.Fatalf("KeyringFromEnv without env = %v, %v", ring, err)
	}
	box, err := FromEnv()
	if err != nil || box != nil {
		t.Fatalf("FromEnv without env = %v, %v", box, err)
	}
	var nilBox *Box
	if _, err := nilBox.Seal("x"); err == nil {
		t.Fatal("nil Box sealed successfully")
	}
	if _, err := nilBox.Open("x"); err == nil {
		t.Fatal("nil Box opened successfully")
	}
}

func TestKeyringV2BindsKeyIDAsAAD(t *testing.T) {
	key1 := mustGenerateKey(t)
	key2 := mustGenerateKey(t)
	ring, err := NewKeyring("k1:"+key1+",k2:"+key2, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := ring.SealWithKeyID("bound-secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "v2:k1:") {
		t.Fatalf("sealed = %q, want v2:k1 prefix", sealed)
	}
	payload := strings.TrimPrefix(sealed, "v2:k1:")
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	aead := ring.keys["k1"]
	nonce, ciphertext := raw[:aead.NonceSize()], raw[aead.NonceSize():]
	if _, err := aead.Open(nil, nonce, ciphertext, nil); err == nil {
		t.Fatal("new v2 ciphertext must not open without key ID AAD")
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, v2AAD("k1"))
	if err != nil || string(plaintext) != "bound-secret" {
		t.Fatalf("open with key ID AAD = %q, %v", plaintext, err)
	}

	// Relabelling the payload under another known kid must fail.
	if _, err := ring.OpenWithKeyID("v2:k2:" + payload); err == nil {
		t.Fatal("ciphertext relabelled to another kid opened successfully")
	}
	if got, err := ring.OpenWithKeyID(sealed); err != nil || got != "bound-secret" {
		t.Fatalf("OpenWithKeyID(bound) = %q, %v", got, err)
	}
}

func TestKeyringV2AcceptsLegacyCiphertextWithoutAAD(t *testing.T) {
	key := mustGenerateKey(t)
	ring, err := NewKeyring("k1:"+key, "")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := sealWithAEAD(ring.keys["k1"], "stored-before-aad", nil)
	if err != nil {
		t.Fatal(err)
	}
	legacy := "v2:k1:" + payload
	got, err := ring.OpenWithKeyID(legacy)
	if err != nil || got != "stored-before-aad" {
		t.Fatalf("OpenWithKeyID(legacy v2) = %q, %v", got, err)
	}
	// Wrong kid must still fail even for legacy no-AAD ciphertexts.
	if _, err := ring.OpenWithKeyID("v2:k9:" + payload); err == nil || !strings.Contains(err.Error(), "unknown credential key id") {
		t.Fatalf("legacy ciphertext under unknown kid: %v", err)
	}
	// AAD-bound open must not accept the legacy ciphertext either.
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	aead := ring.keys["k1"]
	nonce, ciphertext := raw[:aead.NonceSize()], raw[aead.NonceSize():]
	if _, err := aead.Open(nil, nonce, ciphertext, v2AAD("k1")); err == nil {
		t.Fatal("legacy no-AAD ciphertext unexpectedly matched AAD open")
	}
}
