package admin

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/esb"
)

func referenceValidService() esb.Service {
	return esb.Service{
		SystemID: 1, ServiceID: "SVC", ServiceName: "Service",
		TargetURL: "https://api.example.com/v1", HTTPMethod: "POST",
		TimeoutMS: 10000,
	}
}

func TestValidServiceTargetURLRuneLimit(t *testing.T) {
	h := &handler{cfg: AdminConfig{StrictSSRF: true}.withDefaults()}
	base := "https://api.example.com/"

	exact := referenceValidService()
	exact.TargetURL = base + strings.Repeat("a", 2048-len(base))
	if utf8.RuneCountInString(exact.TargetURL) != 2048 {
		t.Fatalf("test setup rune count = %d", utf8.RuneCountInString(exact.TargetURL))
	}
	if !h.validService(exact) {
		t.Fatal("2048-rune target URL rejected")
	}

	over := referenceValidService()
	over.TargetURL = base + strings.Repeat("a", 2049-len(base))
	if h.validService(over) {
		t.Fatal("2049-rune ASCII target URL accepted")
	}

	multiOver := referenceValidService()
	multiOver.TargetURL = base + strings.Repeat("é", 2025)
	if utf8.RuneCountInString(multiOver.TargetURL) != 2049 {
		t.Fatalf("multibyte rune count = %d", utf8.RuneCountInString(multiOver.TargetURL))
	}
	if h.validService(multiOver) {
		t.Fatal("2049-rune multibyte target URL accepted")
	}

	multiExact := referenceValidService()
	multiExact.TargetURL = base + strings.Repeat("é", 2024)
	if !h.validService(multiExact) {
		t.Fatal("2048-rune multibyte target URL rejected")
	}
}

func TestValidServiceRejectsTransformSourcePrefixConflicts(t *testing.T) {
	h := &handler{cfg: AdminConfig{StrictSSRF: true}.withDefaults()}
	rule := func(ruleJSON string) bool {
		service := referenceValidService()
		service.TransformRuleJSON = ruleJSON
		return h.validService(service)
	}
	for _, tc := range []struct {
		name string
		rule string
		want bool
	}{
		{"request parent and child", `{"request_map":{"a":"x","a.b":"y"}}`, false},
		{"response parent and child", `{"response_map":{"a.b":"y","a":"x"}}`, false},
		{"deep nested prefix", `{"request_map":{"a.b":"x","a.b.c":"y"}}`, false},
		{"dash sibling still conflicts with parent", `{"request_map":{"a":"x","a-b":"y","a.b":"z"}}`, false},
		{"dot boundary required", `{"request_map":{"a":"x","ab":"y"}}`, true},
		{"siblings", `{"request_map":{"a.b":"x","a.c":"y","d":"z"}}`, true},
		{"valid mappings in both maps", `{"request_map":{"a":"x"},"response_map":{"b":"y"}}`, true},
	} {
		if got := rule(tc.rule); got != tc.want {
			t.Errorf("%s: validService=%v, want %v", tc.name, got, tc.want)
		}
	}
}
