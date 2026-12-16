package repository

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	mysqlDriver "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var ErrNotFound = errors.New("not found")

type Repository struct {
	db             *gorm.DB
	imageAcquireMu sync.Mutex
	textAcquireMu  sync.Mutex
}

func Open(databaseURL string) (*Repository, error) {
	var dialector gorm.Dialector
	isSQLite := strings.HasPrefix(databaseURL, "sqlite:///")
	switch {
	case strings.HasPrefix(databaseURL, "postgresql://"), strings.HasPrefix(databaseURL, "postgres://"):
		dialector = postgres.Open(databaseURL)
	case strings.HasPrefix(databaseURL, "mysql://"):
		dsn, err := mysqlDSN(databaseURL)
		if err != nil {
			return nil, err
		}
		dialector = mysql.Open(dsn)
	case isSQLite:
		path := strings.TrimPrefix(databaseURL, "sqlite:///")
		if path != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return nil, err
			}
		}
		// 连接级 PRAGMA 必须写进连接串，保证连接池里每个连接都生效
		dialector = sqlite.Open(path + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-65536)&_pragma=temp_store(MEMORY)")
	default:
		return nil, fmt.Errorf("不支持的数据库地址: %s", databaseURL)
	}
	gormLogger := logger.New(log.New(os.Stderr, "\r\n", log.LstdFlags), logger.Config{
		SlowThreshold:             2 * time.Second,
		LogLevel:                  logger.Error,
		IgnoreRecordNotFoundError: true,
	})
	db, err := gorm.Open(dialector, &gorm.Config{Logger: gormLogger})
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetConnMaxLifetime(time.Hour)
	sqlDB.SetConnMaxIdleTime(10 * time.Minute)
	if isSQLite {
		// SQLite 仅支持单写连接；默认单连接排队可彻底消除多连接争抢写锁触发的 SQLITE_BUSY 退避休眠
		maxOpen := envInt("DB_MAX_OPEN_CONNS", 1)
		maxIdle := envInt("DB_MAX_IDLE_CONNS", 1)
		sqlDB.SetMaxOpenConns(maxOpen)
		sqlDB.SetMaxIdleConns(min(maxIdle, maxOpen))
	} else {
		maxOpen := envInt("DB_MAX_OPEN_CONNS", 150)
		maxIdle := envInt("DB_MAX_IDLE_CONNS", 50)
		sqlDB.SetMaxOpenConns(maxOpen)
		sqlDB.SetMaxIdleConns(min(maxIdle, maxOpen))
	}
	models := []any{&Account{}, &APIKey{}, &KeyGroup{}, &Conversation{}, &File{}, &Log{}, &Task{}, &TaskResult{}, &CPA{}, &Sub{}, &CDK{}, &GalleryItem{}, &ProxyNode{}}
	if db.Dialector.Name() == "sqlite" {
		err = migrateSQLite(db, models)
	} else {
		err = db.AutoMigrate(models...)
	}
	if err != nil {
		return nil, err
	}
	_ = db.Exec("CREATE INDEX IF NOT EXISTS idx_accounts_image_sched ON accounts (status, is_codex, type, quota, image_inflight, last_used_at)").Error
	return &Repository{db: db}, nil
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return fallback
}

func migrateSQLite(db *gorm.DB, models []any) error {
	migrator := db.Migrator()
	for _, model := range models {
		if !migrator.HasTable(model) {
			if err := migrator.CreateTable(model); err != nil {
				return err
			}
			continue
		}
		statement := &gorm.Statement{DB: db}
		if err := statement.Parse(model); err != nil {
			return err
		}
		for _, field := range statement.Schema.Fields {
			if field.IgnoreMigration || field.DBName == "" || migrator.HasColumn(model, field.DBName) {
				continue
			}
			if err := migrator.AddColumn(model, field.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func mysqlDSN(databaseURL string) (string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", err
	}
	password, _ := parsed.User.Password()
	config := mysqlDriver.Config{User: parsed.User.Username(), Passwd: password, Net: "tcp", Addr: parsed.Host, DBName: strings.TrimPrefix(parsed.Path, "/"), Params: map[string]string{}, ParseTime: true, Loc: time.UTC}
	for key, values := range parsed.Query() {
		if len(values) > 0 {
			config.Params[key] = values[len(values)-1]
		}
	}
	return config.FormatDSN(), nil
}

func (r *Repository) Close() error {
	db, err := r.db.DB()
	if err != nil {
		return err
	}
	return db.Close()
}
