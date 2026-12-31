package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/esb"
)

func (h *handler) handleSystems(w http.ResponseWriter, r *http.Request) {
	if h.cfgRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "REPOSITORY_UNAVAILABLE", "configuration repository unavailable")
		return
	}
	id, isCollection := parseResourceID(r.URL.Path, "/api/systems")
	switch {
	case r.Method == http.MethodGet && isCollection:
		items, err := h.cfgRepo.ListSystems(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "INTERNAL", "could not list systems")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case r.Method == http.MethodPost && isCollection:
		var input esb.System
		if err := decodeJSON(r, &input); err != nil || !validSystem(input) {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid system")
			return
		}
		input.ID = 0
		if err := h.cfgRepo.CreateSystem(r.Context(), &input); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "system.create", "system", strconv.FormatInt(input.ID, 10),
			fmt.Sprintf("system_code=%s enabled=%t", input.SystemCode, input.Enabled))
		writeJSON(w, http.StatusCreated, input)
	case r.Method == http.MethodPut && !isCollection:
		var input esb.System
		if err := decodeJSON(r, &input); err != nil || id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid system")
			return
		}
		input.ID = id
		if !validSystem(input) {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid system")
			return
		}
		if err := h.cfgRepo.UpdateSystem(r.Context(), &input); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "system.update", "system", strconv.FormatInt(id, 10),
			fmt.Sprintf("system_code=%s enabled=%t", input.SystemCode, input.Enabled))
		writeJSON(w, http.StatusOK, input)
	case r.Method == http.MethodDelete && !isCollection:
		if id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid system id")
			return
		}
		if err := h.cfgRepo.DeleteSystem(r.Context(), id); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "system.delete", "system", strconv.FormatInt(id, 10), "")
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

func validSystem(s esb.System) bool {
	code := strings.TrimSpace(s.SystemCode)
	if code == "" || code == "." || code == ".." || len(code) > 128 ||
		len(s.Description) > 4096 || !utf8.ValidString(code) || !utf8.ValidString(s.Description) {
		return false
	}
	for _, char := range code {
		if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' || char == '.') {
			return false
		}
	}
	return true
}

func parseResourceID(path, prefix string) (int64, bool) {
	remainder := strings.TrimPrefix(path, prefix)
	if remainder == "" {
		return 0, true
	}
	remainder = strings.Trim(remainder, "/")
	if strings.Contains(remainder, "/") {
		return 0, false
	}
	id, err := strconv.ParseInt(remainder, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, false
}

func decodeJSON(r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request contains multiple JSON values")
		}
		return err
	}
	return nil
}

func mapRepoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, esb.ErrDuplicate):
		writeError(w, http.StatusConflict, "DUPLICATE", "duplicate record")
	case errors.Is(err, esb.ErrSystemHasServices):
		writeError(w, http.StatusConflict, "SYSTEM_HAS_SERVICES", "system still has services")
	case errors.Is(err, esb.ErrNotFound):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "record not found")
	case errors.Is(err, esb.ErrLastAdmin):
		// The repository-level last-admin guard tripped (for example the
		// pre-check raced with a concurrent demotion). Surface the exact
		// response the API pre-check would have produced.
		writeError(w, http.StatusConflict, "LAST_ADMIN", "at least one enabled administrator account must remain")
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL", "repository operation failed")
	}
}
