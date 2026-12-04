package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

type CDK struct {
	ID           string           `gorm:"type:varchar(32);primaryKey" json:"id"`
	Code         string           `gorm:"type:varchar(64);not null;uniqueIndex" json:"code"`
	UsageType    string           `gorm:"type:varchar(16);not null;default:single" json:"usage_type"`
	MaxUses      int              `gorm:"not null;default:1" json:"max_uses"`
	CurrentUses  int              `gorm:"not null;default:0" json:"current_uses"`
	ExpiresAt    *time.Time       `json:"expires_at"`
	Tier         string           `gorm:"type:varchar(16);not null;default:free" json:"account_tier"`
	Plan         string           `gorm:"type:varchar(32);not null;default:free" json:"plan"`
	Route        string           `gorm:"type:varchar(32);not null;default:web" json:"route"`
	QuotaConfig  map[string]any   `gorm:"not null;serializer:json" json:"quota_config"`
	UsedByName   string           `gorm:"type:varchar(255);not null;default:''" json:"used_by_name"`
	UsedByKeyID  string           `gorm:"type:varchar(32);not null;default:''" json:"used_by_key_id"`
	UsedAt       *time.Time       `json:"used_at"`
	UsageRecords []map[string]any `gorm:"not null;serializer:json" json:"usage_records"`
	CreatedAt    time.Time        `gorm:"not null;index" json:"created_at"`
}

func (CDK) TableName() string { return "cdks" }

func (r *Repository) AllCDKs(ctx context.Context) ([]CDK, error) {
	var items []CDK
	err := r.db.WithContext(ctx).Order("created_at DESC").Find(&items).Error
	return items, err
}

func (r *Repository) CDKByID(ctx context.Context, id string) (CDK, error) {
	var item CDK
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return CDK{}, ErrNotFound
		}
		return CDK{}, err
	}
	return item, nil
}

func (r *Repository) CDKByCode(ctx context.Context, code string) (CDK, error) {
	var item CDK
	if err := r.db.WithContext(ctx).Where("code = ?", code).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return CDK{}, ErrNotFound
		}
		return CDK{}, err
	}
	return item, nil
}

func (r *Repository) SaveCDK(ctx context.Context, item CDK) error {
	if item.QuotaConfig == nil {
		item.QuotaConfig = map[string]any{}
	}
	if item.UsageRecords == nil {
		item.UsageRecords = []map[string]any{}
	}
	return r.db.WithContext(ctx).Save(&item).Error
}

func (r *Repository) SaveCDKs(ctx context.Context, items []CDK) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range items {
			if item.QuotaConfig == nil {
				item.QuotaConfig = map[string]any{}
			}
			if item.UsageRecords == nil {
				item.UsageRecords = []map[string]any{}
			}
			if err := tx.Create(&item).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) DeleteCDK(ctx context.Context, id string) error {
	result := r.db.WithContext(ctx).Delete(&CDK{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
