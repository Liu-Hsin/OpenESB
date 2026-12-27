package admin

import (
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestValidSystemRejectsDotPathSegments(t *testing.T) {
	for _, code := range []string{".", "..", " .. ", "."} {
		if validSystem(esb.System{SystemCode: code}) {
			t.Errorf("system code %q must be rejected", code)
		}
	}
	for _, code := range []string{"A", "A.B", "...", "_svc", "sys-1"} {
		if !validSystem(esb.System{SystemCode: code}) {
			t.Errorf("system code %q should be accepted", code)
		}
	}
	if validSystem(esb.System{SystemCode: strings.Repeat("a", 129)}) {
		t.Error("129-char system code must be rejected")
	}
	if !validSystem(esb.System{SystemCode: strings.Repeat("a", 128)}) {
		t.Error("128-char system code should be accepted")
	}
}
