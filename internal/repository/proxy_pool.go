package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

type ProxyNode struct {
	ID            string  `gorm:"primaryKey;size:64" json:"id"`
	Name          string  `gorm:"size:128;not null;default:''" json:"name"`
	URL           string  `gorm:"type:text;not null;uniqueIndex" json:"url"`
	EntryURL      string  `gorm:"type:text;not null;default:''" json:"entry_url"`
	Enabled       bool    `gorm:"not null;default:true" json:"enabled"`
	Status        string  `gorm:"size:32;not null;default:unknown" json:"status"`
	LatencyMS     int64   `gorm:"not null;default:0" json:"latency_ms"`
	FailStreak    int     `gorm:"not null;default:0" json:"fail_streak"`
	LastCheckedAt *string `gorm:"size:32" json:"last_checked_at"`
	LastError     *string `gorm:"type:text" json:"last_error"`
	CreatedAt     string  `gorm:"size:32;not null" json:"created_at"`
	UpdatedAt     string  `gorm:"size:32;not null" json:"updated_at"`
}

func (ProxyNode) TableName() string { return "proxies" }

func (r *Repository) Proxies(ctx context.Context) ([]ProxyNode, error) {
	var items []ProxyNode
	err := r.db.WithContext(ctx).Order("created_at ASC, id ASC").Find(&items).Error
	return items, err
}

func (r *Repository) ProxyByID(ctx context.Context, id string) (ProxyNode, error) {
	var item ProxyNode
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ProxyNode{}, ErrNotFound
		}
		return ProxyNode{}, err
	}
	return item, nil
}

func (r *Repository) ProxyByURL(ctx context.Context, proxyURL string) (ProxyNode, error) {
	var item ProxyNode
	if err := r.db.WithContext(ctx).Where("url = ?", proxyURL).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ProxyNode{}, ErrNotFound
		}
		return ProxyNode{}, err
	}
	return item, nil
}

func (r *Repository) SaveProxy(ctx context.Context, item ProxyNode) error {
	return r.db.WithContext(ctx).Save(&item).Error
}

func (r *Repository) UpdateProxy(ctx context.Context, id string, values map[string]any) (ProxyNode, error) {
	result := r.db.WithContext(ctx).Model(&ProxyNode{}).Where("id = ?", id).Updates(values)
	if result.Error != nil {
		return ProxyNode{}, result.Error
	}
	if result.RowsAffected == 0 {
		return ProxyNode{}, ErrNotFound
	}
	return r.ProxyByID(ctx, id)
}

func (r *Repository) DeleteProxies(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var removed int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Account{}).Where("proxy_id IN ?", ids).Update("proxy_id", "").Error; err != nil {
			return err
		}
		res := tx.Where("id IN ?", ids).Delete(&ProxyNode{})
		if res.Error != nil {
			return res.Error
		}
		removed = res.RowsAffected
		return nil
	})
	return removed, err
}

func (r *Repository) AccountCountByProxyID(ctx context.Context) (map[string]int64, error) {
	var rows []struct {
		ProxyID string
		Count   int64
	}
	if err := r.db.WithContext(ctx).Model(&Account{}).
		Select("proxy_id, count(*) AS count").
		Where("proxy_id <> ''").
		Group("proxy_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]int64, len(rows))
	for _, row := range rows {
		result[row.ProxyID] = row.Count
	}
	return result, nil
}

func (r *Repository) ReassignAccountsProxyID(ctx context.Context, fromID string, toID string) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Account{}).Where("proxy_id = ?", fromID).Update("proxy_id", toID)
	return res.RowsAffected, res.Error
}
