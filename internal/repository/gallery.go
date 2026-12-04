package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

type GalleryItem struct {
	ID            string    `gorm:"type:varchar(32);primaryKey" json:"id"`
	ImagePath     string    `gorm:"type:text;not null;index" json:"image_rel"`
	PublisherID   string    `gorm:"type:varchar(64);not null;index" json:"-"`
	PublisherName string    `gorm:"type:varchar(255);not null" json:"publisher_name"`
	Prompt        string    `gorm:"type:text;not null;default:''" json:"prompt"`
	Model         string    `gorm:"type:varchar(128);not null;default:''" json:"model"`
	Size          string    `gorm:"type:varchar(32);not null;default:''" json:"size"`
	Width         *int      `json:"width"`
	Height        *int      `json:"height"`
	IsEdit        bool      `gorm:"not null;default:false" json:"is_edit"`
	Status        string    `gorm:"type:varchar(16);not null;default:visible;index" json:"status"`
	CreatedAt     time.Time `gorm:"not null;index" json:"created_at"`
}

func (GalleryItem) TableName() string { return "gallery_items" }

func (r *Repository) AllGalleryItems(ctx context.Context) ([]GalleryItem, error) {
	var items []GalleryItem
	err := r.db.WithContext(ctx).Order("created_at DESC, id DESC").Find(&items).Error
	return items, err
}

func (r *Repository) GalleryFeed(ctx context.Context, includeHidden bool, cursorTime *time.Time, cursorID string, limit int) ([]GalleryItem, error) {
	db := r.db.WithContext(ctx).Model(&GalleryItem{})
	if !includeHidden {
		db = db.Where("status = ?", "visible")
	}
	if cursorTime != nil {
		db = db.Where("(created_at < ? OR (created_at = ? AND id < ?))", *cursorTime, *cursorTime, cursorID)
	}
	var items []GalleryItem
	err := db.Order("created_at DESC, id DESC").Limit(limit).Find(&items).Error
	return items, err
}

func (r *Repository) GalleryItemByID(ctx context.Context, id string) (GalleryItem, error) {
	var item GalleryItem
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return GalleryItem{}, ErrNotFound
		}
		return GalleryItem{}, err
	}
	return item, nil
}

func (r *Repository) GalleryItemByPublisherAndPath(ctx context.Context, publisherID string, imagePath string) (GalleryItem, error) {
	var item GalleryItem
	if err := r.db.WithContext(ctx).Where("publisher_id = ? AND image_path = ?", publisherID, imagePath).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return GalleryItem{}, ErrNotFound
		}
		return GalleryItem{}, err
	}
	return item, nil
}

func (r *Repository) GalleryPublishedBatch(ctx context.Context, publisherID string, anyPublisher bool, imagePaths []string) ([]GalleryItem, error) {
	if len(imagePaths) == 0 {
		return nil, nil
	}
	db := r.db.WithContext(ctx).Where("image_path IN ?", imagePaths)
	if !anyPublisher {
		db = db.Where("publisher_id = ?", publisherID)
	}
	var items []GalleryItem
	err := db.Order("created_at DESC").Find(&items).Error
	return items, err
}

func (r *Repository) GalleryImagePaths(ctx context.Context) ([]string, error) {
	var paths []string
	err := r.db.WithContext(ctx).Model(&GalleryItem{}).Distinct().Pluck("image_path", &paths).Error
	return paths, err
}

func (r *Repository) SaveGalleryItem(ctx context.Context, item GalleryItem) error {
	return r.db.WithContext(ctx).Save(&item).Error
}

func (r *Repository) DeleteGalleryItem(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&GalleryItem{}, "id = ?", id).Error
}

func (r *Repository) DeleteGalleryByImagePath(ctx context.Context, imagePath string) error {
	return r.db.WithContext(ctx).Where("image_path = ?", imagePath).Delete(&GalleryItem{}).Error
}
