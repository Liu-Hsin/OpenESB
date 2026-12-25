package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/internal/queue"
	"github.com/openesb/forwardmq/pkg/contract"
)

type mockQueueStore struct {
	messages []*contract.Message
}

func (s *mockQueueStore) Enqueue(_ context.Context, msg *contract.Message) (int64, error) {
	s.messages = append(s.messages, msg)
	return 0, nil
}

func (*mockQueueStore) Fetch(context.Context, int32, int64, int) ([]*contract.Message, error) {
	return []*contract.Message{}, nil
}

func (*mockQueueStore) Commit(context.Context, int32, int64) error {
	return nil
}

func (*mockQueueStore) PutDLQ(context.Context, *contract.Message, string) error {
	return nil
}

func (*mockQueueStore) PartitionCount() int { return 16 }
func (*mockQueueStore) Ready() bool         { return true }
func (*mockQueueStore) Stats() []queue.PartitionStats {
	return []queue.PartitionStats{{Partition: 0}}
}

func TestPostMessageResponseAndIdempotency(t *testing.T) {
	store := &mockQueueStore{}
	ingress := NewIngress(IngressConfig{APIKeys: map[string]string{"producer": "secret"}}, store)
	body := `{"target_url":"https://api.example.test/hook","method":"POST","body":"aGk=","idempotency_key":"event-1"}`

	first := postSigned(ingress, body, "secret")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first response status=%d body=%s", first.Code, first.Body.String())
	}
	var firstResponse messageResponse
	if err := json.Unmarshal(first.Body.Bytes(), &firstResponse); err != nil {
		t.Fatal(err)
	}
	if firstResponse.Code != 0 || firstResponse.MessageID == "" || firstResponse.Offset != 0 {
		t.Fatalf("first response missing zero-valued fields: %#v", firstResponse)
	}
	if len(store.messages) != 1 || store.messages[0].Headers["X-Trace-Id"] == "" {
		t.Fatalf("accepted message not recorded with trace id: %#v", store.messages)
	}

	second := postSigned(ingress, body, "secret")
	var secondResponse messageResponse
	if err := json.Unmarshal(second.Body.Bytes(), &secondResponse); err != nil {
		t.Fatal(err)
	}
	if second.Code != http.StatusAccepted || secondResponse.MessageID != firstResponse.MessageID || len(store.messages) != 1 {
		t.Fatalf("duplicate response=%#v status=%d enqueue count=%d", secondResponse, second.Code, len(store.messages))
	}
}

func TestPostMessageRejectsInvalidSignature(t *testing.T) {
	ingress := NewIngress(IngressConfig{APIKeys: map[string]string{"producer": "secret"}}, &mockQueueStore{})
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{}`))
	request.Header.Set("X-API-Key", "producer")
	request.Header.Set("X-Timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	request.Header.Set("X-Signature", "00")
	response := httptest.NewRecorder()
	ingress.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":40101`) {
		t.Fatalf("unauthorized response status=%d body=%s", response.Code, response.Body.String())
	}
}

func postSigned(ingress *Ingress, body, secret string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	request.Header.Set("X-API-Key", "producer")
	request.Header.Set("X-Timestamp", timestamp)
	request.Header.Set("X-Signature", sign(secret, timestamp, []byte(body)))
	response := httptest.NewRecorder()
	ingress.Handler().ServeHTTP(response, request)
	return response
}
