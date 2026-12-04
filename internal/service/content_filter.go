package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
)

var (
	ErrContentBlocked = errors.New("请求内容未通过安全审核")
	ErrQuotaExceeded  = errors.New("当前账户额度不足")
	ErrTierForbidden  = errors.New("当前密钥等级无权使用该高分辨率模型或通道")
)

type ContentFilter struct {
	config *config.Config
	proxy  *ProxyService
}

func NewContentFilter(cfg *config.Config, proxy *ProxyService) *ContentFilter {
	return &ContentFilter{config: cfg, proxy: proxy}
}

// Check runs Layer 1 (local sensitive word blocklist) followed by Layer 2 (optional AI moderation).
func (f *ContentFilter) Check(ctx context.Context, texts ...string) error {
	if f == nil || f.config == nil {
		return nil
	}
	combined := strings.TrimSpace(strings.Join(texts, "\n"))
	if combined == "" {
		return nil
	}
	lower := strings.ToLower(combined)
	for _, word := range f.config.Security.SensitiveWords {
		trimmed := strings.TrimSpace(word)
		if trimmed == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(trimmed)) {
			return fmt.Errorf("%w：包含受限关键词", ErrContentBlocked)
		}
	}
	review := f.config.Security.AIReview
	if !review.Enabled || strings.TrimSpace(review.BaseURL) == "" || strings.TrimSpace(review.Model) == "" {
		return nil
	}
	return f.aiReview(ctx, combined, review)
}

func (f *ContentFilter) aiReview(ctx context.Context, text string, review config.AIReviewSettings) error {
	systemPrompt := strings.TrimSpace(review.Prompt)
	if systemPrompt == "" {
		systemPrompt = "你是一个严格的内容安全审核员。如果用户输入包含违法、暴力、色情、自残或严重违规内容，请只回复 REJECT；否则只回复 ALLOW。"
	}
	endpoint := strings.TrimSuffix(strings.TrimSpace(review.BaseURL), "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		if !strings.HasSuffix(endpoint, "/v1") {
			endpoint += "/v1"
		}
		endpoint += "/chat/completions"
	}
	payload := map[string]any{
		"model":       review.Model,
		"temperature": 0,
		"max_tokens":  32,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": text},
		},
	}
	data, _ := json.Marshal(payload)
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	if review.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+review.APIKey)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil // fail-open if external moderation endpoint is unreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) != nil || len(parsed.Choices) == 0 {
		return nil
	}
	verdict := strings.ToUpper(strings.TrimSpace(parsed.Choices[0].Message.Content))
	if strings.Contains(verdict, "REJECT") || strings.Contains(verdict, "BLOCK") || strings.Contains(verdict, "DENY") {
		return fmt.Errorf("%w：未通过 AI 安全审核", ErrContentBlocked)
	}
	return nil
}
