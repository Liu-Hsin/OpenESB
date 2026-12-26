package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/password"
)

func loginAttemptDuration(t *testing.T, handler http.Handler, username, secret string) (int, string, time.Duration) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"username":"`+username+`","password":"`+secret+`"}`))
	response := httptest.NewRecorder()
	start := time.Now()
	handler.ServeHTTP(response, request)
	elapsed := time.Since(start)
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	code, _ := body["code"].(string)
	return response.Code, code, elapsed
}

func medianDuration(values []time.Duration) time.Duration {
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[len(sorted)/2]
}

func TestLoginDoesNotLeakAccountExistenceByTiming(t *testing.T) {
	// Pre-compute the dummy hash so its sync.Once initialization is not
	// charged to the first measured attempt.
	password.VerifyDummy("warmup")

	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "correct-pw", esb.RoleOperator, true)
	broken := repo.seedAccount(t, "broken", "unused", esb.RoleViewer, true)
	broken.PasswordHash = "malformed-hash"
	if err := repo.UpdateAccount(context.Background(), broken); err != nil {
		t.Fatal(err)
	}
	handler := accountHandler(repo)

	missing := make([]time.Duration, 0, 3)
	existingWrong := make([]time.Duration, 0, 3)
	fastBaseline := make([]time.Duration, 0, 3)
	for i := 0; i < 3; i++ {
		for _, step := range []struct {
			user   string
			secret string
			out    *[]time.Duration
		}{
			{"ghost", "wrong-pw", &missing},
			{"alice", "wrong-pw", &existingWrong},
			{"broken", "wrong-pw", &fastBaseline},
		} {
			code, errCode, elapsed := loginAttemptDuration(t, handler, step.user, step.secret)
			if code != http.StatusUnauthorized || errCode != "INVALID_CREDENTIALS" {
				t.Fatalf("%s login = %d %s", step.user, code, errCode)
			}
			*step.out = append(*step.out, elapsed)
		}
	}

	missingMedian := medianDuration(missing)
	existingMedian := medianDuration(existingWrong)
	fastMedian := medianDuration(fastBaseline)

	// Explicit assertions: both paths burn full PBKDF2 work (far above the
	// short-circuit baseline) and are within a generous ratio of each other.
	if missingMedian < 5*time.Millisecond || existingMedian < 5*time.Millisecond {
		t.Fatalf("PBKDF2 verification skipped: missing=%v existing=%v", missingMedian, existingMedian)
	}
	if missingMedian < 5*fastMedian || existingMedian < 5*fastMedian {
		t.Fatalf("missing/existing paths must be much slower than fast-fail baseline: missing=%v existing=%v fast=%v",
			missingMedian, existingMedian, fastMedian)
	}
	ratio := float64(missingMedian) / float64(existingMedian)
	if ratio < 0.4 || ratio > 2.5 {
		t.Fatalf("timing side channel remains: missing=%v existing=%v ratio=%.2f",
			missingMedian, existingMedian, ratio)
	}

	// Valid credentials still succeed.
	code, _, elapsed := loginAttemptDuration(t, handler, "alice", "correct-pw")
	if code != http.StatusOK {
		t.Fatalf("correct password rejected: %d", code)
	}
	_ = elapsed

	// Disabled accounts must also perform the dummy verification.
	disabled := repo.seedAccount(t, "disabled-user", "correct-pw", esb.RoleViewer, false)
	_ = disabled
	for i := 0; i < 2; i++ {
		code, _, elapsed := loginAttemptDuration(t, handler, "disabled-user", "wrong-pw")
		if code != http.StatusUnauthorized || elapsed < 5*time.Millisecond {
			t.Fatalf("disabled account leaked timing: code=%d elapsed=%v", code, elapsed)
		}
	}
}
