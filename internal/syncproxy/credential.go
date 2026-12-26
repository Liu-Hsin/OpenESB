package syncproxy

import (
	"errors"
	"strings"
	"sync"

	"github.com/openesb/forwardmq/pkg/secretbox"
)

// errCredentialUnavailable reports that the deployment has no master key
// configured, so stored credentials cannot be decrypted.
var errCredentialUnavailable = errors.New(
	"downstream credential decryption is unavailable; set ESB_CREDENTIAL_KEY or ESB_CREDENTIAL_KEYS on the proxy")

var (
	credentialBoxOnce sync.Once
	credentialBox     *secretbox.Box
)

// credentialCipher returns the shared credential cipher, reading the keyring
// from ESB_CREDENTIAL_KEY / ESB_CREDENTIAL_KEYS on first use and caching it via
// sync.Once. A missing key leaves the cipher unavailable, which surfaces as an
// explicit error when a service needs downstream authentication. Because the
// cipher is cached, keyring rotation requires restarting the proxy processes
// (online rotation takes effect on esb-admin, which reloads the keyring per
// operation).
func credentialCipher() *secretbox.Box {
	credentialBoxOnce.Do(func() {
		box, err := secretbox.FromEnv()
		if err != nil {
			return
		}
		credentialBox = box
	})
	return credentialBox
}

// openCredential decrypts a stored downstream credential produced by
// secretbox.Seal (v2 "v2:kid:" ciphertext or v1 compatible ciphertext).
// An unencrypted plaintext value is NOT passed through: it fails decryption
// and the service's outbound authentication will report an error.
func openCredential(stored string) (string, error) {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" {
		return "", nil
	}
	box := credentialCipher()
	if box == nil {
		return "", errCredentialUnavailable
	}
	opened, err := box.Open(trimmed)
	if err != nil {
		return "", err
	}
	return opened, nil
}
