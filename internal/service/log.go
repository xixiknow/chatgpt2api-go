package service

import (
	"context"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

type LogService struct {
	repo      *repository.Repository
	mu        sync.Mutex
	pending   map[string]repository.Log
	flushCh   chan struct{}
	stopCh    chan struct{}
	doneCh    chan struct{}
	closeOnce sync.Once
}

type CallLog struct {
	service  *LogService
	identity Identity
	id       string
	summary  string
	started  time.Time
	detail   map[string]any
	events   []map[string]any
	finished bool
	mu       sync.Mutex
}

func NewLogService(repo *repository.Repository) *LogService {
	s := &LogService{
		repo:    repo,
		pending: map[string]repository.Log{},
		flushCh: make(chan struct{}, 1),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	go s.flushLoop()
	return s
}

func (s *LogService) flushLoop() {
	defer close(s.doneCh)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.Flush()
		case <-s.flushCh:
			s.Flush()
		case <-s.stopCh:
			s.Flush()
			return
		}
	}
}

func (s *LogService) enqueue(item repository.Log) {
	if s == nil || s.repo == nil || item.ID == "" {
		return
	}
	s.mu.Lock()
	s.pending[item.ID] = item
	shouldTrigger := len(s.pending) >= 100
	s.mu.Unlock()
	if shouldTrigger {
		select {
		case s.flushCh <- struct{}{}:
		default:
		}
	}
}

func (s *LogService) Flush() {
	if s == nil || s.repo == nil {
		return
	}
	s.mu.Lock()
	if len(s.pending) == 0 {
		s.mu.Unlock()
		return
	}
	batch := make([]repository.Log, 0, len(s.pending))
	for _, item := range s.pending {
		batch = append(batch, item)
	}
	s.pending = make(map[string]repository.Log, 64)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.repo.BatchUpsertLogs(ctx, batch)
}

func (s *LogService) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		close(s.stopCh)
		<-s.doneCh
	})
}

func (s *LogService) List(ctx context.Context, startDate string, endDate string, page int, pageSize int) ([]repository.Log, int64, error) {
	s.Flush()
	return s.repo.Logs(ctx, startDate, endDate, page, pageSize)
}

func (s *LogService) ListFiltered(ctx context.Context, filter repository.LogFilter, page int, pageSize int) ([]repository.Log, int64, error) {
	s.Flush()
	return s.repo.LogsFiltered(ctx, filter, page, pageSize)
}

func (s *LogService) AccountEvent(summary string, status string, detail map[string]any) {
	if s == nil {
		return
	}
	copied := make(map[string]any, len(detail)+3)
	for k, v := range detail {
		copied[k] = v
	}
	copied["category"] = "account"
	if status == "" {
		status = "success"
	}
	copied["status"] = status
	copied["stage"] = summary
	s.enqueue(repository.Log{ID: uuid.NewString()[:32], Time: time.Now(), Summary: summary, Detail: copied})
}

func (s *LogService) Create(ctx context.Context, summary string, detail map[string]any) (repository.Log, error) {
	item := repository.Log{ID: uuid.NewString()[:32], Time: time.Now(), Summary: summary, Detail: detail}
	return item, s.repo.SaveLog(ctx, item)
}

func (s *LogService) NewCallLog(identity Identity, endpoint string, model string, summary string, requestText string, started time.Time) *CallLog {
	if started.IsZero() {
		started = time.Now()
	}
	stamp := started.Format("2006-01-02 15:04:05")
	events := []map[string]any{{"time": stamp, "elapsed_ms": int64(0), "message": "调用已接收"}}
	detail := map[string]any{"key_id": identity.ID, "key_name": identity.Name, "role": identity.Role, "endpoint": endpoint, "model": model, "started_at": stamp, "updated_at": stamp, "duration_ms": int64(0), "status": "running", "stage": "调用已接收", "events": events}
	if requestText != "" {
		value := []rune(requestText)
		if len(value) > 1000 {
			requestText = string(value[:999]) + "…"
		}
		detail["request_text"] = requestText
	}
	call := &CallLog{
		service:  s,
		identity: identity,
		id:       uuid.NewString()[:32],
		summary:  summary,
		started:  started,
		detail:   detail,
		events:   events,
	}
	call.persistLocked(summary + "调用已接收")
	return call
}

func (l *CallLog) Add(message string, detail map[string]any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	now := time.Now()
	event := map[string]any{"time": now.Format("2006-01-02 15:04:05"), "elapsed_ms": time.Since(l.started).Milliseconds(), "message": message}
	if len(detail) > 0 {
		event["detail"] = detail
	}
	l.events = append(l.events, event)
	l.detail["updated_at"], l.detail["duration_ms"], l.detail["stage"], l.detail["events"] = event["time"], event["elapsed_ms"], message, l.events
	l.persistLocked(l.summary + message)
}

func (l *CallLog) Update(detail map[string]any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	for key, value := range detail {
		l.detail[key] = value
	}
	l.detail["updated_at"], l.detail["duration_ms"] = time.Now().Format("2006-01-02 15:04:05"), time.Since(l.started).Milliseconds()
}

func (l *CallLog) Save(suffix string, status string, detail map[string]any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	l.finished = true
	for key, value := range detail {
		l.detail[key] = value
	}
	now := time.Now()
	event := map[string]any{"time": now.Format("2006-01-02 15:04:05"), "elapsed_ms": time.Since(l.started).Milliseconds(), "message": suffix}
	l.events = append(l.events, event)
	l.detail["ended_at"], l.detail["updated_at"], l.detail["duration_ms"], l.detail["status"], l.detail["stage"], l.detail["events"] = event["time"], event["time"], event["elapsed_ms"], status, suffix, l.events
	l.persistLocked(l.summary + suffix)
}

func (l *CallLog) persistLocked(summary string) {
	if l.service == nil || l.id == "" {
		return
	}
	l.service.enqueue(repository.Log{
		ID:      l.id,
		Time:    l.started,
		Summary: summary,
		Detail:  cloneLogDetail(l.detail, l.events),
	})
}

func cloneLogDetail(detail map[string]any, events []map[string]any) map[string]any {
	copied := make(map[string]any, len(detail))
	for k, v := range detail {
		if k == "events" {
			continue
		}
		copied[k] = v
	}
	if len(events) > 0 {
		copiedEvents := make([]map[string]any, len(events))
		copy(copiedEvents, events)
		copied["events"] = copiedEvents
	}
	return copied
}

func (s *LogService) Delete(ctx context.Context, ids []string) (int64, error) {
	s.Flush()
	return s.repo.DeleteLogs(ctx, ids)
}

func (s *LogService) CleanupExpired(ctx context.Context, cutoff time.Time) error {
	return s.repo.DeleteLogsBefore(ctx, cutoff)
}
