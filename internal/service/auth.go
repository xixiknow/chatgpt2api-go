package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

var ErrUnauthorized = errors.New("密钥无效或已失效，请重新登录")

type Identity struct {
	ID            string
	Name          string
	Role          string
	Tier          string
	Plans         []string
	Routes        []string
	GroupID       string
	GroupName     string
	ImageMode     string
	AllowedModels []string
}

type QuotaBucket struct {
	Quota     int  `json:"quota"`
	Used      int  `json:"used"`
	Unlimited bool `json:"unlimited"`
	Remaining int  `json:"remaining"`
}

type QuotaSnapshot struct {
	ImageDaily   QuotaBucket `json:"image_daily"`
	ImageMonthly QuotaBucket `json:"image_monthly"`
	ImageTotal   QuotaBucket `json:"image_total"`
	ChatDaily    QuotaBucket `json:"chat_daily"`
	ChatMonthly  QuotaBucket `json:"chat_monthly"`
	ChatTotal    QuotaBucket `json:"chat_total"`
}

type QuotaInput struct {
	ImageDailyQuota       *int  `json:"image_daily_quota"`
	ImageDailyUnlimited   *bool `json:"image_daily_unlimited"`
	ImageMonthlyQuota     *int  `json:"image_monthly_quota"`
	ImageMonthlyUnlimited *bool `json:"image_monthly_unlimited"`
	ImageTotalQuota       *int  `json:"image_total_quota"`
	ImageTotalUnlimited   *bool `json:"image_total_unlimited"`

	ChatDailyQuota       *int  `json:"chat_daily_quota"`
	ChatDailyUnlimited   *bool `json:"chat_daily_unlimited"`
	ChatMonthlyQuota     *int  `json:"chat_monthly_quota"`
	ChatMonthlyUnlimited *bool `json:"chat_monthly_unlimited"`
	ChatTotalQuota       *int  `json:"chat_total_quota"`
	ChatTotalUnlimited   *bool `json:"chat_total_unlimited"`

	ResetImageDailyUsed   bool `json:"reset_image_daily_used"`
	ResetImageMonthlyUsed bool `json:"reset_image_monthly_used"`
	ResetImageTotalUsed   bool `json:"reset_image_total_used"`
	ResetChatDailyUsed    bool `json:"reset_chat_daily_used"`
	ResetChatMonthlyUsed  bool `json:"reset_chat_monthly_used"`
	ResetChatTotalUsed    bool `json:"reset_chat_total_used"`
}

type CreateKeyInput struct {
	Name    string
	Key     string
	Tier    string
	Plan    []string
	Route   []string
	GroupID string
	Quota   QuotaInput
}

type UpdateKeyInput struct {
	Name    *string
	Enabled *bool
	Key     *string
	Tier    *string
	Plan    []string
	Route   []string
	GroupID *string
	Quota   QuotaInput
}

type KeyGroupInput struct {
	Name        string
	Description string
	ImageMode   string
	Models      []string
	Plan        []string
	Route       []string
	Enabled     *bool
}

type KeyGroupView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ImageMode   string    `json:"image_mode"`
	Models      []string  `json:"models"`
	Plan        []string  `json:"plan"`
	Route       []string  `json:"route"`
	Enabled     bool      `json:"enabled"`
	KeyCount    int64     `json:"key_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type AuthService struct {
	repo       *repository.Repository
	adminKey   string
	mu         sync.RWMutex
	keys       map[string]cachedKey
	groups     map[string]cachedGroup
	keyLocksMu sync.Mutex
	keyLocks   map[string]*sync.Mutex
	touchMu    sync.Mutex
	dirtyTouch map[string]time.Time
	touchStop  chan struct{}
	touchDone  chan struct{}
	closeOnce  sync.Once
}

type cachedKey struct {
	item      repository.APIKey
	expiresAt time.Time
}

type cachedGroup struct {
	item      repository.KeyGroup
	found     bool
	expiresAt time.Time
}

func NewAuthService(repo *repository.Repository, adminKey string) *AuthService {
	s := &AuthService{
		repo:       repo,
		adminKey:   adminKey,
		keys:       map[string]cachedKey{},
		groups:     map[string]cachedGroup{},
		keyLocks:   map[string]*sync.Mutex{},
		dirtyTouch: map[string]time.Time{},
		touchStop:  make(chan struct{}),
		touchDone:  make(chan struct{}),
	}
	go s.touchLoop()
	return s
}

func (s *AuthService) keyQuotaLock(id string) *sync.Mutex {
	s.keyLocksMu.Lock()
	mu, ok := s.keyLocks[id]
	if !ok {
		mu = &sync.Mutex{}
		s.keyLocks[id] = mu
	}
	s.keyLocksMu.Unlock()
	return mu
}

func (s *AuthService) touchLoop() {
	defer close(s.touchDone)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.FlushTouches()
		case <-s.touchStop:
			s.FlushTouches()
			return
		}
	}
}

func (s *AuthService) scheduleTouch(id string, now time.Time) {
	s.touchMu.Lock()
	s.dirtyTouch[id] = now
	s.touchMu.Unlock()
}

func (s *AuthService) FlushTouches() {
	s.touchMu.Lock()
	if len(s.dirtyTouch) == 0 {
		s.touchMu.Unlock()
		return
	}
	batch := s.dirtyTouch
	s.dirtyTouch = make(map[string]time.Time, len(batch))
	s.touchMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.repo.BatchTouchAPIKeys(ctx, batch)
}

func (s *AuthService) Close() {
	s.closeOnce.Do(func() {
		close(s.touchStop)
		<-s.touchDone
	})
}

func (s *AuthService) apiKey(ctx context.Context, key string) (repository.APIKey, error) {
	s.mu.RLock()
	cached, ok := s.keys[key]
	s.mu.RUnlock()
	if ok && time.Now().Before(cached.expiresAt) {
		return cached.item, nil
	}
	item, err := s.repo.APIKeyByValue(ctx, key)
	if err != nil {
		return item, err
	}
	s.mu.Lock()
	s.keys[key] = cachedKey{item: item, expiresAt: time.Now().Add(30 * time.Second)}
	s.mu.Unlock()
	return item, nil
}

func (s *AuthService) keyGroup(ctx context.Context, groupID string) (repository.KeyGroup, bool) {
	s.mu.RLock()
	cached, ok := s.groups[groupID]
	s.mu.RUnlock()
	if ok && time.Now().Before(cached.expiresAt) {
		return cached.item, cached.found
	}
	group, err := s.repo.KeyGroupByID(ctx, groupID)
	found := err == nil
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return repository.KeyGroup{}, false
	}
	s.mu.Lock()
	s.groups[groupID] = cachedGroup{item: group, found: found, expiresAt: time.Now().Add(30 * time.Second)}
	s.mu.Unlock()
	return group, found
}

func (s *AuthService) clearKeys() {
	s.mu.Lock()
	clear(s.keys)
	clear(s.groups)
	s.mu.Unlock()
}

func (s *AuthService) Authenticate(ctx context.Context, authorization string, touch bool) (Identity, error) {
	scheme, key, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") || key == "" {
		return Identity{}, ErrUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(key), []byte(s.adminKey)) == 1 {
		return Identity{ID: "admin", Name: "管理员", Role: "admin", Tier: "premium", Routes: []string{"web", "codex"}}, nil
	}
	item, err := s.apiKey(ctx, key)
	if errors.Is(err, repository.ErrNotFound) {
		return Identity{}, ErrUnauthorized
	}
	if err != nil {
		return Identity{}, err
	}
	if touch {
		s.scheduleTouch(item.ID, time.Now().UTC())
	}
	tier := normalizeTier(item.Tier)
	ident := Identity{
		ID: item.ID, Name: item.Name, Role: item.Role, Tier: tier,
		Plans: splitNonEmpty(item.Plan), Routes: splitNonEmpty(item.Route),
		GroupID: strings.TrimSpace(item.GroupID), ImageMode: "native",
	}
	if ident.GroupID != "" {
		if group, found := s.keyGroup(ctx, ident.GroupID); found {
			if !group.Enabled {
				return Identity{}, ErrUnauthorized
			}
			ident.GroupName = group.Name
			ident.ImageMode = NormalizeGroupImageMode(group.ImageMode)
			ident.AllowedModels = splitNonEmpty(group.Models)
			if gPlans := splitNonEmpty(group.Plan); len(gPlans) > 0 {
				ident.Plans = gPlans
			}
			if gRoutes := splitNonEmpty(group.Route); len(gRoutes) > 0 {
				ident.Routes = gRoutes
			}
		}
	}
	return ident, nil
}

func (s *AuthService) Me(ctx context.Context, id Identity) (map[string]any, error) {
	if id.Role == "admin" {
		unlimited := QuotaBucket{Quota: 0, Used: 0, Unlimited: true, Remaining: -1}
		return map[string]any{
			"id": id.ID, "subject_id": id.ID, "name": id.Name, "role": "admin",
			"account_tier": "premium", "can_use_paid_image_accounts": true, "can_use_high_resolution": true,
			"quotas": QuotaSnapshot{
				ImageDaily: unlimited, ImageMonthly: unlimited, ImageTotal: unlimited,
				ChatDaily: unlimited, ChatMonthly: unlimited, ChatTotal: unlimited,
			},
		}, nil
	}
	kmu := s.keyQuotaLock(id.ID)
	kmu.Lock()
	defer kmu.Unlock()
	item, err := s.repo.APIKeyByID(ctx, id.ID)
	if err != nil {
		return nil, err
	}
	if rolloverQuota(&item, time.Now()) {
		_ = s.repo.SaveAPIKey(ctx, item)
	}
	tier := normalizeTier(item.Tier)
	isPremium := tier == "premium"
	return map[string]any{
		"id": item.ID, "subject_id": item.ID, "name": item.Name, "role": item.Role,
		"account_tier": tier, "can_use_paid_image_accounts": isPremium, "can_use_high_resolution": isPremium,
		"plan": splitNonEmpty(item.Plan), "route": splitNonEmpty(item.Route),
		"group_id": id.GroupID, "group_name": id.GroupName, "image_mode": id.ImageMode, "allowed_models": id.AllowedModels,
		"quotas": KeyQuotaSnapshot(item),
	}, nil
}

// ConsumeQuota pre-deducts quota before calling upstream; returns ErrQuotaExceeded if any bounded bucket lacks room.
func (s *AuthService) ConsumeQuota(ctx context.Context, id Identity, kind string, count int) error {
	if s == nil || id.Role == "admin" || count <= 0 {
		return nil
	}
	now := time.Now()
	day := now.Format("2006-01-02")
	month := now.Format("2006-01")
	if ok, err := s.repo.ConsumeAPIKeyQuotaFast(ctx, id.ID, kind, count, day, month); err != nil {
		return err
	} else if ok {
		return nil
	}
	kmu := s.keyQuotaLock(id.ID)
	kmu.Lock()
	defer kmu.Unlock()
	item, err := s.repo.APIKeyByID(ctx, id.ID)
	if err != nil {
		return err
	}
	rolloverQuota(&item, now)
	switch kind {
	case "image":
		if !item.ImageDailyUnlimited && item.ImageDailyUsed+count > item.ImageDailyQuota {
			return fmt.Errorf("%w（今日画图额度已用完：%d/%d）", ErrQuotaExceeded, item.ImageDailyUsed, item.ImageDailyQuota)
		}
		if !item.ImageMonthlyUnlimited && item.ImageMonthlyUsed+count > item.ImageMonthlyQuota {
			return fmt.Errorf("%w（本月画图额度已用完：%d/%d）", ErrQuotaExceeded, item.ImageMonthlyUsed, item.ImageMonthlyQuota)
		}
		if !item.ImageTotalUnlimited && item.ImageTotalUsed+count > item.ImageTotalQuota {
			return fmt.Errorf("%w（画图总额度已用完：%d/%d）", ErrQuotaExceeded, item.ImageTotalUsed, item.ImageTotalQuota)
		}
		item.ImageDailyUsed += count
		item.ImageMonthlyUsed += count
		item.ImageTotalUsed += count
	case "chat":
		if !item.ChatDailyUnlimited && item.ChatDailyUsed+count > item.ChatDailyQuota {
			return fmt.Errorf("%w（今日对话额度已用完：%d/%d）", ErrQuotaExceeded, item.ChatDailyUsed, item.ChatDailyQuota)
		}
		if !item.ChatMonthlyUnlimited && item.ChatMonthlyUsed+count > item.ChatMonthlyQuota {
			return fmt.Errorf("%w（本月对话额度已用完：%d/%d）", ErrQuotaExceeded, item.ChatMonthlyUsed, item.ChatMonthlyQuota)
		}
		if !item.ChatTotalUnlimited && item.ChatTotalUsed+count > item.ChatTotalQuota {
			return fmt.Errorf("%w（对话总额度已用完：%d/%d）", ErrQuotaExceeded, item.ChatTotalUsed, item.ChatTotalQuota)
		}
		item.ChatDailyUsed += count
		item.ChatMonthlyUsed += count
		item.ChatTotalUsed += count
	}
	return s.repo.SaveAPIKey(ctx, item)
}

// RefundQuota refunds pre-deducted quota on upstream failure or task cancellation.
func (s *AuthService) RefundQuota(ctx context.Context, id Identity, kind string, count int) {
	if s == nil || id.Role == "admin" || count <= 0 {
		return
	}
	now := time.Now()
	day := now.Format("2006-01-02")
	month := now.Format("2006-01")
	if ok, err := s.repo.RefundAPIKeyQuotaFast(ctx, id.ID, kind, count, day, month); err == nil && ok {
		return
	}
	kmu := s.keyQuotaLock(id.ID)
	kmu.Lock()
	defer kmu.Unlock()
	item, err := s.repo.APIKeyByID(ctx, id.ID)
	if err != nil {
		return
	}
	rolloverQuota(&item, now)
	switch kind {
	case "image":
		item.ImageDailyUsed = max(0, item.ImageDailyUsed-count)
		item.ImageMonthlyUsed = max(0, item.ImageMonthlyUsed-count)
		item.ImageTotalUsed = max(0, item.ImageTotalUsed-count)
	case "chat":
		item.ChatDailyUsed = max(0, item.ChatDailyUsed-count)
		item.ChatMonthlyUsed = max(0, item.ChatMonthlyUsed-count)
		item.ChatTotalUsed = max(0, item.ChatTotalUsed-count)
	}
	_ = s.repo.SaveAPIKey(ctx, item)
}

func (s *AuthService) List(ctx context.Context) ([]repository.APIKey, error) {
	items, err := s.repo.APIKeys(ctx, "user")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for i := range items {
		if rolloverQuota(&items[i], now) {
			_ = s.repo.SaveAPIKey(ctx, items[i])
		}
	}
	return items, nil
}

func (s *AuthService) ByID(ctx context.Context, id string) (repository.APIKey, error) {
	return s.repo.APIKeyByID(ctx, id)
}

func (s *AuthService) Create(ctx context.Context, name string, key string, plan []string, route []string) (repository.APIKey, error) {
	return s.CreateFull(ctx, CreateKeyInput{Name: name, Key: key, Tier: "free", Plan: plan, Route: route})
}

func (s *AuthService) CreateFull(ctx context.Context, in CreateKeyInput) (repository.APIKey, error) {
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = GenerateUserAPIKey()
	}
	if key == s.adminKey {
		return repository.APIKey{}, errors.New("这个密钥和管理员密钥冲突了，请换一个新的密钥")
	}
	exists, err := s.repo.APIKeyExists(ctx, key, "")
	if err != nil {
		return repository.APIKey{}, err
	}
	if exists {
		return repository.APIKey{}, errors.New("这个专用密钥已经存在，请换一个新的密钥")
	}
	name, err := s.availableName(ctx, strings.TrimSpace(in.Name), "")
	if err != nil {
		return repository.APIKey{}, err
	}
	plan := in.Plan
	if len(plan) == 0 {
		plan = []string{"free"}
	}
	route := in.Route
	if len(route) == 0 {
		route = []string{"web"}
	}
	groupID := strings.TrimSpace(in.GroupID)
	if groupID != "" {
		if _, err := s.repo.KeyGroupByID(ctx, groupID); err != nil {
			return repository.APIKey{}, errors.New("所选分组不存在")
		}
	}
	now := time.Now()
	item := repository.APIKey{
		ID: strings.ReplaceAll(uuid.NewString(), "-", ""), Name: name, Role: "user", Key: key,
		Tier: normalizeTier(in.Tier), Plan: strings.Join(plan, ","), Route: strings.Join(route, ","),
		GroupID: groupID, Enabled: true, CreatedAt: now.UTC(),
		ImageDailyUnlimited: true, ImageMonthlyUnlimited: true, ImageTotalUnlimited: true,
		ChatDailyUnlimited: true, ChatMonthlyUnlimited: true, ChatTotalUnlimited: true,
		QuotaDay: now.Format("2006-01-02"), QuotaMonth: now.Format("2006-01"),
	}
	applyQuotaInput(&item, in.Quota)
	if err := validateQuotaHierarchy(item); err != nil {
		return repository.APIKey{}, err
	}
	return item, s.repo.SaveAPIKey(ctx, item)
}

func (s *AuthService) Update(ctx context.Context, id string, name *string, enabled *bool, key *string, plan []string, route []string) (repository.APIKey, error) {
	return s.UpdateFull(ctx, id, UpdateKeyInput{Name: name, Enabled: enabled, Key: key, Plan: plan, Route: route})
}

func (s *AuthService) UpdateFull(ctx context.Context, id string, in UpdateKeyInput) (repository.APIKey, error) {
	kmu := s.keyQuotaLock(id)
	kmu.Lock()
	defer kmu.Unlock()
	item, err := s.repo.APIKeyByID(ctx, id)
	if err != nil {
		return repository.APIKey{}, err
	}
	if item.Role != "user" {
		return repository.APIKey{}, repository.ErrNotFound
	}
	rolloverQuota(&item, time.Now())
	if in.Name != nil {
		item.Name, err = s.availableName(ctx, strings.TrimSpace(*in.Name), id)
		if err != nil {
			return repository.APIKey{}, err
		}
	}
	if in.Key != nil {
		trimmed := strings.TrimSpace(*in.Key)
		if trimmed == "" || trimmed == s.adminKey {
			return repository.APIKey{}, errors.New("请输入与管理员密钥不同的新密钥")
		}
		exists, err := s.repo.APIKeyExists(ctx, trimmed, id)
		if err != nil {
			return repository.APIKey{}, err
		}
		if exists {
			return repository.APIKey{}, errors.New("这个专用密钥已经存在，请换一个新的密钥")
		}
		item.Key = trimmed
	}
	if in.Enabled != nil {
		item.Enabled = *in.Enabled
	}
	if in.Tier != nil {
		item.Tier = normalizeTier(*in.Tier)
	}
	if len(in.Plan) > 0 {
		item.Plan = strings.Join(in.Plan, ",")
	}
	if len(in.Route) > 0 {
		item.Route = strings.Join(in.Route, ",")
	}
	if in.GroupID != nil {
		gid := strings.TrimSpace(*in.GroupID)
		if gid != "" {
			if _, err := s.repo.KeyGroupByID(ctx, gid); err != nil {
				return repository.APIKey{}, errors.New("所选分组不存在")
			}
		}
		item.GroupID = gid
	}
	applyQuotaInput(&item, in.Quota)
	if err := validateQuotaHierarchy(item); err != nil {
		return repository.APIKey{}, err
	}
	err = s.repo.SaveAPIKey(ctx, item)
	s.clearKeys()
	return item, err
}

func (s *AuthService) Regenerate(ctx context.Context, id string, customKey string) (repository.APIKey, error) {
	nextKey := strings.TrimSpace(customKey)
	if nextKey == "" {
		nextKey = GenerateUserAPIKey()
	}
	return s.UpdateFull(ctx, id, UpdateKeyInput{Key: &nextKey})
}

func (s *AuthService) Delete(ctx context.Context, id string) error {
	item, err := s.repo.APIKeyByID(ctx, id)
	if err != nil {
		return err
	}
	if item.Role != "user" {
		return repository.ErrNotFound
	}
	err = s.repo.DeleteAPIKey(ctx, id)
	s.clearKeys()
	return err
}

func (s *AuthService) availableName(ctx context.Context, name string, excludeID string) (string, error) {
	if name != "" {
		exists, err := s.repo.APIKeyNameExists(ctx, name, "user", excludeID)
		if err != nil {
			return "", err
		}
		if exists {
			return "", errors.New("这个名称已经在使用中了，换一个更容易区分的名称吧")
		}
		return name, nil
	}
	name = "普通用户"
	for suffix := 2; ; suffix++ {
		exists, err := s.repo.APIKeyNameExists(ctx, name, "user", excludeID)
		if err != nil || !exists {
			return name, err
		}
		name = "普通用户 " + strconv.Itoa(suffix)
	}
}

func GenerateUserAPIKey() string {
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	return "sk-" + hex.EncodeToString(buf)
}

func KeyQuotaSnapshot(item repository.APIKey) QuotaSnapshot {
	mk := func(q, u int, unl bool) QuotaBucket {
		rem := -1
		if !unl {
			rem = max(0, q-u)
		}
		return QuotaBucket{Quota: q, Used: u, Unlimited: unl, Remaining: rem}
	}
	return QuotaSnapshot{
		ImageDaily:   mk(item.ImageDailyQuota, item.ImageDailyUsed, item.ImageDailyUnlimited),
		ImageMonthly: mk(item.ImageMonthlyQuota, item.ImageMonthlyUsed, item.ImageMonthlyUnlimited),
		ImageTotal:   mk(item.ImageTotalQuota, item.ImageTotalUsed, item.ImageTotalUnlimited),
		ChatDaily:    mk(item.ChatDailyQuota, item.ChatDailyUsed, item.ChatDailyUnlimited),
		ChatMonthly:  mk(item.ChatMonthlyQuota, item.ChatMonthlyUsed, item.ChatMonthlyUnlimited),
		ChatTotal:    mk(item.ChatTotalQuota, item.ChatTotalUsed, item.ChatTotalUnlimited),
	}
}

func rolloverQuota(item *repository.APIKey, now time.Time) bool {
	day := now.Format("2006-01-02")
	month := now.Format("2006-01")
	changed := false
	if item.QuotaDay != day {
		if item.QuotaDay != "" {
			item.ImageDailyUsed = 0
			item.ChatDailyUsed = 0
		}
		item.QuotaDay = day
		changed = true
	}
	if item.QuotaMonth != month {
		if item.QuotaMonth != "" {
			item.ImageMonthlyUsed = 0
			item.ChatMonthlyUsed = 0
		}
		item.QuotaMonth = month
		changed = true
	}
	return changed
}

func applyQuotaInput(item *repository.APIKey, in QuotaInput) {
	if in.ImageDailyQuota != nil {
		item.ImageDailyQuota = max(0, *in.ImageDailyQuota)
	}
	if in.ImageDailyUnlimited != nil {
		item.ImageDailyUnlimited = *in.ImageDailyUnlimited
	}
	if in.ImageMonthlyQuota != nil {
		item.ImageMonthlyQuota = max(0, *in.ImageMonthlyQuota)
	}
	if in.ImageMonthlyUnlimited != nil {
		item.ImageMonthlyUnlimited = *in.ImageMonthlyUnlimited
	}
	if in.ImageTotalQuota != nil {
		item.ImageTotalQuota = max(0, *in.ImageTotalQuota)
	}
	if in.ImageTotalUnlimited != nil {
		item.ImageTotalUnlimited = *in.ImageTotalUnlimited
	}
	if in.ChatDailyQuota != nil {
		item.ChatDailyQuota = max(0, *in.ChatDailyQuota)
	}
	if in.ChatDailyUnlimited != nil {
		item.ChatDailyUnlimited = *in.ChatDailyUnlimited
	}
	if in.ChatMonthlyQuota != nil {
		item.ChatMonthlyQuota = max(0, *in.ChatMonthlyQuota)
	}
	if in.ChatMonthlyUnlimited != nil {
		item.ChatMonthlyUnlimited = *in.ChatMonthlyUnlimited
	}
	if in.ChatTotalQuota != nil {
		item.ChatTotalQuota = max(0, *in.ChatTotalQuota)
	}
	if in.ChatTotalUnlimited != nil {
		item.ChatTotalUnlimited = *in.ChatTotalUnlimited
	}
	if in.ResetImageDailyUsed {
		item.ImageDailyUsed = 0
	}
	if in.ResetImageMonthlyUsed {
		item.ImageMonthlyUsed = 0
	}
	if in.ResetImageTotalUsed {
		item.ImageTotalUsed = 0
	}
	if in.ResetChatDailyUsed {
		item.ChatDailyUsed = 0
	}
	if in.ResetChatMonthlyUsed {
		item.ChatMonthlyUsed = 0
	}
	if in.ResetChatTotalUsed {
		item.ChatTotalUsed = 0
	}
}

func validateQuotaHierarchy(item repository.APIKey) error {
	check := func(label string, d, m, t int, du, mu, tu bool) error {
		if !du && !mu && d > m {
			return fmt.Errorf("%s日额度(%d)不能大于月额度(%d)", label, d, m)
		}
		if !mu && !tu && m > t {
			return fmt.Errorf("%s月额度(%d)不能大于总额度(%d)", label, m, t)
		}
		if !du && !tu && d > t {
			return fmt.Errorf("%s日额度(%d)不能大于总额度(%d)", label, d, t)
		}
		return nil
	}
	if err := check("画图", item.ImageDailyQuota, item.ImageMonthlyQuota, item.ImageTotalQuota, item.ImageDailyUnlimited, item.ImageMonthlyUnlimited, item.ImageTotalUnlimited); err != nil {
		return err
	}
	return check("对话", item.ChatDailyQuota, item.ChatMonthlyQuota, item.ChatTotalQuota, item.ChatDailyUnlimited, item.ChatMonthlyUnlimited, item.ChatTotalUnlimited)
}

func normalizeTier(tier string) string {
	if strings.EqualFold(strings.TrimSpace(tier), "premium") {
		return "premium"
	}
	return "free"
}

func splitNonEmpty(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func joinUniqueTrimmed(items []string) string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return strings.Join(out, ",")
}

func toKeyGroupView(g repository.KeyGroup, keyCount int64) KeyGroupView {
	models := splitNonEmpty(g.Models)
	if models == nil {
		models = []string{}
	}
	plans := splitNonEmpty(g.Plan)
	if plans == nil {
		plans = []string{}
	}
	routes := splitNonEmpty(g.Route)
	if routes == nil {
		routes = []string{}
	}
	return KeyGroupView{
		ID:          g.ID,
		Name:        g.Name,
		Description: g.Description,
		ImageMode:   NormalizeGroupImageMode(g.ImageMode),
		Models:      models,
		Plan:        plans,
		Route:       routes,
		Enabled:     g.Enabled,
		KeyCount:    keyCount,
		CreatedAt:   g.CreatedAt,
		UpdatedAt:   g.UpdatedAt,
	}
}

func (s *AuthService) GroupsMap(ctx context.Context) (map[string]repository.KeyGroup, error) {
	items, err := s.repo.KeyGroups(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[string]repository.KeyGroup, len(items))
	for _, g := range items {
		result[g.ID] = g
	}
	return result, nil
}

func (s *AuthService) ListGroups(ctx context.Context) ([]KeyGroupView, error) {
	items, err := s.repo.KeyGroups(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := s.repo.KeyCountsByGroup(ctx)
	if err != nil {
		counts = map[string]int64{}
	}
	result := make([]KeyGroupView, 0, len(items))
	for _, g := range items {
		result = append(result, toKeyGroupView(g, counts[g.ID]))
	}
	return result, nil
}

func (s *AuthService) CreateGroup(ctx context.Context, in KeyGroupInput) (KeyGroupView, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return KeyGroupView{}, errors.New("请输入分组名称")
	}
	exists, err := s.repo.KeyGroupNameExists(ctx, name, "")
	if err != nil {
		return KeyGroupView{}, err
	}
	if exists {
		return KeyGroupView{}, errors.New("该分组名称已存在")
	}
	if !IsValidGroupImageMode(in.ImageMode) {
		return KeyGroupView{}, fmt.Errorf("不支持的出图模式：%s", in.ImageMode)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := time.Now().UTC()
	group := repository.KeyGroup{
		ID:          strings.ReplaceAll(uuid.NewString(), "-", ""),
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		ImageMode:   NormalizeGroupImageMode(in.ImageMode),
		Models:      joinUniqueTrimmed(in.Models),
		Plan:        joinUniqueTrimmed(in.Plan),
		Route:       joinUniqueTrimmed(in.Route),
		Enabled:     enabled,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.repo.SaveKeyGroup(ctx, group); err != nil {
		return KeyGroupView{}, err
	}
	s.clearKeys()
	return toKeyGroupView(group, 0), nil
}

func (s *AuthService) UpdateGroup(ctx context.Context, id string, in KeyGroupInput) (KeyGroupView, error) {
	group, err := s.repo.KeyGroupByID(ctx, id)
	if err != nil {
		return KeyGroupView{}, err
	}
	toggleOnly := strings.TrimSpace(in.Name) == "" && in.ImageMode == "" && in.Description == "" && in.Models == nil && in.Plan == nil && in.Route == nil && in.Enabled != nil
	if toggleOnly {
		group.Enabled = *in.Enabled
	} else {
		if name := strings.TrimSpace(in.Name); name != "" {
			exists, err := s.repo.KeyGroupNameExists(ctx, name, id)
			if err != nil {
				return KeyGroupView{}, err
			}
			if exists {
				return KeyGroupView{}, errors.New("该分组名称已存在")
			}
			group.Name = name
		}
		if in.ImageMode != "" {
			if !IsValidGroupImageMode(in.ImageMode) {
				return KeyGroupView{}, fmt.Errorf("不支持的出图模式：%s", in.ImageMode)
			}
			group.ImageMode = NormalizeGroupImageMode(in.ImageMode)
		}
		group.Description = strings.TrimSpace(in.Description)
		if in.Models != nil {
			group.Models = joinUniqueTrimmed(in.Models)
		}
		if in.Plan != nil {
			group.Plan = joinUniqueTrimmed(in.Plan)
		}
		if in.Route != nil {
			group.Route = joinUniqueTrimmed(in.Route)
		}
		if in.Enabled != nil {
			group.Enabled = *in.Enabled
		}
	}
	group.UpdatedAt = time.Now().UTC()
	if err := s.repo.SaveKeyGroup(ctx, group); err != nil {
		return KeyGroupView{}, err
	}
	s.clearKeys()
	counts, _ := s.repo.KeyCountsByGroup(ctx)
	return toKeyGroupView(group, counts[group.ID]), nil
}

func (s *AuthService) DeleteGroup(ctx context.Context, id string) error {
	if _, err := s.repo.KeyGroupByID(ctx, id); err != nil {
		return err
	}
	if err := s.repo.DeleteKeyGroup(ctx, id); err != nil {
		return err
	}
	s.clearKeys()
	return nil
}
