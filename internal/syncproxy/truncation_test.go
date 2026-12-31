package syncproxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestTruncatedUpstreamResponseReturns502NotOriginalStatus(t *testing.T) {
	payload := strings.Repeat("x", 128)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, payload)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	cfg := HandlerConfig{
		Logger:       slog.New(slog.NewJSONHandler(io.Discard, nil)),
		MaxBodyBytes: 32,
	}
	handler := NewHandler(cfg, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, audit)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(""))

	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "ESB_50201") {
		t.Fatalf("body missing ESB_50201: %s", response.Body.String())
	}
	logs := audit.snapshot()
	if len(logs) != 1 {
		t.Fatalf("audit logs = %d, want 1", len(logs))
	}
	if logs[0].ESBStatus != "UPSTREAM_ERROR" || logs[0].RespStatus != http.StatusOK {
		t.Fatalf("audit status=%s resp_status=%d, want UPSTREAM_ERROR/200", logs[0].ESBStatus, logs[0].RespStatus)
	}
	if !strings.Contains(logs[0].ErrorMsg, "exceeded configured body limit") {
		t.Fatalf("audit error_msg=%q", logs[0].ErrorMsg)
	}
}

func TestCompleteUpstreamResponseStillReturnsOriginalStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	handler := NewHandler(HandlerConfig{
		Logger:       slog.New(slog.NewJSONHandler(io.Discard, nil)),
		MaxBodyBytes: 64,
	}, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, &testAuditRepo{})

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(""))
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), `"ok":true`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestSystemCodeFromPathRejectsOverlongCode(t *testing.T) {
	if _, err := systemCodeFromPath("/Esb/Service/" + strings.Repeat("a", 128)); err != nil {
		t.Fatalf("128-char system code rejected: %v", err)
	}
	if code, err := systemCodeFromPath("/Esb/Service/" + strings.Repeat("a", 129)); err == nil {
		t.Fatalf("129-char system code accepted as %q", code)
	}
}

func TestServeHTTPRejectsOverlongSystemCodeWithAudit(t *testing.T) {
	audit := &testAuditRepo{}
	handler := newTestHandler("http://127.0.0.1:1", audit)
	request := httptest.NewRequest(http.MethodPost, "/Esb/Service/"+strings.Repeat("a", 129), strings.NewReader(`{}`))
	request.Header.Set("X-ESB-System-Name", "A")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", "req-overlong-code")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "ESB_40401") {
		t.Fatalf("overlong system code response=%d %s", response.Code, response.Body.String())
	}
	if len(audit.snapshot()) != 1 || audit.snapshot()[0].ESBStatus != "REJECTED" {
		t.Fatalf("overlong system code audit=%+v", audit.snapshot())
	}
}

func TestServeHTTPTruncatesAuditSrcPathTo512Runes(t *testing.T) {
	for _, tc := range []struct {
		name string
		pad  string
	}{
		{"ascii", strings.Repeat("a", 1200)},
		{"multibyte", strings.Repeat("é", 600)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			audit := &testAuditRepo{}
			handler := newTestHandler("http://127.0.0.1:1", audit)
			uri := "/Esb/Service/A?pad=" + tc.pad
			request := httptest.NewRequest(http.MethodPost, uri, strings.NewReader(`{}`))
			request.Header.Set("X-ESB-System-Name", "A")
			request.Header.Set("X-ESB-Service-Id", "SVC")
			request.Header.Set("X-ESB-Request-Id", "req-long-uri")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			logs := audit.snapshot()
			if len(logs) != 1 {
				t.Fatalf("audit logs=%d, want 1", len(logs))
			}
			src := logs[0].SrcPath
			if !utf8.ValidString(src) {
				t.Fatalf("src_path is not valid UTF-8: %q", src)
			}
			if got := utf8.RuneCountInString(src); got != maxSrcPathRunes {
				t.Fatalf("src_path runes=%d, want %d", got, maxSrcPathRunes)
			}
			if !strings.HasPrefix(src, "/Esb/Service/A?pad=") {
				t.Fatalf("src_path prefix lost: %q", src)
			}
		})
	}
}

func TestTruncateErrorMsgPassesShortMessagesThrough(t *testing.T) {
	short := "upstream returned HTTP 502"
	if got := truncateErrorMsg(short); got != short {
		t.Fatalf("truncateErrorMsg(%q) = %q, want unchanged", short, got)
	}
	exactly := strings.Repeat("a", maxErrorMsgRunes)
	if got := truncateErrorMsg(exactly); got != exactly {
		t.Fatalf("message at the rune limit must stay unchanged")
	}
}

func TestTruncateErrorMsgCutsOversizedMessagesAt512Runes(t *testing.T) {
	long := strings.Repeat("a", maxErrorMsgRunes+100)
	got := truncateErrorMsg(long)
	if want := strings.Repeat("a", maxErrorMsgRunes) + "...[truncated]"; got != want {
		t.Fatalf("truncateErrorMsg cut to %d runes, want %d with marker", utf8.RuneCountInString(got), maxErrorMsgRunes)
	}
}

func TestTruncateErrorMsgCountsRunesNotBytes(t *testing.T) {
	// Each 'é' is two bytes, so a byte-based cut would truncate too early.
	long := strings.Repeat("é", maxErrorMsgRunes+50)
	got := truncateErrorMsg(long)
	if want := strings.Repeat("é", maxErrorMsgRunes) + "...[truncated]"; got != want {
		t.Fatalf("truncateErrorMsg must truncate by runes, not bytes")
	}
}
