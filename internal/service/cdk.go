package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

const cdkCharset = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

var customCDKPattern = regexp.MustCompile(`^[A-Z0-9_-]{4,32}$`)

type CDKService struct {
	repo *repository.Repository
	auth *AuthService
	mu   sync.Mutex
}

func NewCDKService(repo *repository.Repository, auth *AuthService) *CDKService {
	return &CDKService{repo: repo, auth: auth}
}

type BatchCreateCDKInput struct {
	Count       int
	UsageType   string // "single" | "multiple"
	MaxUses     int    // 0 = unlimited for multiple
	CustomCode  string
	ExpiresAt   *time.Time
	Tier        string
	Plan        []string
	Route       []string
	QuotaConfig map[string]any
}

func (s *CDKService) BatchCreate(ctx context.Context, in BatchCreateCDKInput) ([]repository.CDK, error) {
	usageType := strings.ToLower(strings.TrimSpace(in.UsageType))
	if usageType != "multiple" {
		usageType = "single"
	}
	count := in.Count
	if usageType == "multiple" {
		count = 1
	}
	if count < 1 || count > 1000 {
		return nil, errors.New("生成数量必须在 1 到 1000 之间")
	}
	maxUses := 1
	if usageType == "multiple" {
		maxUses = max(0, in.MaxUses)
	}
	plan := in.Plan
	if len(plan) == 0 {
		plan = []string{"free"}
	}
	route := in.Route
	if len(route) == 0 {
		route = []string{"web"}
	}
	tier := normalizeTier(in.Tier)
	now := time.Now().UTC()

	items := make([]repository.CDK, 0, count)
	seen := map[string]bool{}
	for i := 0; i < count; i++ {
		var code string
		if i == 0 && strings.TrimSpace(in.CustomCode) != "" {
			code = strings.ToUpper(strings.TrimSpace(in.CustomCode))
			if !customCDKPattern.MatchString(code) {
				return nil, errors.New("自定义兑换码需为 4–32 位大写字母、数字、下划线或短横线")
			}
			if _, err := s.repo.CDKByCode(ctx, code); err == nil {
				return nil, errors.New("该自定义兑换码已存在")
			}
		} else {
			for range 20 {
				candidate := generateCDKCode(16)
				if seen[candidate] {
					continue
				}
				if _, err := s.repo.CDKByCode(ctx, candidate); errors.Is(err, repository.ErrNotFound) {
					code = candidate
					break
				}
			}
			if code == "" {
				return nil, errors.New("生成唯一兑换码失败，请重试")
			}
		}
		seen[code] = true
		items = append(items, repository.CDK{
			ID:           strings.ReplaceAll(uuid.NewString(), "-", ""),
			Code:         code,
			UsageType:    usageType,
			MaxUses:      maxUses,
			CurrentUses:  0,
			ExpiresAt:    in.ExpiresAt,
			Tier:         tier,
			Plan:         strings.Join(plan, ","),
			Route:        strings.Join(route, ","),
			QuotaConfig:  cloneMap(in.QuotaConfig),
			UsageRecords: []map[string]any{},
			CreatedAt:    now,
		})
	}
	if err := s.repo.SaveCDKs(ctx, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *CDKService) List(ctx context.Context, status string, query string, offset int, limit int) ([]map[string]any, int, error) {
	all, err := s.repo.AllCDKs(ctx)
	if err != nil {
		return nil, 0, err
	}
	now := time.Now().UTC()
	qLower := strings.ToLower(strings.TrimSpace(query))
	filtered := make([]map[string]any, 0, len(all))
	for _, item := range all {
		st := cdkStatus(item, now)
		if status != "" && status != "all" && st != status {
			continue
		}
		if qLower != "" && !strings.Contains(strings.ToLower(item.Code), qLower) && !strings.Contains(strings.ToLower(item.UsedByName), qLower) && !strings.Contains(strings.ToLower(item.ID), qLower) {
			continue
		}
		filtered = append(filtered, cdkView(item, st))
	}
	total := len(filtered)
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []map[string]any{}, total, nil
	}
	end := total
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return filtered[offset:end], total, nil
}

func (s *CDKService) Stats(ctx context.Context) (map[string]int, error) {
	all, err := s.repo.AllCDKs(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	stats := map[string]int{"total": len(all), "active": 0, "used": 0, "expired": 0}
	for _, item := range all {
		stats[cdkStatus(item, now)]++
	}
	return stats, nil
}

func (s *CDKService) Update(ctx context.Context, id string, expiresAt *time.Time, clearExpiry bool, maxUses *int, tier *string, plan []string, route []string, quotaConfig map[string]any) (map[string]any, error) {
	item, err := s.repo.CDKByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if clearExpiry {
		item.ExpiresAt = nil
	} else if expiresAt != nil {
		item.ExpiresAt = expiresAt
	}
	if maxUses != nil && item.UsageType == "multiple" {
		item.MaxUses = max(0, *maxUses)
	}
	if tier != nil {
		item.Tier = normalizeTier(*tier)
	}
	if len(plan) > 0 {
		item.Plan = strings.Join(plan, ",")
	}
	if len(route) > 0 {
		item.Route = strings.Join(route, ",")
	}
	if quotaConfig != nil {
		item.QuotaConfig = cloneMap(quotaConfig)
	}
	if err := s.repo.SaveCDK(ctx, item); err != nil {
		return nil, err
	}
	return cdkView(item, cdkStatus(item, time.Now().UTC())), nil
}

func (s *CDKService) Delete(ctx context.Context, id string, force bool) error {
	item, err := s.repo.CDKByID(ctx, id)
	if err != nil {
		return err
	}
	if item.CurrentUses > 0 && !force {
		return errors.New("该 CDK 已被使用，如需删除请确认强制删除")
	}
	return s.repo.DeleteCDK(ctx, id)
}

// Redeem validates a CDK code and provisions a new user API key with the CDK's tier, routes, plans, and quotas.
func (s *CDKService) Redeem(ctx context.Context, code string, userName string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	normalized := strings.ToUpper(strings.TrimSpace(code))
	if normalized == "" {
		return nil, errors.New("请输入 CDK 兑换码")
	}
	userName = strings.TrimSpace(userName)
	if userName == "" {
		return nil, errors.New("请输入用户名")
	}
	item, err := s.repo.CDKByCode(ctx, normalized)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, errors.New("兑换码不存在，请检查拼写")
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	st := cdkStatus(item, now)
	if st == "expired" {
		return nil, errors.New("该兑换码已过期")
	}
	if st == "used" {
		return nil, errors.New("该兑换码已被使用或达到使用上限")
	}

	quota := quotaInputFromMap(item.QuotaConfig)
	createdKey, err := s.auth.CreateFull(ctx, CreateKeyInput{
		Name:  userName,
		Key:   GenerateUserAPIKey(),
		Tier:  item.Tier,
		Plan:  splitNonEmpty(item.Plan),
		Route: splitNonEmpty(item.Route),
		Quota: quota,
	})
	if err != nil {
		return nil, err
	}

	item.CurrentUses++
	item.UsedByName = createdKey.Name
	item.UsedByKeyID = createdKey.ID
	item.UsedAt = &now
	item.UsageRecords = append(item.UsageRecords, map[string]any{
		"user_name": createdKey.Name,
		"key_id":    createdKey.ID,
		"used_at":   now.Format(time.RFC3339),
	})
	if err := s.repo.SaveCDK(ctx, item); err != nil {
		return nil, err
	}
	return map[string]any{
		"key":          createdKey.Key,
		"key_id":       createdKey.ID,
		"name":         createdKey.Name,
		"account_tier": createdKey.Tier,
		"quotas":       KeyQuotaSnapshot(createdKey),
	}, nil
}

func cdkStatus(item repository.CDK, now time.Time) string {
	if item.ExpiresAt != nil && now.After(*item.ExpiresAt) {
		return "expired"
	}
	if item.UsageType == "multiple" {
		if item.MaxUses > 0 && item.CurrentUses >= item.MaxUses {
			return "used"
		}
		return "active"
	}
	if item.CurrentUses >= 1 {
		return "used"
	}
	return "active"
}

func cdkView(item repository.CDK, status string) map[string]any {
	return map[string]any{
		"id":            item.ID,
		"code":          item.Code,
		"status":        status,
		"usage_type":    item.UsageType,
		"max_uses":      item.MaxUses,
		"current_uses":  item.CurrentUses,
		"expires_at":    item.ExpiresAt,
		"account_tier":  item.Tier,
		"plan":          splitNonEmpty(item.Plan),
		"route":         splitNonEmpty(item.Route),
		"quota_config":  item.QuotaConfig,
		"used_by_name":  item.UsedByName,
		"used_by_key_id": item.UsedByKeyID,
		"used_at":       item.UsedAt,
		"usage_records": item.UsageRecords,
		"created_at":    item.CreatedAt,
	}
}

func generateCDKCode(length int) string {
	out := make([]byte, length)
	maxIdx := big.NewInt(int64(len(cdkCharset)))
	for i := range length {
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			out[i] = cdkCharset[i%len(cdkCharset)]
		} else {
			out[i] = cdkCharset[n.Int64()]
		}
	}
	return string(out)
}

func quotaInputFromMap(raw map[string]any) QuotaInput {
	if len(raw) == 0 {
		return QuotaInput{}
	}
	data, _ := json.Marshal(raw)
	var in QuotaInput
	_ = json.Unmarshal(data, &in)
	return in
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func ParseOptionalTime(raw string) (*time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, trimmed, time.Local); err == nil {
			utc := parsed.UTC()
			return &utc, nil
		}
	}
	return nil, fmt.Errorf("无法解析时间格式: %s", raw)
}
