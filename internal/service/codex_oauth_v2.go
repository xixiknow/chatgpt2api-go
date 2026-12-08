package service

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	codexOAuthIssuer         = "https://auth.openai.com"
	codexOAuthAuthorizeURL   = "https://auth.openai.com/oauth/authorize"
	codexOAuthDesktopAuthURL = "https://chatgpt.com/codex/desktop-auth"
	codexOAuthTokenURL       = "https://auth.openai.com/oauth/token"
	codexOAuthRedirectURI    = "http://localhost:1455/auth/callback"
	codexOAuthScope          = "openid profile email offline_access api.connectors.read api.connectors.invoke"
	codexOAuthOriginator     = "Codex Desktop"
	codexAppVersion          = "0.170.0"
	codexExchangeUserAgent   = "codex_cli_rs/" + codexAppVersion + " (linux x86_64)"
	maxCallbackURLLen        = 16384
	maxOIDCBodyBytes         = 256 * 1024
	jwksCacheTTL             = 10 * time.Minute
	jwtClockTolerance        = 5 * time.Second
)

type CodexV2Session struct {
	TaskID            string
	Email             string
	State             string
	CodeVerifier      string
	AuthURL           string
	Proxy             ProxySpec
	ExpectedAccountID string
	WorkspacePolicy   string
	ExpiresAt         time.Time

	mu       sync.Mutex
	consumed bool
	canceled bool
}

func NewCodexV2Session(email string, proxy ProxySpec, workspacePolicy string, expectedAccountID string, timeout time.Duration) *CodexV2Session {
	if timeout < 95*time.Second {
		timeout = 300 * time.Second
	}
	if timeout > 540*time.Second {
		timeout = 540 * time.Second
	}
	state := randomB64URL(32)
	verifier := randomB64URL(32)
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
	installID := uuid.NewString()
	authURL := BuildCodexDesktopAuthURL(state, challenge, installID)
	return &CodexV2Session{
		TaskID:            strings.ToLower(uuid.NewString()),
		Email:             strings.ToLower(strings.TrimSpace(email)),
		State:             state,
		CodeVerifier:      verifier,
		AuthURL:           authURL,
		Proxy:             proxy,
		ExpectedAccountID: strings.TrimSpace(expectedAccountID),
		WorkspacePolicy:   workspacePolicy,
		ExpiresAt:         time.Now().UTC().Add(timeout),
	}
}

func (s *CodexV2Session) Cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.canceled = true
	s.CodeVerifier = ""
}

func (s *CodexV2Session) ClaimForExchange() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.canceled {
		return "", &AuthServiceError{Code: "canceled"}
	}
	if s.consumed {
		return "", &AuthServiceError{Code: "task_already_finished"}
	}
	if time.Now().UTC().After(s.ExpiresAt) {
		s.CodeVerifier = ""
		return "", &AuthServiceError{Code: "expired"}
	}
	s.consumed = true
	verifier := s.CodeVerifier
	s.CodeVerifier = ""
	return verifier, nil
}

func BuildCodexDesktopAuthURL(state string, codeChallenge string, installationID string) string {
	stableID := deriveCodexSurfaceStableID(installationID)
	inner := url.Values{}
	inner.Set("response_type", "code")
	inner.Set("client_id", codexClientID)
	inner.Set("redirect_uri", codexOAuthRedirectURI)
	inner.Set("scope", codexOAuthScope)
	inner.Set("code_challenge", codeChallenge)
	inner.Set("code_challenge_method", "S256")
	inner.Set("id_token_add_organizations", "true")
	inner.Set("codex_cli_simplified_flow", "true")
	inner.Set("state", state)
	inner.Set("originator", codexOAuthOriginator)
	inner.Set("codex_app_version", codexAppVersion)
	inner.Set("source_surface_stable_id", stableID)
	inner.Set("codex_origin_stable_id", stableID)
	inner.Set("codex_streamlined_login", "true")

	outer := url.Values{}
	outer.Set("authorize_url", codexOAuthAuthorizeURL+"?"+inner.Encode())
	outer.Set("codex_streamlined_login", "true")
	outer.Set("no_universal_links", "1")
	return codexOAuthDesktopAuthURL + "?" + outer.Encode()
}

func deriveCodexSurfaceStableID(installationID string) string {
	h := sha256.New()
	h.Write([]byte("openai/codex-desktop/surface-stable-id/v1\x00"))
	clean := strings.ReplaceAll(strings.TrimSpace(installationID), "-", "")
	if len(clean) == 32 {
		if raw, err := hex.DecodeString(clean); err == nil {
			h.Write(raw)
		} else {
			sum := sha256.Sum256([]byte(installationID))
			h.Write(sum[:16])
		}
	} else {
		sum := sha256.Sum256([]byte(installationID))
		h.Write(sum[:16])
	}
	digest := h.Sum(nil)[:16]
	digest[6] = (digest[6] & 0x0f) | 0x40
	digest[8] = (digest[8] & 0x3f) | 0x80
	hx := hex.EncodeToString(digest)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hx[0:8], hx[8:12], hx[12:16], hx[16:20], hx[20:32])
}

func randomB64URL(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// ValidateCodexV2Callback strictly enforces the Callback v2 URL contract (matching vm2api/codex-auth-service).
func ValidateCodexV2Callback(raw string, expectedState string) (string, error) {
	if raw == "" || len(raw) > maxCallbackURLLen {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	if strings.ContainsAny(raw, "\\\r\n\t") {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	if parsed.User != nil || parsed.Fragment != "" {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	base, _ := url.Parse(codexOAuthRedirectURI)
	if !strings.EqualFold(parsed.Scheme, base.Scheme) || !strings.EqualFold(parsed.Host, base.Host) || parsed.Path != base.Path {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	// Reject duplicate query keys
	for _, values := range query {
		if len(values) > 1 {
			return "", &AuthServiceError{Code: "callback_invalid"}
		}
	}
	gotState := query.Get("state")
	if gotState == "" || expectedState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(expectedState)) != 1 {
		return "", &AuthServiceError{Code: "state_mismatch"}
	}
	if iss, hasIss := query["iss"]; hasIss && (len(iss) == 0 || iss[0] != codexOAuthIssuer) {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	if _, hasErr := query["error"]; hasErr {
		return "", &AuthServiceError{Code: "oauth_authorization_error"}
	}
	code := query.Get("code")
	if code == "" {
		return "", &AuthServiceError{Code: "callback_invalid"}
	}
	for _, r := range code {
		if r <= 0x20 || r == 0x7f {
			return "", &AuthServiceError{Code: "callback_invalid"}
		}
	}
	return code, nil
}

type CodexTokenBundle struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	ExpiresIn    int
}

type CodexOAuthExchanger struct {
	tokenURL  string
	issuerURL string

	clientFactory func(spec ProxySpec, timeout time.Duration) (*http.Client, error)

	jwksMu    sync.Mutex
	jwksCache map[string]cachedJWKS
}

type cachedJWKS struct {
	keys      []jwkKey
	expiresAt time.Time
}

type jwkKey struct {
	Kty    string   `json:"kty"`
	Use    string   `json:"use"`
	KeyOps []string `json:"key_ops"`
	Alg    string   `json:"alg"`
	Kid    string   `json:"kid"`
	N      string   `json:"n"`
	E      string   `json:"e"`
	Crv    string   `json:"crv"`
	X      string   `json:"x"`
	Y      string   `json:"y"`
}

func NewCodexOAuthExchanger() *CodexOAuthExchanger {
	return &CodexOAuthExchanger{
		tokenURL:      codexOAuthTokenURL,
		issuerURL:     codexOAuthIssuer,
		clientFactory: NewHTTPClientForProxySpec,
		jwksCache:     map[string]cachedJWKS{},
	}
}

// ExchangeCode performs the single-use PKCE authorization_code exchange via the bound proxy exit.
func (e *CodexOAuthExchanger) ExchangeCode(ctx context.Context, code string, codeVerifier string, proxy ProxySpec) (CodexTokenBundle, error) {
	if strings.TrimSpace(code) == "" || strings.TrimSpace(codeVerifier) == "" {
		return CodexTokenBundle{}, &AuthServiceError{Code: "callback_invalid"}
	}
	client, err := e.clientFactory(proxy, 60*time.Second)
	if err != nil {
		return CodexTokenBundle{}, &AuthServiceError{Code: "proxy_unreachable", Retryable: true, Detail: RedactProxyURL(err.Error())}
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {codexClientID},
		"redirect_uri":  {codexOAuthRedirectURI},
		"code":          {code},
		"code_verifier": {codeVerifier},
	}
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, e.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return CodexTokenBundle{}, &AuthServiceError{Code: "exchange_outcome_unknown"}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", codexExchangeUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return CodexTokenBundle{}, &AuthServiceError{Code: "canceled"}
		}
		return CodexTokenBundle{}, &AuthServiceError{Code: "exchange_outcome_unknown"}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOIDCBodyBytes))
	if err != nil {
		return CodexTokenBundle{}, &AuthServiceError{Code: "exchange_outcome_unknown", StatusCode: resp.StatusCode}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return CodexTokenBundle{}, &AuthServiceError{Code: "exchange_outcome_unknown", StatusCode: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || payload["error"] != nil {
		detail, _ := payload["error_description"].(string)
		if detail == "" {
			detail, _ = payload["error"].(string)
		}
		return CodexTokenBundle{}, &AuthServiceError{Code: "exchange_rejected", StatusCode: resp.StatusCode, Detail: detail}
	}
	access, _ := payload["access_token"].(string)
	refresh, _ := payload["refresh_token"].(string)
	idToken, _ := payload["id_token"].(string)
	access, refresh, idToken = strings.TrimSpace(access), strings.TrimSpace(refresh), strings.TrimSpace(idToken)
	if access == "" || refresh == "" || idToken == "" {
		return CodexTokenBundle{}, &AuthServiceError{Code: "credential_incomplete", StatusCode: resp.StatusCode}
	}
	expiresIn := 0
	if v, ok := payload["expires_in"].(float64); ok && v > 0 {
		expiresIn = int(v)
	}
	return CodexTokenBundle{
		AccessToken:  access,
		RefreshToken: refresh,
		IDToken:      idToken,
		ExpiresIn:    expiresIn,
	}, nil
}

type VerifiedIdentity struct {
	Email     string
	AccountID string
}

// VerifyIDToken validates the OpenAI ID token cryptographically via OIDC discovery/JWKS
// and verifies email + chatgpt_account_id consistency.
func (e *CodexOAuthExchanger) VerifyIDToken(ctx context.Context, idToken string, expectedEmail string, expectedAccountID string, proxy ProxySpec) (VerifiedIdentity, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}
	sigRaw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}
	if header.Alg != "RS256" && header.Alg != "ES256" {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadRaw, &claims); err != nil {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed"}
	}

	keys, fromCache, err := e.loadJWKS(ctx, proxy, false)
	if err != nil {
		if ctx.Err() != nil {
			return VerifiedIdentity{}, &AuthServiceError{Code: "canceled"}
		}
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed", Detail: err.Error()}
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	verified := verifyJWTSignature(header.Alg, header.Kid, signingInput, sigRaw, keys)
	if !verified && fromCache {
		if freshKeys, _, refreshErr := e.loadJWKS(ctx, proxy, true); refreshErr == nil {
			verified = verifyJWTSignature(header.Alg, header.Kid, signingInput, sigRaw, freshKeys)
		}
	}
	if !verified {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed", Detail: "签名校验不通过"}
	}

	if !validateOIDCClaims(claims, e.issuerURL, codexClientID, time.Now().UTC()) {
		return VerifiedIdentity{}, &AuthServiceError{Code: "token_verification_failed", Detail: "声明字段校验不通过"}
	}

	email := ""
	if v, ok := claims["email"].(string); ok {
		email = v
	}
	if email == "" {
		if profile, ok := claims["https://api.openai.com/profile"].(map[string]any); ok {
			if v, ok := profile["email"].(string); ok {
				email = v
			}
		}
	}
	email = strings.ToLower(strings.TrimSpace(email))
	accountID := ""
	if authMap, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		if v, ok := authMap["chatgpt_account_id"].(string); ok {
			accountID = strings.TrimSpace(v)
		}
	}
	if email == "" || accountID == "" {
		return VerifiedIdentity{}, &AuthServiceError{Code: "identity_mismatch"}
	}
	if expectedEmail != "" && email != strings.ToLower(strings.TrimSpace(expectedEmail)) {
		return VerifiedIdentity{}, &AuthServiceError{Code: "identity_mismatch"}
	}
	if expectedAccountID != "" && accountID != strings.TrimSpace(expectedAccountID) {
		return VerifiedIdentity{}, &AuthServiceError{Code: "identity_mismatch"}
	}
	return VerifiedIdentity{Email: email, AccountID: accountID}, nil
}

func (e *CodexOAuthExchanger) loadJWKS(ctx context.Context, proxy ProxySpec, forceRefresh bool) ([]jwkKey, bool, error) {
	if !forceRefresh {
		e.jwksMu.Lock()
		cached, ok := e.jwksCache[e.issuerURL]
		e.jwksMu.Unlock()
		if ok && time.Now().UTC().Before(cached.expiresAt) {
			return cached.keys, true, nil
		}
	}
	client, err := e.clientFactory(proxy, 20*time.Second)
	if err != nil {
		return nil, false, err
	}
	fetchJSON := func(targetURL string) ([]byte, error) {
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("oidc HTTP %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, maxOIDCBodyBytes))
	}

	discBytes, err := fetchJSON(strings.TrimRight(e.issuerURL, "/") + "/.well-known/openid-configuration")
	if err != nil {
		return nil, false, err
	}
	var disc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.Unmarshal(discBytes, &disc); err != nil || disc.Issuer != e.issuerURL || disc.JWKSURI == "" {
		return nil, false, errors.New("invalid oidc discovery metadata")
	}
	issuerParsed, err := url.Parse(e.issuerURL)
	if err != nil {
		return nil, false, err
	}
	jwksParsed, err := url.Parse(disc.JWKSURI)
	if err != nil || !strings.EqualFold(jwksParsed.Scheme, issuerParsed.Scheme) || !strings.EqualFold(jwksParsed.Host, issuerParsed.Host) || jwksParsed.User != nil || jwksParsed.Fragment != "" {
		return nil, false, errors.New("invalid jwks_uri")
	}

	jwksBytes, err := fetchJSON(jwksParsed.String())
	if err != nil {
		return nil, false, err
	}
	var jwks struct {
		Keys []jwkKey `json:"keys"`
	}
	if err := json.Unmarshal(jwksBytes, &jwks); err != nil || len(jwks.Keys) == 0 {
		return nil, false, errors.New("invalid jwks payload")
	}
	e.jwksMu.Lock()
	e.jwksCache[e.issuerURL] = cachedJWKS{keys: jwks.Keys, expiresAt: time.Now().UTC().Add(jwksCacheTTL)}
	e.jwksMu.Unlock()
	return jwks.Keys, false, nil
}

func verifyJWTSignature(alg string, kid string, signingInput []byte, signature []byte, keys []jwkKey) bool {
	digest := sha256.Sum256(signingInput)
	for _, k := range keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if k.Alg != "" && k.Alg != alg {
			continue
		}
		if kid != "" && k.Kid != kid {
			continue
		}
		switch alg {
		case "RS256":
			if k.Kty != "RSA" {
				continue
			}
			pub, err := rsaPublicKeyFromJWK(k)
			if err != nil {
				continue
			}
			if rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], signature) == nil {
				return true
			}
		case "ES256":
			if k.Kty != "EC" || k.Crv != "P-256" || len(signature) != 64 {
				continue
			}
			pub, err := ecPublicKeyFromJWK(k)
			if err != nil {
				continue
			}
			r := new(big.Int).SetBytes(signature[:32])
			s := new(big.Int).SetBytes(signature[32:])
			if ecdsa.Verify(pub, digest[:], r, s) {
				return true
			}
		}
	}
	return false
}

func rsaPublicKeyFromJWK(k jwkKey) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil || len(nBytes) == 0 {
		return nil, errors.New("invalid rsa n")
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil || len(eBytes) == 0 || len(eBytes) > 8 {
		return nil, errors.New("invalid rsa e")
	}
	var eInt int
	for _, b := range eBytes {
		eInt = (eInt << 8) | int(b)
	}
	if eInt < 3 {
		return nil, errors.New("invalid rsa exponent")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: eInt}, nil
}

func ecPublicKeyFromJWK(k jwkKey) (*ecdsa.PublicKey, error) {
	xBytes, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil || len(xBytes) == 0 {
		return nil, errors.New("invalid ec x")
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil || len(yBytes) == 0 {
		return nil, errors.New("invalid ec y")
	}
	return &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(xBytes),
		Y:     new(big.Int).SetBytes(yBytes),
	}, nil
}

func validateOIDCClaims(claims map[string]any, issuer string, audience string, now time.Time) bool {
	if iss, _ := claims["iss"].(string); iss != issuer {
		return false
	}
	audOK := false
	switch aud := claims["aud"].(type) {
	case string:
		audOK = aud == audience
	case []any:
		for _, item := range aud {
			if s, ok := item.(string); ok && s == audience {
				audOK = true
				break
			}
		}
	}
	if !audOK {
		return false
	}
	exp, ok := claims["exp"].(float64)
	if !ok || now.Unix() > int64(exp)+int64(jwtClockTolerance.Seconds()) {
		return false
	}
	if _, ok := claims["iat"].(float64); !ok {
		return false
	}
	if sub, _ := claims["sub"].(string); strings.TrimSpace(sub) == "" {
		return false
	}
	if nbfRaw, hasNbf := claims["nbf"]; hasNbf {
		nbf, ok := nbfRaw.(float64)
		if !ok || now.Unix()+int64(jwtClockTolerance.Seconds()) < int64(nbf) {
			return false
		}
	}
	return true
}
