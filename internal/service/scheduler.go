package service

import (
	"context"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
)

type Scheduler struct {
	accounts  *AccountService
	images    *ImageService
	tasks     *TaskService
	logs      *LogService
	proxyPool *ProxyPoolService
	config    *config.Config
}

func NewScheduler(accounts *AccountService, images *ImageService, tasks *TaskService, logs *LogService, config *config.Config) *Scheduler {
	return &Scheduler{accounts: accounts, images: images, tasks: tasks, logs: logs, config: config}
}
func (s *Scheduler) SetProxyPool(pool *ProxyPoolService) { s.proxyPool = pool }
func (s *Scheduler) Run(ctx context.Context) {
	go s.refreshAccounts(ctx)
	go s.cleanupImages(ctx)
	if s.proxyPool != nil {
		go s.probeProxies(ctx)
	}
}
func (s *Scheduler) probeProxies(ctx context.Context) {
	for {
		intervalMin := 10
		if s.config != nil {
			intervalMin = s.config.ProxyPoolSnapshot().ProbeIntervalMinutes
		}
		if intervalMin <= 0 {
			intervalMin = 10
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(intervalMin) * time.Minute):
			if s.config == nil || s.config.ProxyPoolSnapshot().ProbeIntervalMinutes > 0 {
				s.proxyPool.ProbeScheduled(ctx)
			}
		}
	}
}
func (s *Scheduler) refreshAccounts(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(s.config.Account.RefreshIntervalMinute) * time.Minute)
	defer ticker.Stop()
	for {
		s.accounts.RefreshScheduled(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (s *Scheduler) cleanupImages(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		s.images.CleanupExpired(ctx)
		s.images.Cleanup(ctx, int64(s.config.Image.MinFreeMB), false)
		s.tasks.CleanupExpired(ctx)
		s.logs.CleanupExpired(ctx, time.Now().AddDate(0, 0, -s.config.Image.RetentionDays))
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
