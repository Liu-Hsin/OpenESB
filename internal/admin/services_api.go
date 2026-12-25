package admin

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/openesb/forwardmq/internal/ssrf"
	"github.com/openesb/forwardmq/pkg/esb"
)

func (h *handler) handleServices(w http.ResponseWriter, r *http.Request) {
	if h.cfgRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "REPOSITORY_UNAVAILABLE", "configuration repository unavailable")
		return
	}
	id, isCollection := parseResourceID(r.URL.Path, "/api/services")
	switch {
	case r.Method == http.MethodGet && isCollection:
		var systemID int64
		if raw := r.URL.Query().Get("system_id"); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 1 {
				writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid system_id")
				return
			}
			systemID = parsed
		}
		items, err := h.cfgRepo.ListServices(r.Context(), systemID)
		if err != nil {
			mapRepoError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case r.Method == http.MethodPost && isCollection:
		var input esb.Service
		if err := decodeJSON(r, &input); err != nil || !h.validService(input) {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service")
			return
		}
		if err := h.cfgRepo.CreateService(r.Context(), &input); err != nil {
			mapRepoError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, input)
	case r.Method == http.MethodPut && !isCollection:
		var input esb.Service
		if err := decodeJSON(r, &input); err != nil || id < 1 || !h.validService(input) {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service")
			return
		}
		input.ID = id
		if err := h.cfgRepo.UpdateService(r.Context(), &input); err != nil {
			mapRepoError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, input)
	case r.Method == http.MethodDelete && !isCollection:
		if id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service id")
			return
		}
		if err := h.cfgRepo.DeleteService(r.Context(), id); err != nil {
			mapRepoError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

func (h *handler) validService(service esb.Service) bool {
	if service.SystemID < 1 || strings.TrimSpace(service.ServiceID) == "" ||
		len(service.ServiceID) > 128 || len(service.ServiceName) > 255 ||
		service.TimeoutMS < 1 || service.TimeoutMS > 300000 {
		return false
	}
	switch strings.ToUpper(service.HTTPMethod) {
	case "GET", "POST", "PUT", "DELETE", "PATCH":
	default:
		return false
	}
	u, err := url.Parse(service.TargetURL)
	if err != nil || u.User != nil || u.Hostname() == "" ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if h.cfg.StrictSSRF {
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
			strings.HasSuffix(host, ".local") || host == "metadata" ||
			host == "metadata.google.internal" {
			return false
		}
		if ip := net.ParseIP(host); ip != nil {
			ip4 := ip.To4()
			if (ip4 != nil && (ip4.IsLoopback() || ip4.IsPrivate() || ip4.IsLinkLocalUnicast() ||
				ip4.IsUnspecified() || ip4.IsMulticast())) ||
				(ip4 == nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
					ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())) {
				if !ssrf.AllowsPrivateURL(service.TargetURL, h.cfg.SSRFAllowlist) {
					return false
				}
			}
		}
	}
	if strings.TrimSpace(service.TransformRuleJSON) != "" {
		var value struct {
			RequestMap  map[string]string `json:"request_map"`
			ResponseMap map[string]string `json:"response_map"`
		}
		decoder := json.NewDecoder(strings.NewReader(service.TransformRuleJSON))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&value)
		var extra any
		if err == nil {
			if trailingErr := decoder.Decode(&extra); trailingErr != io.EOF {
				err = trailingErr
				if err == nil {
					err = strconv.ErrSyntax
				}
			}
		}
		if err != nil ||
			(len(value.RequestMap) == 0 && len(value.ResponseMap) == 0) {
			return false
		}
	}
	return true
}
