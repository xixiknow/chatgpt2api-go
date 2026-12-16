package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

const maxActiveTasks = 10

var ErrTooManyTasks = errors.New("进行中的任务太多了，请等一部分完成后再提交")

type TaskService struct {
	repo    *repository.Repository
	ai      *AIService
	config  *config.Config
	auth    *AuthService
	mu      sync.Mutex
	cancels map[int64]context.CancelFunc
}

func NewTaskService(repo *repository.Repository, ai *AIService, config *config.Config) *TaskService {
	return &TaskService{repo: repo, ai: ai, config: config, cancels: map[int64]context.CancelFunc{}}
}

func (s *TaskService) SetAuth(auth *AuthService) { s.auth = auth }

func (s *TaskService) List(ctx context.Context, ownerID string, ids []int64, types []string) ([]repository.Task, []int64, error) {
	if err := s.CleanupExpired(ctx); err != nil {
		return nil, nil, err
	}
	items, err := s.repo.Tasks(ctx, ownerID, ids, types)
	if err != nil {
		return nil, nil, err
	}
	found := map[int64]bool{}
	for _, item := range items {
		found[item.ID] = true
	}
	missing := []int64{}
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id)
		}
	}
	return items, missing, nil
}

func (s *TaskService) SubmitImage(ctx context.Context, identity Identity, request ImageRequest, historyID *int64, turnID *int64, kind string) (repository.Task, error) {
	if request.Model == "" || request.Model == "auto" {
		request.Model = s.config.ImageModelName
	}
	if request.ClientTaskID != "" {
		if existing, err := s.repo.TaskByClientID(ctx, identity.ID, request.ClientTaskID); err == nil {
			return existing, nil
		}
	}
	active, err := s.repo.CountActiveTasks(ctx, identity.ID)
	if err != nil {
		return repository.Task{}, err
	}
	if active >= maxActiveTasks {
		return repository.Task{}, ErrTooManyTasks
	}
	if s.ai != nil && s.ai.filter != nil {
		if err := s.ai.filter.Check(ctx, request.Prompt); err != nil {
			return repository.Task{}, err
		}
	}
	if s.ai != nil {
		if err := s.ai.ValidateImageAccess(identity, request.Model); err != nil {
			return repository.Task{}, err
		}
	}
	count := max(1, request.Count)
	if s.auth != nil {
		if err := s.auth.ConsumeQuota(ctx, identity, "image", count); err != nil {
			return repository.Task{}, err
		}
	}
	if s.config.BaseURL != "" {
		request.BaseURL = s.config.BaseURL
	}
	taskTitle := title(request.Prompt)
	if historyID != nil {
		if history, err := s.repo.Task(ctx, identity.ID, *historyID); err == nil {
			taskTitle = history.Title
		}
	}
	now := time.Now().UTC()
	item := repository.Task{OwnerID: identity.ID, ClientTaskID: strings.TrimSpace(request.ClientTaskID), HistoryID: historyID, TurnID: turnID, Title: taskTitle, Type: kind, Status: "queued", Progress: "queued", Prompt: request.Prompt, Model: request.Model, Size: request.Size, Quality: request.Quality, OutputCount: count, BaseURL: request.BaseURL, CreatedAt: now, UpdatedAt: now}
	item, err = s.repo.SaveTask(ctx, item)
	if err != nil {
		if s.auth != nil {
			s.auth.RefundQuota(context.Background(), identity, "image", count)
		}
		return item, err
	}
	if item.HistoryID == nil {
		item.HistoryID = &item.ID
	}
	if item.TurnID == nil {
		item.TurnID = &item.ID
	}
	item, err = s.repo.SaveTask(ctx, item)
	if err == nil {
		runCtx, cancel := context.WithCancel(context.Background())
		s.mu.Lock()
		s.cancels[item.ID] = cancel
		s.mu.Unlock()
		go s.runImage(runCtx, identity, item, request)
	} else if s.auth != nil {
		s.auth.RefundQuota(context.Background(), identity, "image", count)
	}
	return item, err
}

func (s *TaskService) Cancel(ctx context.Context, identity Identity, ids []int64) (int, error) {
	canceled := 0
	now := time.Now().UTC()
	for _, id := range ids {
		item, err := s.repo.Task(ctx, identity.ID, id)
		if err != nil {
			continue
		}
		if item.Status != "queued" && item.Status != "running" {
			continue
		}
		s.mu.Lock()
		cancel := s.cancels[id]
		delete(s.cancels, id)
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		item.Status = "canceled"
		item.Error = "任务已取消"
		item.Progress = ""
		item.EndedAt = &now
		item.UpdatedAt = now
		if _, err := s.repo.SaveTask(ctx, item); err == nil {
			canceled++
			if s.auth != nil {
				s.auth.RefundQuota(context.Background(), identity, "image", max(1, item.OutputCount))
			}
		}
	}
	return canceled, nil
}

func (s *TaskService) runImage(ctx context.Context, identity Identity, task repository.Task, request ImageRequest) {
	defer func() {
		s.mu.Lock()
		delete(s.cancels, task.ID)
		s.mu.Unlock()
	}()
	now := time.Now().UTC()
	task.Status, task.Progress, task.StartedAt, task.UpdatedAt = "running", "selecting_account", &now, now
	s.repo.SaveTask(context.Background(), task)
	started := time.Now()
	callLog := s.ai.logs.NewCallLog(identity, map[string]string{"image_generation": "/api/tasks/image-generation", "image_edit": "/api/tasks/image-edit"}[task.Type], task.Model, task.Type+" ", task.Prompt, started)
	request.OwnerID = identity.ID
	request.IsEdit = task.Type == "image_edit"
	request.ResponseFormat = "url"
	request.OnProgress = func(stage string) {
		current, err := s.repo.Task(context.Background(), identity.ID, task.ID)
		if err == nil && current.Status == "running" {
			current.Progress = stage
			current.UpdatedAt = time.Now().UTC()
			s.repo.SaveTask(context.Background(), current)
		}
	}
	results, err := s.ai.Images(ctx, request, callLog)
	if current, lookupErr := s.repo.Task(context.Background(), identity.ID, task.ID); lookupErr == nil && current.Status == "canceled" {
		return
	}
	ended := time.Now().UTC()
	duration := int(time.Since(started).Milliseconds())
	task.EndedAt, task.UpdatedAt, task.DurationMS = &ended, ended, &duration
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			task.Status, task.Error, task.Progress = "canceled", "任务已取消", ""
			s.repo.SaveTask(context.Background(), task)
			return
		}
		var imageErr *ImageError
		if errors.As(err, &imageErr) {
			task.ConversationID = imageErr.ConversationID
			task.AccountEmail = imageErr.AccountEmail
		}
		task.Status, task.Error, task.Progress = "error", err.Error(), ""
		s.repo.SaveTask(context.Background(), task)
		if s.auth != nil {
			s.auth.RefundQuota(context.Background(), identity, "image", max(1, task.OutputCount))
		}
		return
	}
	output := make([]repository.TaskResult, 0, len(results))
	for index, result := range results {
		output = append(output, repository.TaskResult{TaskID: task.ID, Position: index, Type: "image", Name: "image-" + strconv.Itoa(index+1) + ".png", URL: result.URL, RevisedPrompt: result.RevisedPrompt, ContentType: "image/png"})
	}
	s.repo.ReplaceTaskResults(context.Background(), task.ID, output)
	task.InputTokens, task.OutputTokens, task.TotalTokens = imageTaskUsage(request, results)
	task.Status, task.Progress = "success", ""
	s.repo.SaveTask(context.Background(), task)
}

func (s *TaskService) CleanupExpired(ctx context.Context) error {
	return s.repo.DeleteFinishedTasksBefore(ctx, time.Now().AddDate(0, 0, -s.config.Image.RetentionDays))
}
func title(value string) string {
	runes := []rune(value)
	if len(runes) > 24 {
		return string(runes[:24])
	}
	return value
}

