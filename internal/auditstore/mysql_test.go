package auditstore

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/openesb/forwardmq/pkg/esb"
)

func mockStore(t *testing.T) (*MySQLStore, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &MySQLStore{db: db}, mock
}

func TestInsertAndExistsSuccessfulRequest(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).
		WithArgs("req-1", "A", "SVC", "/Esb/Service/A", "https://api.example.test",
			"POST", `{"X-Test":"v"}`, `{"q":["one"]}`, "request", `{"Content-Type":"text/plain"}`,
			"response", 200, "OK", int64(12), nil, nil, 1, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(7, 1))
	call := &esb.CallLog{
		RequestID: "req-1", SystemCode: "A", ServiceID: "SVC", SrcPath: "/Esb/Service/A",
		TargetURL: "https://api.example.test", HTTPMethod: "POST",
		ReqHeaders: map[string]string{"X-Test": "v"},
		ReqParams:  map[string][]string{"q": {"one"}},
		ReqBody:    "request", RespHeaders: map[string]string{"Content-Type": "text/plain"},
		RespBody: "response", RespStatus: 200, ESBStatus: "OK", DurationMS: 12,
	}
	id, err := store.Insert(context.Background(), call)
	if err != nil || id != 7 || call.ID != 7 || call.CreatedAt == 0 {
		t.Fatalf("Insert id=%d call=%+v err=%v", id, call, err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS(")).
		WithArgs("A", "req-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1")
	if err != nil || !exists {
		t.Fatalf("ExistsSuccessfulRequest=%v, %v", exists, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExistsSuccessfulRequestScopesToSystemCode(t *testing.T) {
	store, mock := mockStore(t)
	// The lookup must constrain both system_name and request_id so a request
	// id that succeeded for one calling system cannot block another system.
	expectation := `system_name = \? AND request_id = \? AND esb_status = 'OK'`
	mock.ExpectQuery(expectation).
		WithArgs("A", "req-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(0))
	mock.ExpectQuery(expectation).
		WithArgs("B", "req-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1"); err != nil || exists {
		t.Fatalf("same id for system A: exists=%v err=%v", exists, err)
	}
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "B", "req-1"); err != nil || !exists {
		t.Fatalf("same id for system B: exists=%v err=%v", exists, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestQueryUsesParameterizedFiltersAndScansJSON(t *testing.T) {
	store, mock := mockStore(t)
	query := esb.LogQuery{
		StartTime:  time.UnixMilli(1700000000000).UnixMilli(),
		SystemCode: "A' OR 1=1 --", ServiceID: "SVC", Page: 2, PageSize: 25,
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM esb_call_log WHERE created_at >= ? AND system_name = ? AND service_id = ?")).
		WithArgs(sqlmock.AnyArg(), query.SystemCode, query.ServiceID).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(27))
	mock.ExpectQuery(regexp.QuoteMeta("ORDER BY id DESC LIMIT ? OFFSET ?")).
		WithArgs(sqlmock.AnyArg(), query.SystemCode, query.ServiceID, 25, 25).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "request_id", "system_name", "service_id", "src_path", "target_url",
			"http_method", "req_headers_json", "req_params_json", "req_body",
			"resp_headers_json", "resp_body", "resp_status", "esb_status", "duration_ms",
			"error_msg", "retry_of_request_id", "attempt_no", "created_at",
		}).AddRow(2, "req-2", "A", "SVC", "/Esb/Service/A", "https://api.example.test",
			"POST", `{"X-Test":"v"}`, `{"q":["1","2"]}`, "req", `{"Content-Type":"text/plain"}`,
			"resp", 202, "OK", 34, nil, "req-1", 2, int64(1700000000123)))
	items, total, err := store.Query(context.Background(), query)
	if err != nil || total != 27 || len(items) != 1 {
		t.Fatalf("Query items=%d total=%d err=%v", len(items), total, err)
	}
	if items[0].ReqHeaders["X-Test"] != "v" || len(items[0].ReqParams["q"]) != 2 ||
		items[0].RetryOfRequestID != "req-1" || items[0].CreatedAt != 1700000000123 {
		t.Fatalf("scanned call log = %+v", items[0])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestGetByIDMapsMissingRecord(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("FROM esb_call_log WHERE id = ?")).
		WithArgs(int64(20)).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := store.GetByID(context.Background(), 20); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("GetByID error = %v, want ErrNotFound", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
