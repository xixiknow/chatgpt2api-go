package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

type APIKey struct {
	ID         string    `gorm:"type:varchar(32);primaryKey"`
	Name       string    `gorm:"type:varchar(255);not null;uniqueIndex:api_key_role_name"`
	Role       string    `gorm:"type:varchar(16);not null;uniqueIndex:api_key_role_name"`
	Key        string    `gorm:"type:varchar(255);not null;uniqueIndex"`
	Tier       string    `gorm:"type:varchar(16);not null;default:free"`
	Plan       string    `gorm:"type:varchar(32);not null;default:free"`
	Route      string    `gorm:"type:varchar(32);not null;default:web"`
	GroupID    string    `gorm:"type:varchar(32);not null;default:'';index"`
	Enabled    bool      `gorm:"not null"`
	CreatedAt  time.Time `gorm:"not null"`
	LastUsedAt *time.Time

	ImageDailyQuota       int    `gorm:"not null;default:0"`
	ImageDailyUsed        int    `gorm:"not null;default:0"`
	ImageDailyUnlimited   bool   `gorm:"not null;default:true"`
	ImageMonthlyQuota     int    `gorm:"not null;default:0"`
	ImageMonthlyUsed      int    `gorm:"not null;default:0"`
	ImageMonthlyUnlimited bool   `gorm:"not null;default:true"`
	ImageTotalQuota       int    `gorm:"not null;default:0"`
	ImageTotalUsed        int    `gorm:"not null;default:0"`
	ImageTotalUnlimited   bool   `gorm:"not null;default:true"`

	ChatDailyQuota       int    `gorm:"not null;default:0"`
	ChatDailyUsed        int    `gorm:"not null;default:0"`
	ChatDailyUnlimited   bool   `gorm:"not null;default:true"`
	ChatMonthlyQuota     int    `gorm:"not null;default:0"`
	ChatMonthlyUsed      int    `gorm:"not null;default:0"`
	ChatMonthlyUnlimited bool   `gorm:"not null;default:true"`
	ChatTotalQuota       int    `gorm:"not null;default:0"`
	ChatTotalUsed        int    `gorm:"not null;default:0"`
	ChatTotalUnlimited   bool   `gorm:"not null;default:true"`

	QuotaDay   string `gorm:"type:varchar(10);not null;default:''"`
	QuotaMonth string `gorm:"type:varchar(7);not null;default:''"`
}

func (APIKey) TableName() string { return "api_keys" }

func (r *Repository) APIKeyByValue(ctx context.Context, key string) (APIKey, error) {
	var item APIKey
	if err := r.db.WithContext(ctx).Where("key = ? AND enabled = ?", key, true).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return APIKey{}, ErrNotFound
		}
		return APIKey{}, err
	}
	return item, nil
}

func (r *Repository) TouchAPIKey(ctx context.Context, id string, usedAt time.Time) error {
	return r.db.WithContext(ctx).Model(&APIKey{}).Where("id = ?", id).Update("last_used_at", usedAt).Error
}

func (r *Repository) APIKeys(ctx context.Context, role string) ([]APIKey, error) {
	var items []APIKey
	err := r.db.WithContext(ctx).Where("role = ?", role).Order("created_at").Find(&items).Error
	return items, err
}

func (r *Repository) APIKeyByID(ctx context.Context, id string) (APIKey, error) {
	var item APIKey
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return APIKey{}, ErrNotFound
		}
		return APIKey{}, err
	}
	return item, nil
}

func (r *Repository) APIKeyExists(ctx context.Context, key string, excludeID string) (bool, error) {
	db := r.db.WithContext(ctx).Model(&APIKey{}).Where("key = ?", key)
	if excludeID != "" {
		db = db.Where("id <> ?", excludeID)
	}
	var count int64
	err := db.Count(&count).Error
	return count > 0, err
}

func (r *Repository) APIKeyNameExists(ctx context.Context, name string, role string, excludeID string) (bool, error) {
	db := r.db.WithContext(ctx).Model(&APIKey{}).Where("name = ? AND role = ?", name, role)
	if excludeID != "" {
		db = db.Where("id <> ?", excludeID)
	}
	var count int64
	err := db.Count(&count).Error
	return count > 0, err
}

func (r *Repository) SaveAPIKey(ctx context.Context, item APIKey) error {
	orig := item
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&APIKey{}).Where("id = ?", orig.ID).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			toCreate := orig
			if err := tx.Create(&toCreate).Error; err != nil {
				return err
			}
		}
		return tx.Model(&APIKey{}).Where("id = ?", orig.ID).Updates(map[string]any{
			"name": orig.Name, "role": orig.Role, "key": orig.Key, "tier": orig.Tier,
			"plan": orig.Plan, "route": orig.Route, "group_id": orig.GroupID, "enabled": orig.Enabled,
			"created_at": orig.CreatedAt, "last_used_at": orig.LastUsedAt,
			"image_daily_quota": orig.ImageDailyQuota, "image_daily_used": orig.ImageDailyUsed, "image_daily_unlimited": orig.ImageDailyUnlimited,
			"image_monthly_quota": orig.ImageMonthlyQuota, "image_monthly_used": orig.ImageMonthlyUsed, "image_monthly_unlimited": orig.ImageMonthlyUnlimited,
			"image_total_quota": orig.ImageTotalQuota, "image_total_used": orig.ImageTotalUsed, "image_total_unlimited": orig.ImageTotalUnlimited,
			"chat_daily_quota": orig.ChatDailyQuota, "chat_daily_used": orig.ChatDailyUsed, "chat_daily_unlimited": orig.ChatDailyUnlimited,
			"chat_monthly_quota": orig.ChatMonthlyQuota, "chat_monthly_used": orig.ChatMonthlyUsed, "chat_monthly_unlimited": orig.ChatMonthlyUnlimited,
			"chat_total_quota": orig.ChatTotalQuota, "chat_total_used": orig.ChatTotalUsed, "chat_total_unlimited": orig.ChatTotalUnlimited,
			"quota_day": orig.QuotaDay, "quota_month": orig.QuotaMonth,
		}).Error
	})
}

func (r *Repository) DeleteAPIKey(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&APIKey{}, "id = ?", id).Error
}
