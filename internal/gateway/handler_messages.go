package gateway

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

const maxRequestBody = 2 << 20

type messageRequest struct {
	TargetURL      string            `json:"target_url"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers"`
	Body           string            `json:"body"`
	IdempotencyKey string            `json:"idempotency_key"`
	MaxAttempts    int32             `json:"max_attempts"`
}

type messageResponse struct {
	Code      int    `json:"code"`
	MessageID string `json:"message_id"`
	Partition int32  `json:"partition"`
	Offset    int64  `json:"offset"`
}

type errorResponse struct {
	Code       int    `json:"code"`
	Message    string `json:"message"`
	RetryAfter int    `json:"retry_after,omitempty"`
}

func (i *Ingress) handleMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, contract.CodeInvalidParam, "method not allowed", 0)
		return
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, contract.CodeInvalidParam, "invalid request body", 0)
		return
	}
	if len(body) > maxRequestBody {
		writeError(w, http.StatusRequestEntityTooLarge, contract.CodeInvalidParam, "request body too large", 0)
		return
	}
	apiKey := r.Header.Get("X-API-Key")
	now := time.Now()
	if !i.authenticate(apiKey, r.Header.Get("X-Timestamp"), r.Header.Get("X-Signature"), body, now) {
		writeError(w, http.StatusUnauthorized, contract.CodeUnauthorized, "unauthorized", 0)
		return
	}
	allowed, retryAfter := i.limiter.allow(apiKey, now)
	if !allowed {
		seconds := int(retryAfter.Round(time.Second).Seconds())
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
		writeError(w, http.StatusTooManyRequests, contract.CodeRateLimited, "rate limited", seconds)
		return
	}

	var input messageRequest
	if err := decodeRequest(body, &input); err != nil {
		writeError(w, http.StatusBadRequest, contract.CodeInvalidParam, "invalid JSON request", 0)
		return
	}
	msg, err := validateRequest(input)
	if err != nil {
		writeError(w, http.StatusBadRequest, contract.CodeInvalidParam, "invalid message parameters", 0)
		return
	}
	partition, err := routeMessage(msg.TargetURL, i.storePartitions())
	if err != nil {
		writeError(w, http.StatusBadRequest, contract.CodeInvalidParam, "invalid target URL", 0)
		return
	}
	traceID, err := newUUIDv7()
	if err != nil {
		writeError(w, http.StatusInternalServerError, contract.CodeInternal, "internal error", 0)
		return
	}
	messageID, err := newUUIDv7()
	if err != nil {
		writeError(w, http.StatusInternalServerError, contract.CodeInternal, "internal error", 0)
		return
	}
	for key := range msg.Headers {
		if strings.EqualFold(key, "X-Trace-Id") {
			delete(msg.Headers, key)
		}
	}
	msg.Headers["X-Trace-Id"] = traceID
	msg.ID = messageID
	msg.CreatedAt = now.UnixMilli()

	var reservation *idempotentEntry
	if msg.IdempotencyKey != "" {
		key := apiKey + "\x00" + msg.IdempotencyKey
		entry, owner, err := i.idempotency.reserve(r.Context(), key)
		if err != nil {
			writeError(w, http.StatusInternalServerError, contract.CodeInternal, "idempotency capacity exhausted", 0)
			return
		}
		if !owner {
			i.metrics.recordEnqueue(entry.partition, contract.CodeOK)
			writeJSON(w, http.StatusAccepted, messageResponse{
				Code: contract.CodeOK, MessageID: entry.messageID,
				Partition: entry.partition, Offset: entry.offset,
			})
			return
		}
		reservation = entry
	}
	if i.store == nil {
		if reservation != nil {
			i.idempotency.rollback(reservation)
		}
		i.metrics.recordEnqueue(partition, contract.CodeInternal)
		writeError(w, http.StatusInternalServerError, contract.CodeInternal, "queue store unavailable", 0)
		return
	}

	offset, err := i.store.Enqueue(r.Context(), msg)
	if err != nil {
		if reservation != nil {
			i.idempotency.rollback(reservation)
		}
		status, code, message := mapStoreError(err)
		if code == contract.CodeQueueFull {
			w.Header().Set("Retry-After", "1")
		}
		i.metrics.recordEnqueue(partition, code)
		gatewayLogger.Error("message enqueue failed", "ts", time.Now().UnixMilli(),
			"trace_id", traceID, "partition", partition, "code", code, "error", err)
		retry := 0
		if code == contract.CodeQueueFull {
			retry = 1
		}
		writeError(w, status, code, message, retry)
		return
	}
	if reservation != nil {
		i.idempotency.complete(reservation, offset, partition, messageID)
	}
	i.metrics.recordEnqueue(partition, contract.CodeOK)
	gatewayLogger.Info("message accepted", "ts", time.Now().UnixMilli(), "trace_id", traceID,
		"message_id", messageID, "partition", partition, "offset", offset)
	writeJSON(w, http.StatusAccepted, messageResponse{
		Code: contract.CodeOK, MessageID: messageID, Partition: partition, Offset: offset,
	})
}

func decodeRequest(body []byte, target *messageRequest) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request body contains trailing JSON")
	}
	return nil
}

func routeMessage(target string, partitions int) (int32, error) {
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || partitions < 1 {
		return 0, contract.ErrInvalidParam
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(strings.ToLower(u.Hostname())))
	return int32(hash.Sum32() % uint32(partitions)), nil
}

func (i *Ingress) storePartitions() int {
	if provider, ok := i.store.(interface{ PartitionCount() int }); ok {
		return provider.PartitionCount()
	}
	return 16
}

func newUUIDv7() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	ms := uint64(time.Now().UnixMilli())
	value[0] = byte(ms >> 40)
	value[1] = byte(ms >> 32)
	value[2] = byte(ms >> 24)
	value[3] = byte(ms >> 16)
	value[4] = byte(ms >> 8)
	value[5] = byte(ms)
	value[6] = (value[6] & 0x0f) | 0x70
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := make([]byte, hex.EncodedLen(len(value)))
	hex.Encode(encoded, value[:])
	return string(encoded[:8]) + "-" + string(encoded[8:12]) + "-" +
		string(encoded[12:16]) + "-" + string(encoded[16:20]) + "-" +
		string(encoded[20:]), nil
}

func mapStoreError(err error) (int, int, string) {
	switch {
	case errors.Is(err, contract.ErrQueueFull):
		return http.StatusTooManyRequests, contract.CodeQueueFull, "queue full"
	case errors.Is(err, contract.ErrRateLimited):
		return http.StatusTooManyRequests, contract.CodeRateLimited, "rate limited"
	case errors.Is(err, contract.ErrInvalidParam):
		return http.StatusBadRequest, contract.CodeInvalidParam, "invalid message parameters"
	case errors.Is(err, contract.ErrUnauthorized):
		return http.StatusUnauthorized, contract.CodeUnauthorized, "unauthorized"
	default:
		return http.StatusInternalServerError, contract.CodeInternal, "internal error"
	}
}
