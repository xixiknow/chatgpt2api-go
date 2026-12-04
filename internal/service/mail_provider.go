package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

type MailConfig struct {
	RequestTimeout int                 `json:"request_timeout"`
	WaitTimeout    int                 `json:"wait_timeout"`
	WaitInterval   int                 `json:"wait_interval"`
	UserAgent      string              `json:"user_agent"`
	Providers      []MailProviderEntry `json:"providers"`
}

type MailProviderEntry struct {
	Type            string   `json:"type"`
	Enable          bool     `json:"enable"`
	APIBase         string   `json:"api_base,omitempty"`
	APIKey          string   `json:"api_key,omitempty"`
	AdminEmail      string   `json:"admin_email,omitempty"`
	AdminPassword   string   `json:"admin_password,omitempty"`
	Domain          []string `json:"domain,omitempty"`
	DefaultDomain   string   `json:"default_domain,omitempty"`
	Subdomain       string   `json:"subdomain,omitempty"`
	Wildcard        bool     `json:"wildcard,omitempty"`
	RandomSubdomain bool     `json:"random_subdomain,omitempty"`
	ExpiryTime      int      `json:"expiry_time,omitempty"`
}

type Mailbox struct {
	Provider    string   `json:"provider"`
	ProviderRef string   `json:"provider_ref"`
	Address     string   `json:"address"`
	Token       string   `json:"token,omitempty"`
	Password    string   `json:"password,omitempty"`
	AccountID   string   `json:"account_id,omitempty"`
	EmailID     string   `json:"email_id,omitempty"`
	MailboxName string   `json:"mailbox_name,omitempty"`
	SeenRefs    []string `json:"_seen_code_message_refs,omitempty"`
}

type mailMessage struct {
	MessageID   string
	Subject     string
	Sender      string
	TextContent string
	HTMLContent string
}

var (
	otpStyleRegex  = regexp.MustCompile(`(?is)background-color:\s*#F3F3F3[^>]*>[\s\S]*?(\d{6})[\s\S]*?</p>`)
	otpLabelRegex  = regexp.MustCompile(`(?i)(?:Verification code|code is|代码为|验证码)[:\s]*(\d{6})`)
	otpTagRegex    = regexp.MustCompile(`>\s*(\d{6})\s*<`)
	otpWordRegex   = regexp.MustCompile(`\b(\d{6})\b`)
	mailRR         sync.Mutex
	mailProvIdx    int
	mailDomainIdx  int
)

func mailHTTPClient(timeoutSec int) *http.Client {
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	return &http.Client{
		Timeout: time.Duration(timeoutSec) * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
}

func randomLower(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	return randomFromAlphabet(letters, n)
}

func randomDigits(n int) string {
	const digits = "0123456789"
	return randomFromAlphabet(digits, n)
}

func randomAlphaNum(n int) string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	return randomFromAlphabet(chars, n)
}

func randomFromAlphabet(alphabet string, n int) string {
	b := make([]byte, n)
	maxIdx := big.NewInt(int64(len(alphabet)))
	for i := range n {
		v, _ := rand.Int(rand.Reader, maxIdx)
		b[i] = alphabet[v.Int64()]
	}
	return string(b)
}

func randomMailboxName() string {
	return randomLower(5) + randomDigits(2) + randomLower(2)
}

func nextDomain(domains []string) (string, error) {
	clean := make([]string, 0, len(domains))
	for _, d := range domains {
		if trimmed := strings.TrimSpace(strings.TrimPrefix(d, "@")); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return "", errors.New("mail.domain 不能为空")
	}
	if len(clean) == 1 {
		return clean[0], nil
	}
	mailRR.Lock()
	defer mailRR.Unlock()
	val := clean[mailDomainIdx%len(clean)]
	mailDomainIdx = (mailDomainIdx + 1) % len(clean)
	return val, nil
}

func extractOTPCode(msg mailMessage) string {
	content := strings.TrimSpace(msg.Subject + "\n" + msg.TextContent + "\n" + msg.HTMLContent)
	if content == "" {
		return ""
	}
	if m := otpStyleRegex.FindStringSubmatch(content); len(m) > 1 && m[1] != "177010" {
		return m[1]
	}
	if m := otpLabelRegex.FindStringSubmatch(content); len(m) > 1 && m[1] != "177010" {
		return m[1]
	}
	for _, m := range otpTagRegex.FindAllStringSubmatch(content, -1) {
		if len(m) > 1 && m[1] != "177010" {
			return m[1]
		}
	}
	for _, m := range otpWordRegex.FindAllStringSubmatch(content, -1) {
		if len(m) > 1 && m[1] != "177010" {
			return m[1]
		}
	}
	return ""
}

func messageRef(provider string, mailbox string, msg mailMessage) string {
	if msg.MessageID != "" {
		return fmt.Sprintf("id:%s:%s:%s", provider, mailbox, msg.MessageID)
	}
	sum := sha256.Sum256([]byte(msg.Subject + "\n" + msg.Sender + "\n" + msg.TextContent + "\n" + msg.HTMLContent))
	return fmt.Sprintf("content:%s:%s:%s", provider, mailbox, hex.EncodeToString(sum[:8]))
}

func selectMailEntry(cfg MailConfig, ref string, providerType string, address string) (MailProviderEntry, string, error) {
	type indexed struct {
		entry MailProviderEntry
		ref   string
	}
	all := make([]indexed, 0, len(cfg.Providers))
	enabled := make([]indexed, 0, len(cfg.Providers))
	for i, p := range cfg.Providers {
		r := fmt.Sprintf("%s#%d", p.Type, i+1)
		all = append(all, indexed{p, r})
		if p.Enable {
			enabled = append(enabled, indexed{p, r})
		}
	}
	if ref != "" {
		for _, item := range all {
			if item.ref == ref {
				return item.entry, item.ref, nil
			}
		}
	}
	if providerType != "" {
		for _, item := range enabled {
			if item.entry.Type == providerType {
				return item.entry, item.ref, nil
			}
		}
		for _, item := range all {
			if item.entry.Type == providerType {
				return item.entry, item.ref, nil
			}
		}
	}
	if address != "" && strings.Contains(address, "@") {
		domain := strings.ToLower(strings.SplitN(address, "@", 2)[1])
		for _, item := range enabled {
			candidates := append([]string{}, item.entry.Domain...)
			if item.entry.DefaultDomain != "" {
				candidates = append(candidates, item.entry.DefaultDomain)
			}
			for _, c := range candidates {
				norm := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(c), "@"), "*."))
				if norm != "" && (domain == norm || strings.HasSuffix(domain, "."+norm)) {
					return item.entry, item.ref, nil
				}
			}
		}
	}
	if len(enabled) == 0 {
		return MailProviderEntry{}, "", errors.New("没有已启用的临时邮箱服务（请先在注册机配置中启用至少一个邮箱 Provider）")
	}
	mailRR.Lock()
	chosen := enabled[mailProvIdx%len(enabled)]
	mailProvIdx = (mailProvIdx + 1) % len(enabled)
	mailRR.Unlock()
	return chosen.entry, chosen.ref, nil
}

func CreateTempMailbox(ctx context.Context, cfg MailConfig) (Mailbox, error) {
	entry, ref, err := selectMailEntry(cfg, "", "", "")
	if err != nil {
		return Mailbox{}, err
	}
	client := mailHTTPClient(cfg.RequestTimeout)
	ua := cfg.UserAgent
	if ua == "" {
		ua = "Mozilla/5.0"
	}
	name := randomMailboxName()
	switch entry.Type {
	case "cloudflare_temp_email":
		domain, err := nextDomain(entry.Domain)
		if err != nil {
			return Mailbox{}, err
		}
		data, err := mailJSONReq(ctx, client, http.MethodPost, strings.TrimSuffix(entry.APIBase, "/")+"/admin/new_address", map[string]string{
			"x-admin-auth": entry.AdminPassword, "User-Agent": ua,
		}, map[string]any{"enablePrefix": true, "name": name, "domain": domain})
		if err != nil {
			return Mailbox{}, err
		}
		addr, tok := strField(data, "address"), strField(data, "jwt")
		if addr == "" || tok == "" {
			return Mailbox{}, errors.New("CloudflareTempMail 缺少 address 或 jwt")
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, Token: tok}, nil

	case "tempmail_lol":
		payload := map[string]any{}
		if len(entry.Domain) > 0 {
			dom, err := nextDomain(entry.Domain)
			if err == nil {
				if strings.HasPrefix(dom, "*.") {
					dom = randomAlphaNum(6) + "." + strings.TrimPrefix(dom, "*.")
				}
				payload["domain"] = dom
				payload["prefix"] = name
			}
		}
		headers := map[string]string{"User-Agent": ua}
		if entry.APIKey != "" {
			headers["Authorization"] = "Bearer " + entry.APIKey
		}
		data, err := mailJSONReq(ctx, client, http.MethodPost, "https://api.tempmail.lol/v2/inbox/create", headers, payload)
		if err != nil {
			return Mailbox{}, err
		}
		addr, tok := strField(data, "address"), strField(data, "token")
		if addr == "" || tok == "" {
			return Mailbox{}, errors.New("TempMail.lol 缺少 address 或 token")
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, Token: tok}, nil

	case "duckmail":
		dom := strings.TrimSpace(entry.DefaultDomain)
		if dom == "" {
			dom = "duckmail.sbs"
		}
		addr := name + "@" + dom
		pwd := randomAlphaNum(12)
		headers := map[string]string{"User-Agent": ua, "Authorization": "Bearer " + entry.APIKey}
		acc, err := mailJSONReq(ctx, client, http.MethodPost, "https://api.duckmail.sbs/accounts", headers, map[string]any{"address": addr, "password": pwd})
		if err != nil {
			return Mailbox{}, err
		}
		tokData, err := mailJSONReq(ctx, client, http.MethodPost, "https://api.duckmail.sbs/token", headers, map[string]any{"address": addr, "password": pwd})
		if err != nil {
			return Mailbox{}, err
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, Token: strField(tokData, "token"), Password: pwd, AccountID: strField(acc, "id")}, nil

	case "gptmail":
		headers := map[string]string{"User-Agent": ua, "X-API-Key": entry.APIKey}
		method := http.MethodGet
		var payload any
		if entry.DefaultDomain != "" {
			method = http.MethodPost
			payload = map[string]any{"prefix": name, "domain": entry.DefaultDomain}
		}
		data, err := mailJSONReq(ctx, client, method, "https://mail.chatgpt.org.uk/api/generate-email", headers, payload)
		if err != nil {
			return Mailbox{}, err
		}
		if nested, ok := data["data"].(map[string]any); ok {
			data = nested
		}
		addr := strField(data, "email")
		if addr == "" {
			return Mailbox{}, errors.New("GPTMail 缺少 email")
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr}, nil

	case "moemail":
		dom, err := nextDomain(entry.Domain)
		if err != nil {
			return Mailbox{}, err
		}
		headers := map[string]string{"User-Agent": ua, "X-API-Key": entry.APIKey}
		data, err := mailJSONReq(ctx, client, http.MethodPost, strings.TrimSuffix(entry.APIBase, "/")+"/api/emails/generate", headers, map[string]any{
			"name": name, "expiryTime": entry.ExpiryTime, "domain": dom,
		})
		if err != nil {
			return Mailbox{}, err
		}
		addr, id := strField(data, "email"), strField(data, "id")
		if id == "" {
			id = strField(data, "email_id")
		}
		if addr == "" || id == "" {
			return Mailbox{}, errors.New("MoEmail 缺少 email 或 id")
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, EmailID: id}, nil

	case "inbucket":
		dom, err := nextDomain(entry.Domain)
		if err != nil {
			return Mailbox{}, err
		}
		if entry.RandomSubdomain {
			dom = randomAlphaNum(6) + "." + dom
		}
		addr := name + "@" + dom
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, MailboxName: name}, nil

	case "cloudmail":
		dom, err := nextDomain(entry.Domain)
		if err != nil {
			return Mailbox{}, err
		}
		tok, err := cloudMailLogin(ctx, client, entry, ua)
		if err != nil {
			return Mailbox{}, err
		}
		addr := name + "@" + dom
		data, err := mailJSONReq(ctx, client, http.MethodPost, strings.TrimSuffix(entry.APIBase, "/")+"/account/add", map[string]string{
			"Authorization": tok, "User-Agent": ua,
		}, map[string]any{"email": addr})
		if err != nil {
			return Mailbox{}, err
		}
		nested, _ := data["data"].(map[string]any)
		accID := strField(nested, "accountId")
		if accID == "" {
			return Mailbox{}, errors.New("CloudMail 缺少 accountId")
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, AccountID: accID, Token: tok}, nil

	case "yyds_mail":
		base := strings.TrimSuffix(strings.TrimSpace(entry.APIBase), "/")
		if base == "" {
			base = "https://maliapi.215.im/v1"
		}
		payload := map[string]any{"localPart": name}
		if len(entry.Domain) > 0 {
			if dom, err := nextDomain(entry.Domain); err == nil {
				payload["domain"] = dom
			}
		}
		if entry.Subdomain != "" {
			payload["subdomain"] = entry.Subdomain
		}
		path := "/accounts"
		if entry.Wildcard {
			path = "/accounts/wildcard"
		}
		data, err := mailJSONReq(ctx, client, http.MethodPost, base+path, map[string]string{
			"X-API-Key": entry.APIKey, "User-Agent": ua,
		}, payload)
		if err != nil {
			return Mailbox{}, err
		}
		if nested, ok := data["data"].(map[string]any); ok {
			data = nested
		}
		addr := firstNonEmpty(strField(data, "address"), strField(data, "email"))
		tok := firstNonEmpty(strField(data, "token"), strField(data, "temp_token"), strField(data, "tempToken"), strField(data, "access_token"))
		if addr == "" || tok == "" {
			return Mailbox{}, errors.New("YYDSMail 缺少 address 或 token")
		}
		return Mailbox{Provider: entry.Type, ProviderRef: ref, Address: addr, Token: tok, AccountID: strField(data, "id")}, nil

	default:
		return Mailbox{}, fmt.Errorf("不支持的邮箱类型: %s", entry.Type)
	}
}

func WaitForOTPCode(ctx context.Context, cfg MailConfig, mailbox *Mailbox) (string, error) {
	entry, _, err := selectMailEntry(cfg, mailbox.ProviderRef, mailbox.Provider, mailbox.Address)
	if err != nil {
		return "", err
	}
	timeout := max(10, cfg.WaitTimeout)
	interval := max(1, cfg.WaitInterval)
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	seen := map[string]bool{}
	for _, r := range mailbox.SeenRefs {
		seen[r] = true
	}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		msg, err := fetchLatestMail(ctx, cfg, entry, mailbox)
		if err == nil && msg != nil {
			ref := messageRef(entry.Type, mailbox.Address, *msg)
			if !seen[ref] {
				if code := extractOTPCode(*msg); code != "" {
					seen[ref] = true
					mailbox.SeenRefs = append(mailbox.SeenRefs, ref)
					return code, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(interval) * time.Second):
		}
	}
	return "", errors.New("等待邮箱验证码超时")
}

func DeleteTempMailbox(ctx context.Context, cfg MailConfig, mailbox Mailbox) error {
	if mailbox.Address == "" {
		return nil
	}
	entry, _, err := selectMailEntry(cfg, mailbox.ProviderRef, mailbox.Provider, mailbox.Address)
	if err != nil {
		return err
	}
	client := mailHTTPClient(cfg.RequestTimeout)
	ua := cfg.UserAgent
	if ua == "" {
		ua = "Mozilla/5.0"
	}
	switch entry.Type {
	case "duckmail":
		accID := strings.TrimPrefix(mailbox.AccountID, "/accounts/")
		if accID == "" {
			return nil
		}
		_, err = mailJSONReq(ctx, client, http.MethodDelete, "https://api.duckmail.sbs/accounts/"+accID, map[string]string{
			"Authorization": "Bearer " + entry.APIKey, "User-Agent": ua,
		}, nil)
		return err
	case "moemail":
		if mailbox.EmailID == "" {
			return nil
		}
		_, err = mailJSONReq(ctx, client, http.MethodDelete, strings.TrimSuffix(entry.APIBase, "/")+"/api/emails/"+mailbox.EmailID, map[string]string{
			"X-API-Key": entry.APIKey, "User-Agent": ua,
		}, nil)
		return err
	case "inbucket":
		name := mailbox.MailboxName
		if name == "" {
			name = strings.SplitN(mailbox.Address, "@", 2)[0]
		}
		_, err = mailJSONReq(ctx, client, http.MethodDelete, strings.TrimSuffix(entry.APIBase, "/")+"/api/v1/mailbox/"+url.PathEscape(name), map[string]string{"User-Agent": ua}, nil)
		return err
	case "cloudmail":
		if mailbox.AccountID == "" {
			return nil
		}
		tok, err := cloudMailLogin(ctx, client, entry, ua)
		if err != nil {
			return err
		}
		_, err = mailJSONReq(ctx, client, http.MethodDelete, strings.TrimSuffix(entry.APIBase, "/")+"/account/delete?accountId="+url.QueryEscape(mailbox.AccountID), map[string]string{
			"Authorization": tok, "User-Agent": ua,
		}, nil)
		return err
	default:
		return nil
	}
}

func fetchLatestMail(ctx context.Context, cfg MailConfig, entry MailProviderEntry, mailbox *Mailbox) (*mailMessage, error) {
	client := mailHTTPClient(cfg.RequestTimeout)
	ua := cfg.UserAgent
	if ua == "" {
		ua = "Mozilla/5.0"
	}
	switch entry.Type {
	case "cloudflare_temp_email":
		data, err := mailJSONReq(ctx, client, http.MethodGet, strings.TrimSuffix(entry.APIBase, "/")+"/api/mails?limit=10&offset=0", map[string]string{
			"Authorization": "Bearer " + mailbox.Token, "User-Agent": ua,
		}, nil)
		if err != nil {
			return nil, err
		}
		items := sliceField(data, "results")
		if len(items) == 0 {
			return nil, nil
		}
		return parseGenericMail(items[0]), nil

	case "tempmail_lol":
		headers := map[string]string{"User-Agent": ua}
		if entry.APIKey != "" {
			headers["Authorization"] = "Bearer " + entry.APIKey
		}
		data, err := mailJSONReq(ctx, client, http.MethodGet, "https://api.tempmail.lol/v2/inbox?token="+url.QueryEscape(mailbox.Token), headers, nil)
		if err != nil {
			return nil, err
		}
		items := sliceField(data, "emails")
		if len(items) == 0 {
			items = sliceField(data, "messages")
		}
		if len(items) == 0 {
			return nil, nil
		}
		return parseGenericMail(items[len(items)-1]), nil

	case "duckmail":
		headers := map[string]string{"Authorization": "Bearer " + mailbox.Token, "User-Agent": ua}
		data, err := mailJSONReq(ctx, client, http.MethodGet, "https://api.duckmail.sbs/messages?page=1", headers, nil)
		if err != nil {
			return nil, err
		}
		items := firstSlice(data, "hydra:member", "member", "data")
		if len(items) == 0 {
			return nil, nil
		}
		item := items[0]
		id := strings.TrimPrefix(firstNonEmpty(strField(item, "id"), strField(item, "@id")), "/messages/")
		if id != "" {
			if detail, err := mailJSONReq(ctx, client, http.MethodGet, "https://api.duckmail.sbs/messages/"+id, headers, nil); err == nil {
				item = detail
			}
		}
		return parseGenericMail(item), nil

	case "gptmail":
		headers := map[string]string{"X-API-Key": entry.APIKey, "User-Agent": ua}
		data, err := mailJSONReq(ctx, client, http.MethodGet, "https://mail.chatgpt.org.uk/api/emails?email="+url.QueryEscape(mailbox.Address), headers, nil)
		if err != nil {
			return nil, err
		}
		if nested, ok := data["data"].(map[string]any); ok {
			data = nested
		}
		items := sliceField(data, "emails")
		if len(items) == 0 {
			return nil, nil
		}
		item := items[0]
		if id := strField(item, "id"); id != "" {
			if detail, err := mailJSONReq(ctx, client, http.MethodGet, "https://mail.chatgpt.org.uk/api/email/"+id, headers, nil); err == nil {
				if nested, ok := detail["data"].(map[string]any); ok {
					item = nested
				} else {
					item = detail
				}
			}
		}
		return parseGenericMail(item), nil

	case "moemail":
		headers := map[string]string{"X-API-Key": entry.APIKey, "User-Agent": ua}
		data, err := mailJSONReq(ctx, client, http.MethodGet, strings.TrimSuffix(entry.APIBase, "/")+"/api/emails/"+mailbox.EmailID, headers, nil)
		if err != nil {
			return nil, err
		}
		items := sliceField(data, "messages")
		if len(items) == 0 {
			return nil, nil
		}
		item := items[len(items)-1]
		if id := firstNonEmpty(strField(item, "id"), strField(item, "message_id")); id != "" {
			if detail, err := mailJSONReq(ctx, client, http.MethodGet, strings.TrimSuffix(entry.APIBase, "/")+"/api/emails/"+mailbox.EmailID+"/"+id, headers, nil); err == nil {
				if msg, ok := detail["message"].(map[string]any); ok {
					item = msg
				} else {
					item = detail
				}
			}
		}
		return parseGenericMail(item), nil

	case "inbucket":
		name := mailbox.MailboxName
		if name == "" {
			name = strings.SplitN(mailbox.Address, "@", 2)[0]
		}
		raw, err := mailRawReq(ctx, client, http.MethodGet, strings.TrimSuffix(entry.APIBase, "/")+"/api/v1/mailbox/"+url.PathEscape(name), map[string]string{"User-Agent": ua}, nil)
		if err != nil {
			return nil, err
		}
		var list []map[string]any
		if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
			return nil, nil
		}
		item := list[len(list)-1]
		id := strField(item, "id")
		if id == "" {
			return nil, nil
		}
		detail, err := mailJSONReq(ctx, client, http.MethodGet, strings.TrimSuffix(entry.APIBase, "/")+"/api/v1/mailbox/"+url.PathEscape(name)+"/"+url.PathEscape(id), map[string]string{"User-Agent": ua}, nil)
		if err != nil {
			return nil, err
		}
		bodyMap, _ := detail["body"].(map[string]any)
		return &mailMessage{
			MessageID:   id,
			Subject:     strField(detail, "subject"),
			Sender:      strField(detail, "from"),
			TextContent: strField(bodyMap, "text"),
			HTMLContent: strField(bodyMap, "html"),
		}, nil

	case "cloudmail":
		tok := mailbox.Token
		if tok == "" {
			var err error
			tok, err = cloudMailLogin(ctx, client, entry, ua)
			if err != nil {
				return nil, err
			}
			mailbox.Token = tok
		}
		data, err := mailJSONReq(ctx, client, http.MethodGet, strings.TrimSuffix(entry.APIBase, "/")+"/email/list?accountId="+url.QueryEscape(mailbox.AccountID)+"&allReceive=0&type=1&size=10&emailId=0&timeSort=0", map[string]string{
			"Authorization": tok, "User-Agent": ua,
		}, nil)
		if err != nil {
			return nil, err
		}
		nested, _ := data["data"].(map[string]any)
		items := sliceField(nested, "list")
		if len(items) == 0 {
			return nil, nil
		}
		item := items[0]
		return &mailMessage{
			MessageID:   firstNonEmpty(strField(item, "emailId"), strField(item, "id")),
			Subject:     strField(item, "subject"),
			Sender:      firstNonEmpty(strField(item, "sendEmail"), strField(item, "from")),
			TextContent: strField(item, "text"),
			HTMLContent: strField(item, "content"),
		}, nil

	case "yyds_mail":
		base := strings.TrimSuffix(strings.TrimSpace(entry.APIBase), "/")
		if base == "" {
			base = "https://maliapi.215.im/v1"
		}
		headers := map[string]string{"Authorization": "Bearer " + mailbox.Token, "User-Agent": ua}
		data, err := mailJSONReq(ctx, client, http.MethodGet, base+"/messages?address="+url.QueryEscape(mailbox.Address), headers, nil)
		if err != nil {
			return nil, err
		}
		if nested, ok := data["data"].(map[string]any); ok {
			data = nested
		}
		items := firstSlice(data, "items", "messages", "data")
		if len(items) == 0 {
			return nil, nil
		}
		item := items[0]
		if id := firstNonEmpty(strField(item, "id"), strField(item, "message_id")); id != "" {
			if detail, err := mailJSONReq(ctx, client, http.MethodGet, base+"/messages/"+id+"?address="+url.QueryEscape(mailbox.Address), headers, nil); err == nil {
				if nested, ok := detail["data"].(map[string]any); ok {
					item = nested
				} else {
					item = detail
				}
			}
		}
		return parseGenericMail(item), nil
	}
	return nil, nil
}

func cloudMailLogin(ctx context.Context, client *http.Client, entry MailProviderEntry, ua string) (string, error) {
	data, err := mailJSONReq(ctx, client, http.MethodPost, strings.TrimSuffix(entry.APIBase, "/")+"/login", map[string]string{"User-Agent": ua}, map[string]any{
		"email": entry.AdminEmail, "password": entry.AdminPassword,
	})
	if err != nil {
		return "", err
	}
	nested, _ := data["data"].(map[string]any)
	tok := strField(nested, "token")
	if tok == "" {
		return "", errors.New("CloudMail 登录未返回 token")
	}
	return tok, nil
}

func mailRawReq(ctx context.Context, client *http.Client, method string, endpoint string, headers map[string]string, payload any) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return raw, nil
}

func mailJSONReq(ctx context.Context, client *http.Client, method string, endpoint string, headers map[string]string, payload any) (map[string]any, error) {
	raw, err := mailRawReq(ctx, client, method, endpoint, headers, payload)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		return obj, nil
	}
	var arr []any
	if json.Unmarshal(raw, &arr) == nil {
		return map[string]any{"results": arr, "emails": arr, "data": arr}, nil
	}
	return map[string]any{}, nil
}

func parseGenericMail(item map[string]any) *mailMessage {
	html := firstNonEmpty(strField(item, "html_content"), strField(item, "html"), strField(item, "html_body"), strField(item, "body_html"))
	if html == "" {
		if arr, ok := item["html"].([]any); ok {
			parts := make([]string, 0, len(arr))
			for _, v := range arr {
				parts = append(parts, fmt.Sprint(v))
			}
			html = strings.Join(parts, "")
		}
	}
	return &mailMessage{
		MessageID:   firstNonEmpty(strField(item, "id"), strField(item, "message_id"), strField(item, "_id")),
		Subject:     strField(item, "subject"),
		Sender:      firstNonEmpty(strField(item, "from"), strField(item, "from_address"), strField(item, "sender")),
		TextContent: firstNonEmpty(strField(item, "text_content"), strField(item, "text"), strField(item, "body"), strField(item, "content"), strField(item, "raw")),
		HTMLContent: html,
	}
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
		if f, ok := v.(float64); ok {
			return fmt.Sprintf("%.0f", f)
		}
	}
	return ""
}

func sliceField(m map[string]any, key string) []map[string]any {
	if m == nil {
		return nil
	}
	arr, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, raw := range arr {
		if item, ok := raw.(map[string]any); ok {
			out = append(out, item)
		}
	}
	return out
}

func firstSlice(m map[string]any, keys ...string) []map[string]any {
	for _, k := range keys {
		if items := sliceField(m, k); len(items) > 0 {
			return items
		}
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
