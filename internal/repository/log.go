package repository

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Log struct {
	ID         string         `gorm:"type:varchar(32);primaryKey"`
	Time       time.Time      `gorm:"not null;index:idx_logs_time_status,priority:1"`
	Category   string         `gorm:"size:16;not null;default:'call';index"`
	Status     string         `gorm:"size:16;not null;default:'';index:idx_logs_time_status,priority:2"`
	Model      string         `gorm:"size:255;not null;default:''"`
	KeyName    string         `gorm:"size:255;not null;default:''"`
	DurationMS float64        `gorm:"not null;default:0"`
	Summary    string         `gorm:"type:text;not null"`
	Detail     map[string]any `gorm:"not null;serializer:json"`
}

func (Log) TableName() string { return "logs" }

type LogFilter struct {
	Category  string
	Status    string
	Model     string
	KeyName   string
	Query     string
	StartDate string
	EndDate   string
}

func (r *Repository) Logs(ctx context.Context, startDate string, endDate string, page int, pageSize int) ([]Log, int64, error) {
	return r.LogsFiltered(ctx, LogFilter{StartDate: startDate, EndDate: endDate}, page, pageSize)
}

func (r *Repository) LogsFiltered(ctx context.Context, filter LogFilter, page int, pageSize int) ([]Log, int64, error) {
	db := r.db.WithContext(ctx).Model(&Log{})
	if filter.Category != "" && filter.Category != "all" {
		if filter.Category == "call" {
			db = db.Where("(category = '' OR category = 'call')")
		} else {
			db = db.Where("category = ?", filter.Category)
		}
	}
	if filter.Status != "" && filter.Status != "all" {
		db = db.Where("status = ?", filter.Status)
	}
	if filter.Model != "" {
		db = db.Where("model LIKE ?", "%"+filter.Model+"%")
	}
	if filter.KeyName != "" {
		db = db.Where("key_name LIKE ?", "%"+filter.KeyName+"%")
	}
	if filter.Query != "" {
		like := "%" + filter.Query + "%"
		db = db.Where("summary LIKE ? OR model LIKE ? OR key_name LIKE ?", like, like, like)
	}
	if filter.StartDate != "" {
		db = db.Where("time >= ?", filter.StartDate)
	}
	if filter.EndDate != "" {
		end, err := time.Parse("2006-01-02", filter.EndDate)
		if err != nil {
			return nil, 0, err
		}
		db = db.Where("time < ?", end.AddDate(0, 0, 1).Format("2006-01-02"))
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var items []Log
	if err := db.Order("time DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&items).Error; err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (r *Repository) SaveLog(ctx context.Context, item Log) error {
	category, status, model, keyName, duration := logColumns(item.Detail)
	if item.Category == "" {
		item.Category = category
	}
	item.Status, item.Model, item.KeyName, item.DurationMS = status, model, keyName, duration
	return r.db.WithContext(ctx).Save(&item).Error
}

func (r *Repository) BatchUpsertLogs(ctx context.Context, items []Log) error {
	if len(items) == 0 {
		return nil
	}
	prepared := make([]Log, len(items))
	for i, item := range items {
		category, status, model, keyName, duration := logColumns(item.Detail)
		if item.Category == "" {
			item.Category = category
		}
		item.Status, item.Model, item.KeyName, item.DurationMS = status, model, keyName, duration
		prepared[i] = item
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			UpdateAll: true,
		}).CreateInBatches(prepared, 100).Error
	})
}

func (r *Repository) UpdateLog(ctx context.Context, id string, summary string, detail map[string]any) error {
	category, status, model, keyName, duration := logColumns(detail)
	// Update through the model so Gorm applies Detail's JSON serializer.
	result := r.db.WithContext(ctx).Model(&Log{}).Where("id = ?", id).Updates(Log{Summary: summary, Detail: detail, Category: category, Status: status, Model: model, KeyName: keyName, DurationMS: duration})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// logColumns 把概览统计和筛选用的分类、状态、模型、密钥名、耗时从详情里取出来单独存列
func logColumns(detail map[string]any) (string, string, string, string, float64) {
	category, _ := detail["category"].(string)
	if category == "" {
		category = "call"
	}
	status, _ := detail["status"].(string)
	model, _ := detail["model"].(string)
	keyName, _ := detail["key_name"].(string)
	duration := 0.0
	switch value := detail["duration_ms"].(type) {
	case int64:
		duration = float64(value)
	case float64:
		duration = value
	}
	return category, status, model, keyName, duration
}

func (r *Repository) DeleteLogsBefore(ctx context.Context, cutoff time.Time) error {
	return r.db.WithContext(ctx).Where("time < ?", cutoff).Delete(&Log{}).Error
}

func (r *Repository) DeleteLogs(ctx context.Context, ids []string) (int64, error) {
	result := r.db.WithContext(ctx).Where("id IN ?", ids).Delete(&Log{})
	return result.RowsAffected, result.Error
}
