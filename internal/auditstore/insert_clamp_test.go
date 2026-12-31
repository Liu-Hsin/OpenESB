package auditstore

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/openesb/forwardmq/pkg/esb"
)

func TestClampErrorMsgPassesShortMessagesThrough(t *testing.T) {
	if got := clampErrorMsg("upstream returned HTTP 502"); got != "upstream returned HTTP 502" {
		t.Fatalf("clampErrorMsg changed a short message: %q", got)
	}
	exactly := strings.Repeat("a", maxErrorMsgColumnRunes)
	if got := clampErrorMsg(exactly); got != exactly {
		t.Fatalf("message at the rune limit must stay unchanged")
	}
}

func TestClampErrorMsgCutsOversizedMessagesAt512Runes(t *testing.T) {
	// Each rune is three bytes, so this also proves the cut never splits a
	// multi-byte UTF-8 sequence.
	long := strings.Repeat("报", maxErrorMsgColumnRunes+100)
	want := strings.Repeat("报", maxErrorMsgColumnRunes) + "...[truncated]"
	if got := clampErrorMsg(long); got != want {
		t.Fatalf("clampErrorMsg = %d runes, want 512 with marker", len([]rune(got)))
	}
}

func TestInsertClampsOversizedErrorMsg(t *testing.T) {
	store, mock := mockStore(t)
	long := strings.Repeat("报", maxErrorMsgColumnRunes+100)
	want := strings.Repeat("报", maxErrorMsgColumnRunes) + "...[truncated]"
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).
		WithArgs("req-clamp", "A", "SVC", "/Esb/Service/A", "",
			"POST", `{}`, `{}`, "", nil, "", nil, "UPSTREAM_ERROR", int64(0), want, nil, 1, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	call := &esb.CallLog{
		RequestID: "req-clamp", SystemCode: "A", ServiceID: "SVC",
		SrcPath: "/Esb/Service/A", HTTPMethod: "POST",
		ESBStatus: "UPSTREAM_ERROR", ErrorMsg: long,
	}
	if _, err := store.Insert(context.Background(), call); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if call.ErrorMsg != long {
		t.Fatalf("Insert must clamp only the value it writes, not mutate the caller's log")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
