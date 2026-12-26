package syncproxy

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestCredentialUnavailableMessageMentionsBothKeyEnvVars(t *testing.T) {
	t.Setenv("ESB_CREDENTIAL_KEY", "")
	t.Setenv("ESB_CREDENTIAL_KEYS", "")
	credentialBoxOnce = sync.Once{}
	credentialBox = nil
	t.Cleanup(func() {
		credentialBoxOnce = sync.Once{}
		credentialBox = nil
	})

	msg := errCredentialUnavailable.Error()
	for _, want := range []string{"ESB_CREDENTIAL_KEY", "ESB_CREDENTIAL_KEYS"} {
		if !strings.Contains(msg, want) {
			t.Errorf("errCredentialUnavailable missing %q: %s", want, msg)
		}
	}
	if _, err := openCredential("v2:k1:not-configured"); !errors.Is(err, errCredentialUnavailable) {
		t.Fatalf("openCredential err=%v, want errCredentialUnavailable", err)
	}
}
