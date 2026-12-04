package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	http "github.com/bogdanfinn/fhttp"
)

// ErrTokenInvalidated 表示上游返回 401，访问令牌已失效。
var ErrTokenInvalidated = errors.New("token invalidated")

type UpstreamHTTPError struct {
	Context    string
	StatusCode int
	Body       string
	Headers    map[string]string
}

func (e *UpstreamHTTPError) Error() string {
	return fmt.Sprintf("%s failed: HTTP %d: %s", e.Context, e.StatusCode, e.Body)
}

func responseError(context string, response *http.Response) error {
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	headers := map[string]string{}
	for _, key := range []string{
		"Retry-After",
		"x-codex-primary-reset-after-seconds",
		"x-codex-secondary-reset-after-seconds",
		"x-codex-primary-reset-at",
		"x-codex-secondary-reset-at",
		"x-ratelimit-reset-requests",
		"x-ratelimit-reset-tokens",
	} {
		if value := strings.TrimSpace(response.Header.Get(key)); value != "" {
			headers[strings.ToLower(key)] = value
		}
	}
	return &UpstreamHTTPError{Context: context, StatusCode: response.StatusCode, Body: string(body), Headers: headers}
}

// RateLimitResetAt extracts the rate-limit reset timestamp from HTTP 429 headers or JSON body.
func RateLimitResetAt(err error) (time.Time, bool) {
	if err == nil {
		return time.Time{}, false
	}
	var httpErr *UpstreamHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	now := time.Now().UTC()
	for _, key := range []string{"x-codex-secondary-reset-at", "x-codex-primary-reset-at"} {
		if raw := httpErr.Headers[key]; raw != "" {
			if t, ok := parseResetValue(raw, now); ok {
				return t, true
			}
		}
	}
	for _, key := range []string{"x-codex-secondary-reset-after-seconds", "x-codex-primary-reset-after-seconds", "retry-after"} {
		if raw := httpErr.Headers[key]; raw != "" {
			if sec, err := strconv.ParseFloat(raw, 64); err == nil && sec > 0 {
				return now.Add(time.Duration(sec * float64(time.Second))), true
			}
			if t, err := time.Parse(time.RFC1123, raw); err == nil {
				return t.UTC(), true
			}
		}
	}
	var payload map[string]any
	if json.Unmarshal([]byte(httpErr.Body), &payload) == nil {
		if t, ok := findResetInMap(payload, now); ok {
			return t, true
		}
	}
	return now.Add(15 * time.Minute), true
}

func findResetInMap(m map[string]any, now time.Time) (time.Time, bool) {
	for _, key := range []string{"resets_at", "reset_at", "reset_after", "retry_after", "resets_in_seconds"} {
		if raw, ok := m[key]; ok && raw != nil {
			if t, ok := parseResetValue(raw, now); ok {
				return t, true
			}
		}
	}
	for _, key := range []string{"detail", "error"} {
		if nested, ok := m[key].(map[string]any); ok {
			if t, ok := findResetInMap(nested, now); ok {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

func parseResetValue(raw any, now time.Time) (time.Time, bool) {
	switch value := raw.(type) {
	case float64:
		if value > 1e12 {
			return time.UnixMilli(int64(value)).UTC(), true
		}
		if value > 1e9 {
			return time.Unix(int64(value), 0).UTC(), true
		}
		if value > 0 {
			return now.Add(time.Duration(value * float64(time.Second))), true
		}
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return time.Time{}, false
		}
		if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
			return parsed.UTC(), true
		}
		if num, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return parseResetValue(num, now)
		}
	}
	return time.Time{}, false
}

// transientFragments match connection-level failures that are worth retrying.
// The upstream link (especially through a proxy egress) intermittently returns
// EOF / reset; a single retry nearly always succeeds, so these must not fail a
// task outright.
var transientFragments = []string{
	"eof",
	"connection reset",
	"connection refused",
	"connection aborted",
	"broken pipe",
	"i/o timeout",
	"tls handshake",
	"stream error",
	"unexpected eof",
	"no such host",
	"network is unreachable",
	"server closed idle connection",
	"http2: ",
}

// isTransientUpstreamError reports whether retrying the same request is
// likely to succeed.
func isTransientUpstreamError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var httpErr *UpstreamHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusTooManyRequests || httpErr.StatusCode >= 500
	}
	message := strings.ToLower(err.Error())
	for _, fragment := range transientFragments {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}
