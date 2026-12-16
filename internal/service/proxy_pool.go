package service

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	netproxy "golang.org/x/net/proxy"
)

// ProxySpec describes either a direct route (URL == ""), a single-hop proxy URL,
// or a two-hop proxy chain (EntryURL = HTTP/HTTPS CONNECT proxy, URL = SOCKS5 exit).
type ProxySpec struct {
	ProxyID  string
	Name     string
	URL      string
	EntryURL string
}

// PayloadValue returns the JSON-serializable proxy field expected by codex-auth-service:
// nil (direct), string (single-hop), or map[string]string{"entry": ..., "exit": ...} (two-hop).
func (p ProxySpec) PayloadValue() any {
	if p.URL == "" {
		return nil
	}
	if p.EntryURL != "" {
		return map[string]string{
			"entry": p.EntryURL,
			"exit":  p.URL,
		}
	}
	return p.URL
}

func (p ProxySpec) IsDirect() bool { return strings.TrimSpace(p.URL) == "" }

func (p ProxySpec) Redacted() string {
	if p.URL == "" {
		return "direct"
	}
	if p.EntryURL != "" {
		return RedactProxyURL(p.EntryURL) + " -> " + RedactProxyURL(p.URL)
	}
	return RedactProxyURL(p.URL)
}

func RedactProxyURL(value string) string {
	return redactProxyCredentials(value)
}

// ValidateProxyURL validates and normalizes a single-hop proxy URL.
// Supported schemes: http, https, socks5, socks5h (socks5 is normalized to socks5h).
func ValidateProxyURL(raw string, allowedSchemes ...string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("代理地址不能为空")
	}
	if len(trimmed) > 4096 || strings.ContainsAny(trimmed, "\r\n\\") {
		return "", errors.New("代理地址包含非法字符")
	}
	if !strings.Contains(trimmed, "://") {
		// Support host:port:user:pass or host:port shorthand
		parts := strings.Split(trimmed, ":")
		switch len(parts) {
		case 2:
			if _, err := strconv.Atoi(parts[1]); err == nil && parts[0] != "" {
				trimmed = "socks5h://" + parts[0] + ":" + parts[1]
			}
		case 4:
			if _, err := strconv.Atoi(parts[1]); err == nil && parts[0] != "" {
				u := &url.URL{
					Scheme: "socks5h",
					User:   url.UserPassword(parts[2], parts[3]),
					Host:   net.JoinHostPort(parts[0], parts[1]),
				}
				trimmed = u.String()
			}
		default:
			trimmed = "http://" + trimmed
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Hostname() == "" {
		return "", errors.New("代理地址格式不正确")
	}
	if parsed.Fragment != "" || parsed.RawQuery != "" || (parsed.Path != "" && parsed.Path != "/") {
		return "", errors.New("代理地址不能包含路径、查询参数或锚点")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme == "socks" || scheme == "socks5" {
		scheme = "socks5h"
		parsed.Scheme = "socks5h"
	}
	if len(allowedSchemes) == 0 {
		allowedSchemes = []string{"http", "https", "socks5h"}
	}
	ok := false
	for _, s := range allowedSchemes {
		if s == "socks5" && scheme == "socks5h" {
			ok = true
			break
		}
		if scheme == s {
			ok = true
			break
		}
	}
	if !ok {
		return "", fmt.Errorf("不支持的代理协议: %s", scheme)
	}
	if parsed.Port() != "" {
		if port, err := strconv.Atoi(parsed.Port()); err != nil || port < 1 || port > 65535 {
			return "", errors.New("代理端口不合法")
		}
	}
	if scheme == "socks5h" && parsed.User != nil {
		user := parsed.User.Username()
		pass, _ := parsed.User.Password()
		if len(user) > 255 || len(pass) > 255 {
			return "", errors.New("SOCKS5 认证信息超过 255 字节限制")
		}
	}
	parsed.Path = ""
	return parsed.String(), nil
}

// ValidateEntryProxyURL validates an optional two-hop entry proxy (HTTP/HTTPS CONNECT only).
func ValidateEntryProxyURL(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return ValidateProxyURL(raw, "http", "https")
}

// ValidateProxySpec checks a single or two-hop ProxySpec.
// Two-hop requires entry=http(s) and exit=socks5(h).
func ValidateProxySpec(spec ProxySpec) (ProxySpec, error) {
	if strings.TrimSpace(spec.URL) == "" {
		if strings.TrimSpace(spec.EntryURL) != "" {
			return ProxySpec{}, errors.New("配置跳板代理时必须填写出口代理")
		}
		return ProxySpec{}, nil
	}
	exitURL, err := ValidateProxyURL(spec.URL)
	if err != nil {
		return ProxySpec{}, err
	}
	entryURL, err := ValidateEntryProxyURL(spec.EntryURL)
	if err != nil {
		return ProxySpec{}, fmt.Errorf("跳板代理无效: %w", err)
	}
	if entryURL != "" && !strings.HasPrefix(exitURL, "socks5h://") {
		return ProxySpec{}, errors.New("两跳链式代理的出口仅支持 SOCKS5")
	}
	spec.URL = exitURL
	spec.EntryURL = entryURL
	return spec, nil
}

// NewDirectHTTPClient creates an HTTP client that always connects directly without any proxy.
func NewDirectHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// NewHTTPClientForProxySpec creates an HTTP client strictly routed through spec (no direct fallback).
// Supports direct (empty spec), single-hop HTTP/HTTPS/SOCKS5H, and two-hop HTTP(S) CONNECT -> SOCKS5H.
func NewHTTPClientForProxySpec(spec ProxySpec, timeout time.Duration) (*http.Client, error) {
	validated, err := ValidateProxySpec(spec)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if validated.EntryURL != "" {
		dialer := newChainProxyDialer(validated.EntryURL, validated.URL, 30*time.Second)
		transport.DialContext = dialer.DialContext
	} else if validated.URL != "" {
		parsed, err := url.Parse(validated.URL)
		if err != nil {
			return nil, err
		}
		if parsed.Scheme == "socks5h" || parsed.Scheme == "socks5" {
			var auth *netproxy.Auth
			if parsed.User != nil {
				pass, _ := parsed.User.Password()
				auth = &netproxy.Auth{User: parsed.User.Username(), Password: pass}
			}
			baseDialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
			socksDialer, err := netproxy.SOCKS5("tcp", parsed.Host, auth, baseDialer)
			if err != nil {
				return nil, err
			}
			transport.DialContext = func(ctx context.Context, network string, address string) (net.Conn, error) {
				if cd, ok := socksDialer.(netproxy.ContextDialer); ok {
					return cd.DialContext(ctx, network, address)
				}
				return socksDialer.Dial(network, address)
			}
		} else {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// chainProxyDialer establishes an HTTP/HTTPS CONNECT tunnel to the entry proxy,
// then runs a SOCKS5 handshake over that tunnel to reach the target address.
type chainProxyDialer struct {
	entryURL string
	exitURL  string
	timeout  time.Duration
}

func newChainProxyDialer(entryURL string, exitURL string, timeout time.Duration) *chainProxyDialer {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &chainProxyDialer{entryURL: entryURL, exitURL: exitURL, timeout: timeout}
}

func (d *chainProxyDialer) DialContext(ctx context.Context, network string, address string) (net.Conn, error) {
	entry, err := url.Parse(d.entryURL)
	if err != nil {
		return nil, fmt.Errorf("proxy_unreachable: invalid entry url: %w", err)
	}
	exit, err := url.Parse(d.exitURL)
	if err != nil {
		return nil, fmt.Errorf("proxy_unreachable: invalid exit url: %w", err)
	}

	entryPort := entry.Port()
	if entryPort == "" {
		if entry.Scheme == "https" {
			entryPort = "443"
		} else {
			entryPort = "80"
		}
	}
	entryAddr := net.JoinHostPort(entry.Hostname(), entryPort)

	exitPort := exit.Port()
	if exitPort == "" {
		exitPort = "1080"
	}
	exitAddr := net.JoinHostPort(exit.Hostname(), exitPort)

	baseDialer := &net.Dialer{Timeout: d.timeout, KeepAlive: 30 * time.Second}
	conn, err := baseDialer.DialContext(ctx, "tcp", entryAddr)
	if err != nil {
		return nil, fmt.Errorf("proxy_unreachable: dial entry failed: %w", err)
	}
	if entry.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: entry.Hostname(), MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, fmt.Errorf("proxy_unreachable: entry tls failed: %w", err)
		}
		conn = tlsConn
	}

	// Send HTTP CONNECT to reach the SOCKS5 exit proxy
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(d.timeout))
	}
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: exitAddr},
		Host:   exitAddr,
		Header: make(http.Header),
	}
	if entry.User != nil {
		pass, _ := entry.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(entry.User.Username() + ":" + pass))
		req.Header.Set("Proxy-Authorization", "Basic "+cred)
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("proxy_unreachable: connect write failed: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("proxy_unreachable: connect read failed: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("proxy_unreachable: entry CONNECT HTTP %d", resp.StatusCode)
	}

	tunnel := &bufferedConn{Conn: conn, reader: br}
	var auth *netproxy.Auth
	if exit.User != nil {
		pass, _ := exit.User.Password()
		auth = &netproxy.Auth{User: exit.User.Username(), Password: pass}
	}
	socksDialer, err := netproxy.SOCKS5("tcp", exitAddr, auth, singleConnDialer{conn: tunnel})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("proxy_unreachable: socks5 init failed: %w", err)
	}
	outConn, err := socksDialer.Dial(network, address)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("proxy_unreachable: socks5 connect failed: %w", err)
	}
	_ = outConn.SetDeadline(time.Time{})
	return outConn, nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.reader.Read(p) }

type singleConnDialer struct{ conn net.Conn }

func (d singleConnDialer) Dial(_, _ string) (net.Conn, error) { return d.conn, nil }

// ProxyPoolService manages the persistent pool of proxies, health checks, and balanced assignment.
type ProxyPoolService struct {
	repo     *repository.Repository
	proxy    *ProxyService
	config   *config.Config
	mu       sync.Mutex
	cacheMu  sync.RWMutex
	urlCache map[string]cachedProxyURL
}

type cachedProxyURL struct {
	url       string
	ok        bool
	expiresAt time.Time
}

func NewProxyPoolService(repo *repository.Repository, proxy *ProxyService, cfg *config.Config) *ProxyPoolService {
	svc := &ProxyPoolService{
		repo:     repo,
		proxy:    proxy,
		config:   cfg,
		urlCache: map[string]cachedProxyURL{},
	}
	if proxy != nil {
		proxy.SetPoolResolver(svc.ResolveRuntimeURL)
	}
	return svc
}

func (s *ProxyPoolService) invalidateURLCache(ids ...string) {
	s.cacheMu.Lock()
	if len(ids) == 0 {
		clear(s.urlCache)
	} else {
		for _, id := range ids {
			delete(s.urlCache, id)
		}
	}
	s.cacheMu.Unlock()
}

type ProxyNodeView struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	URL           string  `json:"url"`
	DisplayURL    string  `json:"display_url"`
	EntryURL      string  `json:"entry_url"`
	DisplayEntry  string  `json:"display_entry"`
	Enabled       bool    `json:"enabled"`
	Status        string  `json:"status"`
	LatencyMS     int64   `json:"latency_ms"`
	FailStreak    int     `json:"fail_streak"`
	BoundCount    int64   `json:"bound_count"`
	LastCheckedAt *string `json:"last_checked_at"`
	LastError     *string `json:"last_error"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`
}

func (s *ProxyPoolService) List(ctx context.Context) ([]ProxyNodeView, map[string]int64, error) {
	nodes, err := s.repo.Proxies(ctx)
	if err != nil {
		return nil, nil, err
	}
	counts, err := s.repo.AccountCountByProxyID(ctx)
	if err != nil {
		return nil, nil, err
	}
	summary := map[string]int64{
		"total":    int64(len(nodes)),
		"enabled":  0,
		"healthy":  0,
		"abnormal": 0,
		"bound":    0,
	}
	views := make([]ProxyNodeView, 0, len(nodes))
	for _, n := range nodes {
		bound := counts[n.ID]
		if n.Enabled {
			summary["enabled"]++
		}
		if n.Enabled && (n.Status == "ok" || n.Status == "unknown") {
			summary["healthy"]++
		} else if n.Status == "fail" || n.Status == "dead" {
			summary["abnormal"]++
		}
		summary["bound"] += bound
		views = append(views, toProxyView(n, bound))
	}
	return views, summary, nil
}

func toProxyView(n repository.ProxyNode, bound int64) ProxyNodeView {
	return ProxyNodeView{
		ID:            n.ID,
		Name:          n.Name,
		URL:           n.URL,
		DisplayURL:    RedactProxyURL(n.URL),
		EntryURL:      n.EntryURL,
		DisplayEntry:  RedactProxyURL(n.EntryURL),
		Enabled:       n.Enabled,
		Status:        n.Status,
		LatencyMS:     n.LatencyMS,
		FailStreak:    n.FailStreak,
		BoundCount:    bound,
		LastCheckedAt: n.LastCheckedAt,
		LastError:     n.LastError,
		CreatedAt:     n.CreatedAt,
		UpdatedAt:     n.UpdatedAt,
	}
}

type ProxyImportInput struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	EntryURL string `json:"entry_url"`
	Enabled  *bool  `json:"enabled"`
}

func (s *ProxyPoolService) AddBatch(ctx context.Context, items []ProxyImportInput) (int, int, []map[string]string, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	added, skipped := 0, 0
	errs := []map[string]string{}
	seen := map[string]bool{}
	for idx, item := range items {
		rawURL := strings.TrimSpace(item.URL)
		if rawURL == "" {
			continue
		}
		spec, err := ValidateProxySpec(ProxySpec{URL: rawURL, EntryURL: item.EntryURL})
		if err != nil {
			errs = append(errs, map[string]string{"line": strconv.Itoa(idx + 1), "url": RedactProxyURL(rawURL), "error": err.Error()})
			continue
		}
		if seen[spec.URL] {
			skipped++
			continue
		}
		seen[spec.URL] = true
		if existing, err := s.repo.ProxyByURL(ctx, spec.URL); err == nil && existing.ID != "" {
			skipped++
			continue
		}
		enabled := true
		if item.Enabled != nil {
			enabled = *item.Enabled
		}
		node := repository.ProxyNode{
			ID:        id32(),
			Name:      strings.TrimSpace(item.Name),
			URL:       spec.URL,
			EntryURL:  spec.EntryURL,
			Enabled:   enabled,
			Status:    "unknown",
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := s.repo.SaveProxy(ctx, node); err != nil {
			errs = append(errs, map[string]string{"line": strconv.Itoa(idx + 1), "url": RedactProxyURL(rawURL), "error": err.Error()})
			continue
		}
		added++
	}
	if added > 0 {
		s.invalidateURLCache()
	}
	return added, skipped, errs, nil
}

func (s *ProxyPoolService) Update(ctx context.Context, id string, patch map[string]any) (ProxyNodeView, error) {
	current, err := s.repo.ProxyByID(ctx, id)
	if err != nil {
		return ProxyNodeView{}, err
	}
	nextURL := current.URL
	if v, ok := patch["url"].(string); ok && strings.TrimSpace(v) != "" {
		nextURL = v
	}
	nextEntry := current.EntryURL
	if v, ok := patch["entry_url"].(string); ok {
		nextEntry = v
	}
	spec, err := ValidateProxySpec(ProxySpec{URL: nextURL, EntryURL: nextEntry})
	if err != nil {
		return ProxyNodeView{}, err
	}
	values := map[string]any{
		"url":        spec.URL,
		"entry_url":  spec.EntryURL,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
	if v, ok := patch["name"].(string); ok {
		values["name"] = strings.TrimSpace(v)
	}
	if v, ok := patch["enabled"].(bool); ok {
		values["enabled"] = v
		if v && current.Status == "dead" {
			values["status"] = "unknown"
			values["fail_streak"] = 0
		}
	}
	updated, err := s.repo.UpdateProxy(ctx, id, values)
	if err != nil {
		return ProxyNodeView{}, err
	}
	s.invalidateURLCache(id)
	counts, _ := s.repo.AccountCountByProxyID(ctx)
	return toProxyView(updated, counts[updated.ID]), nil
}

func (s *ProxyPoolService) Delete(ctx context.Context, ids []string) (int64, error) {
	deleted, err := s.repo.DeleteProxies(ctx, ids)
	if err == nil && deleted > 0 {
		s.invalidateURLCache(ids...)
	}
	return deleted, err
}

// ResolveSpec resolves a proxy node ID to a full ProxySpec (applying default_entry_proxy for SOCKS5 if node EntryURL is empty).
func (s *ProxyPoolService) ResolveSpec(ctx context.Context, proxyID string) (ProxySpec, error) {
	id := strings.TrimSpace(proxyID)
	if id == "" {
		return ProxySpec{}, repository.ErrNotFound
	}
	node, err := s.repo.ProxyByID(ctx, id)
	if err != nil {
		return ProxySpec{}, err
	}
	if !node.Enabled || node.Status == "dead" {
		return ProxySpec{}, fmt.Errorf("代理节点 %s 已禁用或不可用", proxyDisplayName(node))
	}
	return s.specFromNode(node), nil
}

// ResolveRuntimeURL is used by ProxyService to dynamically translate an account's proxy_id to a runtime proxy URL.
func (s *ProxyPoolService) ResolveRuntimeURL(proxyID string) (string, bool) {
	id := strings.TrimSpace(proxyID)
	if id == "" {
		return "", false
	}
	now := time.Now()
	s.cacheMu.RLock()
	if cached, hit := s.urlCache[id]; hit && now.Before(cached.expiresAt) {
		s.cacheMu.RUnlock()
		return cached.url, cached.ok
	}
	s.cacheMu.RUnlock()

	node, err := s.repo.ProxyByID(context.Background(), id)
	entry := cachedProxyURL{expiresAt: now.Add(30 * time.Second)}
	if err == nil && node.Enabled && node.Status != "dead" {
		entry.url = node.URL
		entry.ok = true
	}
	s.cacheMu.Lock()
	s.urlCache[id] = entry
	s.cacheMu.Unlock()
	return entry.url, entry.ok
}

func (s *ProxyPoolService) specFromNode(node repository.ProxyNode) ProxySpec {
	entry := strings.TrimSpace(node.EntryURL)
	if entry == "" && strings.HasPrefix(node.URL, "socks5h://") && s.config != nil {
		defaultEntry := strings.TrimSpace(s.config.ProxyPoolSnapshot().DefaultEntryProxy)
		if validated, err := ValidateEntryProxyURL(defaultEntry); err == nil && validated != "" {
			entry = validated
		}
	}
	return ProxySpec{
		ProxyID:  node.ID,
		Name:     proxyDisplayName(node),
		URL:      node.URL,
		EntryURL: entry,
	}
}

func proxyDisplayName(node repository.ProxyNode) string {
	if strings.TrimSpace(node.Name) != "" {
		return strings.TrimSpace(node.Name)
	}
	return RedactProxyURL(node.URL)
}

// Allocate selects an enabled, non-dead proxy from the pool with balanced load
// (fewest bound accounts first, preferring ok status, then lowest latency). No hard bind cap.
func (s *ProxyPoolService) Allocate(ctx context.Context, excludeIDs map[string]bool) (ProxySpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nodes, err := s.repo.Proxies(ctx)
	if err != nil {
		return ProxySpec{}, err
	}
	counts, err := s.repo.AccountCountByProxyID(ctx)
	if err != nil {
		return ProxySpec{}, err
	}
	var best *repository.ProxyNode
	bestScore := int64(0)
	for i := range nodes {
		n := &nodes[i]
		if !n.Enabled || n.Status == "dead" {
			continue
		}
		if excludeIDs != nil && excludeIDs[n.ID] {
			continue
		}
		if best == nil || compareProxyCandidate(n, best, counts[n.ID], counts[best.ID]) < 0 {
			best = n
			bestScore = counts[n.ID]
		}
	}
	_ = bestScore
	if best == nil {
		return ProxySpec{}, errors.New("代理池中没有可用代理节点")
	}
	return s.specFromNode(*best), nil
}

func compareProxyCandidate(a, b *repository.ProxyNode, countA, countB int64) int {
	if countA != countB {
		if countA < countB {
			return -1
		}
		return 1
	}
	rank := func(status string) int {
		switch status {
		case "ok":
			return 0
		case "unknown":
			return 1
		case "fail":
			return 2
		default:
			return 3
		}
	}
	if ra, rb := rank(a.Status), rank(b.Status); ra != rb {
		return ra - rb
	}
	if a.LatencyMS > 0 && b.LatencyMS > 0 && a.LatencyMS != b.LatencyMS {
		if a.LatencyMS < b.LatencyMS {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

// RebindAccounts moves all accounts bound to fromID onto a target proxy (or auto-allocated healthy proxy if toID == "").
func (s *ProxyPoolService) RebindAccounts(ctx context.Context, fromID string, toID string) (int64, ProxySpec, error) {
	var target ProxySpec
	var err error
	if strings.TrimSpace(toID) != "" {
		target, err = s.ResolveSpec(ctx, toID)
	} else {
		target, err = s.Allocate(ctx, map[string]bool{fromID: true})
	}
	if err != nil {
		return 0, ProxySpec{}, err
	}
	moved, err := s.repo.ReassignAccountsProxyID(ctx, fromID, target.ProxyID)
	return moved, target, err
}

// TestOne probes a single proxy node against OpenAI auth OIDC discovery endpoint (lightweight, works over single & two-hop chains).
func (s *ProxyPoolService) TestOne(ctx context.Context, id string) (ProxyNodeView, error) {
	node, err := s.repo.ProxyByID(ctx, id)
	if err != nil {
		return ProxyNodeView{}, err
	}
	poolCfg := config.DefaultProxyPoolSettings()
	if s.config != nil {
		poolCfg = s.config.ProxyPoolSnapshot()
	}
	spec := s.specFromNode(node)
	timeout := time.Duration(poolCfg.ProbeTimeoutSeconds) * time.Second
	started := time.Now()
	probeErr := probeProxySpec(ctx, spec, timeout)
	latency := time.Since(started).Milliseconds()
	now := time.Now().UTC().Format(time.RFC3339)

	values := map[string]any{
		"last_checked_at": &now,
		"updated_at":      now,
		"latency_ms":      latency,
	}
	if probeErr == nil {
		values["status"] = "ok"
		values["fail_streak"] = 0
		values["last_error"] = nil
	} else {
		streak := node.FailStreak + 1
		status := "fail"
		if streak >= poolCfg.MaxFailures {
			status = "dead"
		}
		msg := RedactProxyURL(probeErr.Error())
		values["status"] = status
		values["fail_streak"] = streak
		values["last_error"] = &msg
	}
	updated, err := s.repo.UpdateProxy(ctx, id, values)
	if err != nil {
		return ProxyNodeView{}, err
	}
	s.invalidateURLCache(id)
	counts, _ := s.repo.AccountCountByProxyID(ctx)
	return toProxyView(updated, counts[updated.ID]), nil
}

// TestAll concurrently probes all enabled proxies in the pool.
func (s *ProxyPoolService) TestAll(ctx context.Context) ([]ProxyNodeView, error) {
	nodes, err := s.repo.Proxies(ctx)
	if err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for _, n := range nodes {
		if !n.Enabled {
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			defer func() { <-slots }()
			_, _ = s.TestOne(ctx, id)
		}(n.ID)
	}
	wg.Wait()
	views, _, err := s.List(ctx)
	return views, err
}

func (s *ProxyPoolService) ProbeScheduled(ctx context.Context) {
	if s.config != nil && s.config.ProxyPoolSnapshot().ProbeIntervalMinutes <= 0 {
		return
	}
	_, _ = s.TestAll(ctx)
}

func probeProxySpec(ctx context.Context, spec ProxySpec, timeout time.Duration) error {
	client, err := NewHTTPClientForProxySpec(spec, timeout)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, openAIAuthBase+"/.well-known/openid-configuration", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", openAIUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("上游探测返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// ProxyNameMap returns map[proxyID]displayName for annotating account responses.
func (s *ProxyPoolService) ProxyNameMap(ctx context.Context) map[string]string {
	nodes, err := s.repo.Proxies(ctx)
	if err != nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(nodes))
	for _, n := range nodes {
		out[n.ID] = proxyDisplayName(n)
	}
	return out
}
