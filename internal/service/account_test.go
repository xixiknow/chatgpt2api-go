package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestImportedAccountKeepsExistingFields(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "PLUS"}, "https://api.openai.com/profile": map[string]any{"email": "a@example.com"}})
	token := "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
	current := repository.Account{AccessToken: token, RefreshToken: "refresh", Proxy: "http://proxy", Quota: 12, Success: 3, Type: "free"}
	merged := mergeImportedAccount(current, repository.Account{AccessToken: token})
	if err := applyTokenClaims(&merged); err != nil {
		t.Fatal(err)
	}
	if merged.RefreshToken != "refresh" || merged.Proxy != "http://proxy" || merged.Quota != 12 || merged.Success != 3 || merged.Type != "plus" {
		t.Fatalf("unexpected merged account: %#v", merged)
	}
}

func TestAccountUnbindProxyBatchModes(t *testing.T) {
	repo, cfg := newTestRepoAndConfig(t)
	accounts := NewAccountService(repo, NewProxyService(cfg))
	ctx := context.Background()
	exp := time.Now().Add(24 * time.Hour)
	now := time.Now().UTC().Format(time.RFC3339)

	e1, e2, e3, e4 := "u1@example.com", "u2@example.com", "u3@example.com", "u4@example.com"
	t1 := makeTestJWT(e1, "plus", exp)
	t2 := makeTestJWT(e2, "plus", exp)
	t3 := makeTestJWT(e3, "plus", exp)
	t4 := makeTestJWT(e4, "plus", exp)
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{
		{AccessToken: t1, Email: &e1, AccountID: "a1", Type: "plus", Status: "正常", ProxyID: "p1", Proxy: "http://manual1", CreatedAt: now},
		{AccessToken: t2, Email: &e2, AccountID: "a2", Type: "plus", Status: "正常", ProxyID: "p1", CreatedAt: now},
		{AccessToken: t3, Email: &e3, AccountID: "a3", Type: "plus", Status: "正常", ProxyID: "p2", CreatedAt: now},
		{AccessToken: t4, Email: &e4, AccountID: "a4", Type: "plus", Status: "正常", Proxy: "http://manual4", CreatedAt: now},
	}); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}

	summary, err := accounts.Summary(ctx)
	if err != nil || summary["proxy_bound"] != 4 {
		t.Fatalf("expected proxy_bound=4, got %+v err=%v", summary, err)
	}

	// 1. Unbind by selected tokens (clears both proxy_id and manual proxy).
	n, err := accounts.UnbindProxy(ctx, []string{t1}, nil, false)
	if err != nil || n != 1 {
		t.Fatalf("unbind selected: n=%d err=%v", n, err)
	}
	a1, _ := repo.AccountByEmail(ctx, e1)
	if a1.ProxyID != "" || a1.Proxy != "" {
		t.Fatalf("expected a1 proxy cleared, got proxy_id=%q proxy=%q", a1.ProxyID, a1.Proxy)
	}

	// 2. Unbind by proxy_ids (only affects accounts bound to p1 -> u2).
	n, err = accounts.UnbindProxy(ctx, nil, []string{"p1"}, false)
	if err != nil || n != 1 {
		t.Fatalf("unbind by proxy_ids: n=%d err=%v", n, err)
	}
	a2, _ := repo.AccountByEmail(ctx, e2)
	if a2.ProxyID != "" {
		t.Fatalf("expected a2 proxy_id cleared, got %q", a2.ProxyID)
	}

	// 3. Unbind all remaining bound accounts (u3 + u4).
	n, err = accounts.UnbindProxy(ctx, nil, nil, true)
	if err != nil || n != 2 {
		t.Fatalf("unbind all: n=%d err=%v", n, err)
	}
	summary, _ = accounts.Summary(ctx)
	if summary["proxy_bound"] != 0 {
		t.Fatalf("expected proxy_bound=0 after unbind all, got %d", summary["proxy_bound"])
	}
}
