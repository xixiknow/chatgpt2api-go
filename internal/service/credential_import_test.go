package service

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestValidateProxyAndTwoHopSpec(t *testing.T) {
	got, err := ValidateProxyURL("socks5://user:pass@1.2.3.4:1080")
	if err != nil || got != "socks5h://user:pass@1.2.3.4:1080" {
		t.Fatalf("unexpected socks5 normalization: got=%q err=%v", got, err)
	}
	got, err = ValidateProxyURL("1.2.3.4:1080:alice:secret")
	if err != nil || got != "socks5h://alice:secret@1.2.3.4:1080" {
		t.Fatalf("unexpected shorthand parse: got=%q err=%v", got, err)
	}
	spec, err := ValidateProxySpec(ProxySpec{URL: "socks5://u:p@2.2.2.2:1080", EntryURL: "http://127.0.0.1:7890"})
	if err != nil {
		t.Fatalf("unexpected two-hop error: %v", err)
	}
	payload, ok := spec.PayloadValue().(map[string]string)
	if !ok || payload["entry"] != "http://127.0.0.1:7890" || payload["exit"] != "socks5h://u:p@2.2.2.2:1080" {
		t.Fatalf("unexpected two-hop payload: %#v", spec.PayloadValue())
	}
	if _, err := ValidateProxySpec(ProxySpec{URL: "http://2.2.2.2:8080", EntryURL: "http://127.0.0.1:7890"}); err == nil {
		t.Fatalf("expected error when two-hop exit is not socks5")
	}
}

func TestNormalizeMFASecret(t *testing.T) {
	if got, err := NormalizeMFASecret("  "); err != nil || got != nil {
		t.Fatalf("empty mfa should be nil: got=%v err=%v", got, err)
	}
	got, err := NormalizeMFASecret("jbsw y3dp ehp k3pxp===")
	if err != nil || got == nil || *got != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("unexpected cleaned base32: got=%v err=%v", got, err)
	}
	got, err = NormalizeMFASecret("otpauth://totp/OpenAI:a@example.com?secret=jbswy3dpehpk3pxp&issuer=OpenAI")
	if err != nil || got == nil || *got != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("unexpected otpauth parse: got=%v err=%v", got, err)
	}
	if _, err := NormalizeMFASecret("short"); err == nil {
		t.Fatalf("expected error for short secret")
	}
}

func TestProxyPoolBalancedAllocationNoCap(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "pool.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	cfg := &config.Config{ProxyPool: config.DefaultProxyPoolSettings()}
	proxySvc := NewProxyService(cfg)
	pool := NewProxyPoolService(repo, proxySvc, cfg)
	ctx := context.Background()

	added, skipped, errs, err := pool.AddBatch(ctx, []ProxyImportInput{
		{Name: "p1", URL: "socks5://10.0.0.1:1080"},
		{Name: "p2", URL: "socks5://10.0.0.2:1080"},
		{Name: "dup", URL: "socks5h://10.0.0.1:1080"},
	})
	if err != nil || added != 2 || skipped != 1 || len(errs) != 0 {
		t.Fatalf("unexpected batch result: added=%d skipped=%d errs=%v err=%v", added, skipped, errs, err)
	}

	// Bind 8 accounts to p1 (proving no hard 5-account cap) and check allocation picks p2
	views, _, err := pool.List(ctx)
	if err != nil || len(views) != 2 {
		t.Fatalf("expected 2 proxies, got %d err=%v", len(views), err)
	}
	var p1, p2 string
	for _, v := range views {
		if v.Name == "p1" {
			p1 = v.ID
		} else if v.Name == "p2" {
			p2 = v.ID
		}
	}
	if p1 == "" || p2 == "" {
		t.Fatalf("expected p1 and p2 in views: %#v", views)
	}
	for i := 0; i < 8; i++ {
		email := fmt.Sprintf("u%d@example.com", i)
		_, _, err = repo.SaveAccounts(ctx, []repository.Account{{
			AccessToken: fmt.Sprintf("tok-%d", i),
			Email:       &email,
			AccountID:   "acc",
			Type:        "free",
			Status:      "正常",
			ProxyID:     p1,
			CreatedAt:   "2026-12-08T00:00:00Z",
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	alloc, err := pool.Allocate(ctx, nil)
	if err != nil || alloc.ProxyID != p2 {
		t.Fatalf("expected p2 allocated, got %#v err=%v", alloc, err)
	}

	// Disable p2 -> allocation still succeeds using p1 even though p1 already has 8 bound accounts
	if _, err := pool.Update(ctx, p2, map[string]any{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	alloc, err = pool.Allocate(ctx, nil)
	if err != nil || alloc.ProxyID != p1 {
		t.Fatalf("expected p1 allocated without cap, got %#v err=%v", alloc, err)
	}

	// Dynamic runtime proxy lookup
	if resolved := proxySvc.ResolveAccountProxy(p1, ""); resolved != "socks5h://10.0.0.1:1080" {
		t.Fatalf("unexpected runtime proxy: %q", resolved)
	}
	// Rebind from p1 to p2 after re-enabling p2
	if _, err := pool.Update(ctx, p2, map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	moved, target, err := pool.RebindAccounts(ctx, p1, p2)
	if err != nil || moved != 8 || target.ProxyID != p2 {
		t.Fatalf("unexpected rebind: moved=%d target=%#v err=%v", moved, target, err)
	}
}

func TestCodexCallbackValidation(t *testing.T) {
	state := "state_value_123456789012345678901234567890"
	code, err := ValidateCodexV2Callback("http://localhost:1455/auth/callback?code=abc123&state="+state, state)
	if err != nil || code != "abc123" {
		t.Fatalf("expected valid callback, got code=%q err=%v", code, err)
	}
	if _, err := ValidateCodexV2Callback("http://localhost:1455/auth/callback?code=abc123&state=wrong", state); AuthErrorCode(err) != "state_mismatch" {
		t.Fatalf("expected state_mismatch, got %v", err)
	}
	if _, err := ValidateCodexV2Callback("http://localhost:1455/auth/callback?code=a&code=b&state="+state, state); AuthErrorCode(err) != "callback_invalid" {
		t.Fatalf("expected callback_invalid for duplicate keys, got %v", err)
	}
	if _, err := ValidateCodexV2Callback("http://localhost:1455/auth/callback?error=access_denied&state="+state, state); AuthErrorCode(err) != "oauth_authorization_error" {
		t.Fatalf("expected oauth_authorization_error, got %v", err)
	}
}

func TestCredentialImportWebSessionAndCodexOAuthEndToEnd(t *testing.T) {
	// Generate test RSA + ECDSA keys for OIDC JWKS verification
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	makeSignedJWT := func(alg string, kid string, claims map[string]any) string {
		hdr, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT", "kid": kid})
		pl, _ := json.Marshal(claims)
		input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pl)
		sum := sha256.Sum256([]byte(input))
		var sig []byte
		if alg == "RS256" {
			sig, _ = rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
		} else {
			r, s, _ := ecdsa.Sign(rand.Reader, ecKey, sum[:])
			sig = make([]byte, 64)
			rBytes, sBytes := r.Bytes(), s.Bytes()
			copy(sig[32-len(rBytes):32], rBytes)
			copy(sig[64-len(sBytes):64], sBytes)
		}
		return input + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	oidcBaseURL := "https://auth.openai.test"
	oidcHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":   oidcBaseURL,
				"jwks_uri": oidcBaseURL + "/jwks.json",
			})
		case "/jwks.json":
			eBuf := big.NewInt(int64(rsaKey.E)).Bytes()
			xBytes := make([]byte, 32)
			yBytes := make([]byte, 32)
			xb, yb := ecKey.X.Bytes(), ecKey.Y.Bytes()
			copy(xBytes[32-len(xb):], xb)
			copy(yBytes[32-len(yb):], yb)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{
					{
						"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "rsa-1",
						"n": base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
						"e": base64.RawURLEncoding.EncodeToString(eBuf),
					},
					{
						"kty": "EC", "use": "sig", "alg": "ES256", "crv": "P-256", "kid": "ec-1",
						"x": base64.RawURLEncoding.EncodeToString(xBytes),
						"y": base64.RawURLEncoding.EncodeToString(yBytes),
					},
				},
			})
		case "/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "authcode-xyz" || r.Form.Get("code_verifier") == "" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
				return
			}
			now := time.Now().Unix()
			accessJWT := makeSignedJWT("RS256", "rsa-1", map[string]any{
				"client_id": codexClientID,
				"exp":       now + 36000,
				"iat":       now,
				"https://api.openai.com/auth": map[string]any{
					"chatgpt_plan_type":  "plus",
					"chatgpt_user_id":    "user-codex-1",
					"chatgpt_account_id": "ws-org-1",
				},
				"https://api.openai.com/profile": map[string]any{"email": "codex@example.com"},
			})
			idJWT := makeSignedJWT("ES256", "ec-1", map[string]any{
				"iss":   oidcBaseURL,
				"aud":   codexClientID,
				"sub":   "auth0|user-codex-1",
				"exp":   now + 3600,
				"iat":   now,
				"email": "codex@example.com",
				"https://api.openai.com/auth": map[string]any{
					"chatgpt_account_id": "ws-org-1",
				},
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  accessJWT,
				"refresh_token": "rt-codex-1",
				"id_token":      idJWT,
				"expires_in":    36000,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	var capturedPassword atomic.Value
	var sessionCalls atomic.Int32
	authBaseURL := "http://auth-service.test"
	authHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz", "/readyz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-service-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","retryable":false}}`))
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		taskID, _ := body["task_id"].(string)
		email, _ := body["email"].(string)
		password, _ := body["password"].(string)
		capturedPassword.Store(password)

		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher, _ := w.(http.Flusher)
		writeEvent := func(ev map[string]any) {
			b, _ := json.Marshal(ev)
			_, _ = w.Write(append(b, '\n'))
			if flusher != nil {
				flusher.Flush()
			}
		}

		if r.URL.Path == "/v2/session" {
			callNum := sessionCalls.Add(1)
			writeEvent(map[string]any{"type": "accepted", "task_id": taskID, "seq": 1, "stage": "initializing_session"})
			writeEvent(map[string]any{"type": "progress", "task_id": taskID, "seq": 2, "stage": "verifying_password"})
			if password == "bad-password" {
				writeEvent(map[string]any{
					"type": "result", "task_id": taskID, "seq": 3,
					"payload": map[string]any{"status": "failed", "error": map[string]any{"code": "password_rejected", "stage": "verifying_password", "retryable": false}},
				})
				return
			}
			now := time.Now().Unix()
			webJWT := makeSignedJWT("RS256", "rsa-1", map[string]any{
				"exp": now + 86400*10,
				"iat": now,
				"jti": fmt.Sprintf("web-%d", callNum),
				"https://api.openai.com/auth": map[string]any{
					"chatgpt_plan_type":  "plus",
					"chatgpt_user_id":    "user-web-1",
					"chatgpt_account_id": "acc-web-1",
				},
				"https://api.openai.com/profile": map[string]any{"email": email},
			})
			writeEvent(map[string]any{
				"type": "result", "task_id": taskID, "seq": 3,
				"payload": map[string]any{
					"status":       "session_ready",
					"access_token": webJWT,
					"expires":      time.Now().UTC().Add(10 * 24 * time.Hour).Format(time.RFC3339),
					"account_id":   "acc-web-1",
					"user_id":      "user-web-1",
					"plan_type":    "plus",
				},
			})
			return
		}

		if r.URL.Path == "/v2/authenticate" {
			rawAuthURL, _ := body["auth_url"].(string)
			outer, _ := url.Parse(rawAuthURL)
			inner, _ := url.Parse(outer.Query().Get("authorize_url"))
			state := inner.Query().Get("state")

			writeEvent(map[string]any{"type": "accepted", "task_id": taskID, "seq": 1, "stage": "authorizing"})
			writeEvent(map[string]any{"type": "heartbeat", "task_id": taskID, "seq": 2, "stage": "verifying_mfa"})
			writeEvent(map[string]any{
				"type": "result", "task_id": taskID, "seq": 3,
				"payload": map[string]any{
					"status":             "callback_ready",
					"callback_url":       "http://localhost:1455/auth/callback?code=authcode-xyz&state=" + state,
					"selected_workspace": map[string]any{"id": "ws-org-1", "kind": "organization", "name": "Team A"},
					"selection_reason":   "organization_preferred",
					"candidate_count":    2,
				},
			})
			return
		}
	})

	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "cred.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{
		ProxyPool: config.DefaultProxyPoolSettings(),
		AuthService: config.AuthServiceSettings{
			BaseURL:         authBaseURL,
			ServiceToken:    "test-service-token",
			DefaultMode:     "codex",
			WorkspacePolicy: "auto",
			AllowDirect:     false,
			TimeoutSeconds:  300,
			MaxConcurrency:  4,
			AutoRelogin:     config.AutoReloginSettings{Enabled: true, CooldownMinutes: 30, MaxFailures: 3, ExpiringHours: 24},
		},
	}
	proxySvc := NewProxyService(cfg)
	pool := NewProxyPoolService(repo, proxySvc, cfg)
	accounts := NewAccountService(repo, proxySvc)
	credSvc := NewCredentialImportService(repo, accounts, pool, nil, cfg)
	credSvc.client.SetHTTPClient(&http.Client{Transport: handlerRoundTripper{handler: authHandler}})
	// Point OAuth exchanger to mock OIDC handler (in-memory, no loopback socket required)
	credSvc.exchanger.tokenURL = oidcBaseURL + "/oauth/token"
	credSvc.exchanger.issuerURL = oidcBaseURL
	credSvc.exchanger.clientFactory = func(_ ProxySpec, timeout time.Duration) (*http.Client, error) {
		return &http.Client{Timeout: timeout, Transport: handlerRoundTripper{handler: oidcHandler}}, nil
	}
	accounts.SetReloginHook(credSvc.AutoReloginToken)

	ctx := context.Background()
	if h := credSvc.HealthCheck(ctx); !h.OK || !h.Healthy || !h.Ready {
		t.Fatalf("expected healthy auth service, got %#v", h)
	}

	// Seed proxy pool
	if added, _, _, err := pool.AddBatch(ctx, []ProxyImportInput{{Name: "us-1", URL: "socks5://127.0.0.1:1080"}}); err != nil || added != 1 {
		t.Fatalf("seed proxy failed: added=%d err=%v", added, err)
	}

	// 1. Test Web Session import (with untrimmed password + spaced Base32 MFA)
	webJob, err := credSvc.StartJob(ctx, CredentialImportJobRequest{
		Mode: AuthModeSession,
		Items: []CredentialItemInput{
			{Email: "Web@Example.com", Password: "  pass with spaces  ", MFASecret: "jbsw y3dp ehpk 3pxp"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitJobDone(t, credSvc, webJob.ID)
	if gotPass, _ := capturedPassword.Load().(string); gotPass != "  pass with spaces  " {
		t.Fatalf("password must not be trimmed, got %q", gotPass)
	}
	webAcc, err := repo.AccountByEmail(ctx, "web@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if webAcc.AuthMode != AuthModeSession || webAcc.Password != "  pass with spaces  " || webAcc.MFASecret != "JBSWY3DPEHPK3PXP" || webAcc.ProxyID == "" || webAcc.IsCodex {
		t.Fatalf("unexpected web account saved: %#v", webAcc)
	}

	// 2. Test Codex OAuth import (PKCE + callback + exchange + ES256 JWKS verify)
	codexJob, err := credSvc.StartJob(ctx, CredentialImportJobRequest{
		Mode: AuthModeCodex,
		Items: []CredentialItemInput{
			{Email: "codex@example.com", Password: "codex-pass", MFASecret: "JBSWY3DPEHPK3PXP"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitJobDone(t, credSvc, codexJob.ID)
	if snap.Succeeded != 1 {
		t.Fatalf("expected codex job succeeded, got %#v", snap)
	}
	codexAcc, err := repo.AccountByEmail(ctx, "codex@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !codexAcc.IsCodex || codexAcc.RefreshToken != "rt-codex-1" || codexAcc.AccountID != "ws-org-1" || codexAcc.AuthMode != AuthModeCodex || codexAcc.ProxyID == "" {
		t.Fatalf("unexpected codex account saved: %#v", codexAcc)
	}

	// 2b. Test ListJobs returns newest-first order
	listedJobs := credSvc.ListJobs()
	if len(listedJobs) != 2 || listedJobs[0].ID != codexJob.ID || listedJobs[1].ID != webJob.ID {
		t.Fatalf("expected newest-first jobs [%s, %s], got %#v", codexJob.ID, webJob.ID, listedJobs)
	}

	// 3. Test Auto-Relogin on expiring Web Session account
	expiringJWT := makeSignedJWT("RS256", "rsa-1", map[string]any{
		"exp": time.Now().Add(30 * time.Minute).Unix(),
		"iat": time.Now().Add(-time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "plus",
			"chatgpt_user_id":    "user-web-1",
			"chatgpt_account_id": "acc-web-1",
		},
		"https://api.openai.com/profile": map[string]any{"email": "web@example.com"},
	})
	if _, err := repo.UpdateAccount(ctx, "web@example.com", map[string]any{"access_token": expiringJWT}); err != nil {
		t.Fatal(err)
	}
	reloggedToken, err := accounts.RefreshToken(ctx, expiringJWT, false)
	if err != nil || reloggedToken == expiringJWT {
		t.Fatalf("expected auto relogin to produce fresh token: err=%v same=%v", err, reloggedToken == expiringJWT)
	}

	// 3b. Test RefreshScheduled refreshes expiring Web Session account at most once per cycle
	if _, err := repo.UpdateAccount(ctx, "web@example.com", map[string]any{"access_token": expiringJWT, "status": "正常"}); err != nil {
		t.Fatal(err)
	}
	beforeCalls := sessionCalls.Load()
	if err := accounts.RefreshScheduled(ctx); err != nil {
		t.Fatal(err)
	}
	if delta := sessionCalls.Load() - beforeCalls; delta != 1 {
		t.Fatalf("expected RefreshScheduled to relogin expiring Web account exactly once, got %d calls", delta)
	}

	// 4. Test immediate pause guard on password_rejected
	if _, err := repo.UpdateAccount(ctx, "web@example.com", map[string]any{"password": "bad-password"}); err != nil {
		t.Fatal(err)
	}
	if _, err := credSvc.ReloginAccount(ctx, "web@example.com", "auto", ReloginOptions{}); err == nil {
		t.Fatalf("expected password_rejected error")
	}
	pausedAcc, _ := repo.AccountByEmail(ctx, "web@example.com")
	if pausedAcc.ReloginPausedReason == nil || !strings.Contains(*pausedAcc.ReloginPausedReason, "password_rejected") {
		t.Fatalf("expected immediate pause on password_rejected, got %#v", pausedAcc.ReloginPausedReason)
	}
}

func waitJobDone(t *testing.T, svc *CredentialImportService, jobID string) CredentialImportJobSnapshot {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := svc.GetJob(jobID)
		if !ok {
			t.Fatalf("job %s disappeared", jobID)
		}
		if snap.Status != "running" {
			return snap
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s", jobID)
	return CredentialImportJobSnapshot{}
}

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	var bodyBytes []byte
	if req.Body != nil {
		bodyBytes, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	cloned := req.Clone(req.Context())
	cloned.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	rt.handler.ServeHTTP(rec, cloned)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}
