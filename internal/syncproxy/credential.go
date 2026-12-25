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
	"downstream credential decryption is unavailable; set ESB_CREDENTIAL_KEY on the proxy")

var (
	credentialBoxOnce sync.Once
	credentialBox     *secretbox.Box
)

// credentialCipher returns the shared credential cipher, reading the master
// key from the environment on first use. A missing key leaves the cipher
// unavailable, which surfaces as an explicit error when a service actually
// needs downstream authentication.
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

// openCredential decrypts a stored downstream credential. A plain value that
// was never encrypted is returned unchanged so that a configuration written
// before encryption was enabled keeps working.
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
