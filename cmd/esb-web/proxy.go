package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

const defaultAdminUpstream = "http://127.0.0.1:8081"

// newWebHandler serves Vue static assets with SPA fallback and forwards /api
// requests to the administrative backend so the browser talks to a single
// origin. A nil upstream disables the proxy (static hosting only).
func newWebHandler(dir string, adminUpstream *url.URL, logger *slog.Logger) http.Handler {
	static := newStaticHandler(dir)
	if adminUpstream == nil {
		return static
	}
	if logger == nil {
		logger = slog.Default()
	}
	proxy := newAPIProxy(adminUpstream, logger)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			proxy.ServeHTTP(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})
}

func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

// parseAdminUpstream validates ESB_ADMIN_UPSTREAM. An empty value or "off"
// disables proxying and returns (nil, nil).
func parseAdminUpstream(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "off") {
		return nil, nil
	}
	target, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("parse upstream: %w", err)
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, errors.New("upstream scheme must be http or https")
	}
	if target.Host == "" {
		return nil, errors.New("upstream host is required")
	}
	if target.User != nil {
		return nil, errors.New("upstream must not contain credentials")
	}
	if target.RawQuery != "" || target.Fragment != "" {
		return nil, errors.New("upstream must not contain query or fragment")
	}
	if target.Path != "" && target.Path != "/" {
		return nil, errors.New("upstream must not contain a path")
	}
	target.Path = ""
	target.RawPath = ""
	return target, nil
}

func newAPIProxy(target *url.URL, logger *slog.Logger) *httputil.ReverseProxy {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Error("esb-web admin upstream unavailable", "method", r.Method, "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code":    "ESB_50202",
				"message": "admin upstream unavailable",
			})
		},
	}
}
