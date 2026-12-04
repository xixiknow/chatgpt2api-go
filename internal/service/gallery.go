package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

type GalleryService struct {
	repo   *repository.Repository
	images *ImageService
	filter *ContentFilter
	config *config.Config
}

func NewGalleryService(repo *repository.Repository, images *ImageService, filter *ContentFilter, cfg *config.Config) *GalleryService {
	return &GalleryService{repo: repo, images: images, filter: filter, config: cfg}
}

func (s *GalleryService) Feed(ctx context.Context, identity Identity, baseURL string, includeHidden bool, cursor string, limit int) (map[string]any, error) {
	if identity.Role != "admin" {
		includeHidden = false
	}
	limit = min(max(limit, 1), 100)
	var cursorTime *time.Time
	cursorID := ""
	if cursor != "" {
		if tsStr, id, ok := strings.Cut(cursor, "|"); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, tsStr); err == nil {
				cursorTime = &parsed
				cursorID = id
			}
		}
	}
	rows, err := s.repo.GalleryFeed(ctx, includeHidden, cursorTime, cursorID, limit+1)
	if err != nil {
		return nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, s.toView(row, identity, baseURL))
	}
	nextCursor := ""
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		nextCursor = last.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID
	}
	return map[string]any{"items": items, "next_cursor": nextCursor, "has_more": hasMore}, nil
}

func (s *GalleryService) Get(ctx context.Context, identity Identity, id string, baseURL string) (map[string]any, error) {
	row, err := s.repo.GalleryItemByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.Status != "visible" && identity.Role != "admin" {
		return nil, repository.ErrNotFound
	}
	return s.toView(row, identity, baseURL), nil
}

func (s *GalleryService) Publish(ctx context.Context, identity Identity, imageRel string, promptOverride string, baseURL string) (map[string]any, error) {
	imageRel = strings.TrimPrefix(strings.TrimSpace(imageRel), "/")
	if imageRel == "" {
		return nil, errors.New("请指定要发布的图片路径")
	}
	meta, err := s.images.FileMeta(ctx, imageRel)
	if err != nil {
		return nil, errors.New("图片不存在")
	}
	if identity.Role != "admin" && meta.OwnerID != identity.ID {
		return nil, errors.New("只能发布自己生成的作品")
	}
	if existing, err := s.repo.GalleryItemByPublisherAndPath(ctx, identity.ID, imageRel); err == nil {
		return s.toView(existing, identity, baseURL), nil
	}
	prompt := strings.TrimSpace(promptOverride)
	if prompt == "" {
		prompt = strings.TrimSpace(meta.Prompt)
	}
	// 图生图作品不公开相对编辑提示词
	if meta.IsEdit {
		prompt = ""
	}
	if prompt != "" && s.filter != nil {
		if err := s.filter.Check(ctx, prompt); err != nil {
			return nil, err
		}
	}
	size := ""
	if meta.Width != nil && meta.Height != nil {
		size = fmt.Sprintf("%dx%d", *meta.Width, *meta.Height)
	}
	item := repository.GalleryItem{
		ID:            strings.ReplaceAll(uuid.NewString(), "-", ""),
		ImagePath:     imageRel,
		PublisherID:   identity.ID,
		PublisherName: identity.Name,
		Prompt:        prompt,
		Model:         meta.Model,
		Size:          size,
		Width:         meta.Width,
		Height:        meta.Height,
		IsEdit:        meta.IsEdit,
		Status:        "visible",
		CreatedAt:     time.Now().UTC(),
	}
	if err := s.repo.SaveGalleryItem(ctx, item); err != nil {
		return nil, err
	}
	return s.toView(item, identity, baseURL), nil
}

func (s *GalleryService) Delete(ctx context.Context, identity Identity, id string) error {
	row, err := s.repo.GalleryItemByID(ctx, id)
	if err != nil {
		return err
	}
	if identity.Role != "admin" && row.PublisherID != identity.ID {
		return errors.New("无权撤回他人发布的作品")
	}
	return s.repo.DeleteGalleryItem(ctx, id)
}

func (s *GalleryService) SetStatus(ctx context.Context, id string, status string) error {
	row, err := s.repo.GalleryItemByID(ctx, id)
	if err != nil {
		return err
	}
	row.Status = status
	return s.repo.SaveGalleryItem(ctx, row)
}

func (s *GalleryService) PublishedBatch(ctx context.Context, identity Identity, rels []string) (map[string]any, error) {
	rows, err := s.repo.GalleryPublishedBatch(ctx, identity.ID, identity.Role == "admin", rels)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	for _, row := range rows {
		if _, exists := result[row.ImagePath]; !exists {
			result[row.ImagePath] = map[string]any{
				"id":             row.ID,
				"status":         row.Status,
				"publisher_name": row.PublisherName,
				"is_mine":        row.PublisherID == identity.ID,
			}
		}
	}
	return result, nil
}

func (s *GalleryService) DeleteByImagePath(ctx context.Context, rel string) {
	_ = s.repo.DeleteGalleryByImagePath(ctx, rel)
}

func (s *GalleryService) AllImagePaths(ctx context.Context) ([]string, error) {
	return s.repo.GalleryImagePaths(ctx)
}

func (s *GalleryService) toView(row repository.GalleryItem, identity Identity, baseURL string) map[string]any {
	apiBase := s.config.BaseURL
	if apiBase == "" {
		apiBase = baseURL
	}
	imageURL := strings.TrimSuffix(apiBase, "/") + "/images/" + row.ImagePath
	if public := s.config.Image.Storage.PublicBaseURL; public != "" {
		imageURL = strings.TrimSuffix(public, "/") + "/" + row.ImagePath
	}
	return map[string]any{
		"id":             row.ID,
		"image_rel":      row.ImagePath,
		"url":            imageURL,
		"thumbnail_url":  strings.TrimSuffix(apiBase, "/") + "/image-thumbnails/" + row.ImagePath,
		"publisher_name": row.PublisherName,
		"is_mine":        row.PublisherID == identity.ID,
		"prompt":         row.Prompt,
		"model":          row.Model,
		"size":           row.Size,
		"width":          row.Width,
		"height":         row.Height,
		"is_edit":        row.IsEdit,
		"status":         row.Status,
		"created_at":     row.CreatedAt,
	}
}
