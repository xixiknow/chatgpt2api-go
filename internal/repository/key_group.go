package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

type KeyGroup struct {
	ID          string    `gorm:"type:varchar(32);primaryKey"`
	Name        string    `gorm:"type:varchar(255);not null;uniqueIndex"`
	Description string    `gorm:"type:text;not null;default:''"`
	ImageMode   string    `gorm:"type:varchar(32);not null;default:native"` // native | upscale_auto | upscale_2k | upscale_4k
	Models      string    `gorm:"type:text;not null;default:''"`           // 逗号分隔的允许模型 ID；空表示继承全局开放列表
	Plan        string    `gorm:"type:varchar(64);not null;default:''"`    // 可选覆盖套餐（空则沿用密钥自身）
	Route       string    `gorm:"type:varchar(32);not null;default:''"`    // 可选覆盖线路（空则沿用密钥自身）
	Enabled     bool      `gorm:"not null;default:true"`
	CreatedAt   time.Time `gorm:"not null"`
	UpdatedAt   time.Time `gorm:"not null"`
}

func (KeyGroup) TableName() string { return "key_groups" }

func (r *Repository) KeyGroups(ctx context.Context) ([]KeyGroup, error) {
	var items []KeyGroup
	err := r.db.WithContext(ctx).Order("created_at ASC, id ASC").Find(&items).Error
	return items, err
}

func (r *Repository) KeyGroupByID(ctx context.Context, id string) (KeyGroup, error) {
	var item KeyGroup
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return KeyGroup{}, ErrNotFound
		}
		return KeyGroup{}, err
	}
	return item, nil
}

func (r *Repository) KeyGroupNameExists(ctx context.Context, name string, excludeID string) (bool, error) {
	db := r.db.WithContext(ctx).Model(&KeyGroup{}).Where("name = ?", name)
	if excludeID != "" {
		db = db.Where("id <> ?", excludeID)
	}
	var count int64
	err := db.Count(&count).Error
	return count > 0, err
}

func (r *Repository) SaveKeyGroup(ctx context.Context, item KeyGroup) error {
	orig := item
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&KeyGroup{}).Where("id = ?", orig.ID).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			toCreate := orig
			if err := tx.Create(&toCreate).Error; err != nil {
				return err
			}
		}
		return tx.Model(&KeyGroup{}).Where("id = ?", orig.ID).Updates(map[string]any{
			"name":        orig.Name,
			"description": orig.Description,
			"image_mode":  orig.ImageMode,
			"models":      orig.Models,
			"plan":        orig.Plan,
			"route":       orig.Route,
			"enabled":     orig.Enabled,
			"created_at":  orig.CreatedAt,
			"updated_at":  orig.UpdatedAt,
		}).Error
	})
}

func (r *Repository) DeleteKeyGroup(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&APIKey{}).Where("group_id = ?", id).Update("group_id", "").Error; err != nil {
			return err
		}
		return tx.Delete(&KeyGroup{}, "id = ?", id).Error
	})
}

func (r *Repository) KeyCountsByGroup(ctx context.Context) (map[string]int64, error) {
	var rows []struct {
		GroupID string
		Count   int64
	}
	if err := r.db.WithContext(ctx).Model(&APIKey{}).
		Select("group_id, count(*) AS count").
		Where("group_id <> ''").
		Group("group_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]int64, len(rows))
	for _, row := range rows {
		result[row.GroupID] = row.Count
	}
	return result, nil
}
