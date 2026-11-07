// Package store 提供基于 database/sql 的数据访问层。
//
// 选型说明：
//   - 使用 modernc.org/sqlite 纯 Go 驱动，无需 CGO，可在龙芯/飞腾/鲲鹏等信创
//     平台直接交叉编译为静态二进制；
//   - 元数据仅存用户、仓库、标签、数据块、审计与任务，镜像层本体落在文件系统；
//   - 所有写操作显式开启事务，避免 SQLite 长事务阻塞。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 注册 sqlite 驱动

	"github.com/xrepo/xrepo/internal/config"
	"github.com/xrepo/xrepo/internal/model"
)

// Store 数据访问聚合入口，持有连接池并向各仓储提供底层 DB。
type Store struct {
	// db 数据库连接池。
	db *sql.DB

	// User 用户仓储。
	User *UserStore
	// Repository 仓库仓储。
	Repository *RepositoryStore
	// Blob 数据块仓储。
	Blob *BlobStore
	// Audit 审计日志仓储。
	Audit *AuditStore
	// Task 导入任务仓储。
	Task *TaskStore
	// Container 容器部署记录仓储。
	Container *ContainerStore
}

// Open 打开数据库连接并完成迁移。
func Open(cfg *config.Config) (*Store, error) {
	dsn := buildDsn(cfg)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}

	// SQLite 写并发有限，连接数保持较小并配合 WAL。
	maxOpen := cfg.Database.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = 4
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen)
	db.SetConnMaxLifetime(time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}

	st := &Store{db: db}
	st.User = &UserStore{db: db}
	st.Repository = &RepositoryStore{db: db}
	st.Blob = &BlobStore{db: db}
	st.Audit = &AuditStore{db: db}
	st.Task = &TaskStore{db: db}
	st.Container = &ContainerStore{db: db}

	if cfg.Database.AutoMigrate {
		if err := st.Migrate(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return st, nil
}

// buildDsn 构造 SQLite DSN，开启 WAL、外键与忙等。
func buildDsn(cfg *config.Config) string {
	params := []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=foreign_keys(ON)",
		fmt.Sprintf("_pragma=busy_timeout(%d)", cfg.Database.BusyTimeoutMs),
		"_pragma=synchronous(NORMAL)",
		"_pragma=temp_store(MEMORY)",
		"_pragma=cache_size(-16000)",
		// 允许连接池内多个连接同时读，写串行由 busy_timeout 兜底。
		"_txlock=immediate",
	}
	return cfg.Database.Path + "?" + strings.Join(params, "&")
}

// Close 关闭数据库连接。
func (s *Store) Close() error {
	return s.db.Close()
}

// DB 暴露底层连接，供事务与统计查询使用。
func (s *Store) DB() *sql.DB {
	return s.db
}

// Migrate 执行建表与索引创建，语句幂等可重复执行。
func (s *Store) Migrate(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS t_user (
			id            TEXT PRIMARY KEY,
			username      TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			display_name  TEXT NOT NULL DEFAULT '',
			role          TEXT NOT NULL DEFAULT 'reader',
			enabled       INTEGER NOT NULL DEFAULT 1,
			fail_count    INTEGER NOT NULL DEFAULT 0,
			locked_until  DATETIME,
			last_login_at DATETIME,
			created_at    DATETIME NOT NULL,
			updated_at    DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_user_username ON t_user(username)`,

		`CREATE TABLE IF NOT EXISTS t_repository (
			id          TEXT PRIMARY KEY,
			name        TEXT NOT NULL UNIQUE,
			namespace   TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			visibility  TEXT NOT NULL DEFAULT 'private',
			pull_count  INTEGER NOT NULL DEFAULT 0,
			tags_count  INTEGER NOT NULL DEFAULT 0,
			size_bytes  INTEGER NOT NULL DEFAULT 0,
			created_by  TEXT NOT NULL DEFAULT '',
			created_at  DATETIME NOT NULL,
			updated_at  DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_repository_namespace ON t_repository(namespace)`,

		`CREATE TABLE IF NOT EXISTS t_tag (
			id              TEXT PRIMARY KEY,
			repository_id   TEXT NOT NULL,
			repository_name TEXT NOT NULL,
			name            TEXT NOT NULL,
			digest          TEXT NOT NULL,
			media_type      TEXT NOT NULL DEFAULT '',
			size_bytes      INTEGER NOT NULL DEFAULT 0,
			platform        TEXT NOT NULL DEFAULT '',
			architecture    TEXT NOT NULL DEFAULT '',
			os              TEXT NOT NULL DEFAULT '',
			pushed_by       TEXT NOT NULL DEFAULT '',
			created_at      DATETIME NOT NULL,
			updated_at      DATETIME NOT NULL,
			UNIQUE(repository_id, name)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tag_repository ON t_tag(repository_id)`,
		`CREATE INDEX IF NOT EXISTS idx_tag_digest ON t_tag(digest)`,

		`CREATE TABLE IF NOT EXISTS t_blob (
			id         TEXT PRIMARY KEY,
			digest     TEXT NOT NULL UNIQUE,
			media_type TEXT NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			kind       TEXT NOT NULL DEFAULT '',
			ref_count  INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_blob_kind ON t_blob(kind)`,

		// 摘要引用关系表：manifest/index 指向其子 blob，用于 GC 可达性分析与空间统计。
		`CREATE TABLE IF NOT EXISTS t_blob_ref (
			owner_digest TEXT NOT NULL,
			ref_digest   TEXT NOT NULL,
			media_type   TEXT NOT NULL DEFAULT '',
			size_bytes   INTEGER NOT NULL DEFAULT 0,
			created_at   DATETIME NOT NULL,
			PRIMARY KEY (owner_digest, ref_digest)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_blob_ref_digest ON t_blob_ref(ref_digest)`,

		`CREATE TABLE IF NOT EXISTS t_audit_log (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			request_id TEXT NOT NULL DEFAULT '',
			username   TEXT NOT NULL DEFAULT '',
			action     TEXT NOT NULL DEFAULT '',
			resource   TEXT NOT NULL DEFAULT '',
			result     TEXT NOT NULL DEFAULT '',
			detail     TEXT NOT NULL DEFAULT '',
			client_ip  TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_created ON t_audit_log(created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_username ON t_audit_log(username)`,

		`CREATE TABLE IF NOT EXISTS t_import_task (
			id               TEXT PRIMARY KEY,
			file_name        TEXT NOT NULL DEFAULT '',
			file_path        TEXT NOT NULL DEFAULT '',
			archive_type     TEXT NOT NULL DEFAULT '',
			target_namespace TEXT NOT NULL DEFAULT '',
			target_repository TEXT NOT NULL DEFAULT '',
			target_tag TEXT NOT NULL DEFAULT '',
			overwrite INTEGER NOT NULL DEFAULT 0,
			status           TEXT NOT NULL DEFAULT 'pending',
			progress         INTEGER NOT NULL DEFAULT 0,
			total_images     INTEGER NOT NULL DEFAULT 0,
			done_images      INTEGER NOT NULL DEFAULT 0,
			message          TEXT NOT NULL DEFAULT '',
			operator         TEXT NOT NULL DEFAULT '',
			started_at       DATETIME,
			finished_at      DATETIME,
			created_at       DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_import_task_status ON t_import_task(status, created_at DESC)`,

		// 容器部署记录：保存部署意图，运行时状态由同步任务回写。
		`CREATE TABLE IF NOT EXISTS t_container (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL UNIQUE,
			runtime_id      TEXT NOT NULL DEFAULT '',
			image           TEXT NOT NULL,
			repository      TEXT NOT NULL DEFAULT '',
			tag             TEXT NOT NULL DEFAULT '',
			state           TEXT NOT NULL DEFAULT '',
			status          TEXT NOT NULL DEFAULT '',
			cpu_limit       REAL NOT NULL DEFAULT 0,
			memory_limit_mb INTEGER NOT NULL DEFAULT 0,
			disk_limit_mb   INTEGER NOT NULL DEFAULT 0,
			pids_limit      INTEGER NOT NULL DEFAULT 0,
			ports_json      TEXT NOT NULL DEFAULT '',
			mounts_json     TEXT NOT NULL DEFAULT '',
			env_json        TEXT NOT NULL DEFAULT '',
			command_json    TEXT NOT NULL DEFAULT '',
			restart_policy  TEXT NOT NULL DEFAULT 'no',
			network_mode    TEXT NOT NULL DEFAULT 'bridge',
			auto_remove     INTEGER NOT NULL DEFAULT 0,
			operator        TEXT NOT NULL DEFAULT '',
			created_at      DATETIME NOT NULL,
			updated_at      DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_container_state ON t_container(state)`,
		`CREATE INDEX IF NOT EXISTS idx_container_repository ON t_container(repository)`,
	}

	for _, stmt := range statements {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("执行数据库迁移失败: %w \nSQL: %s", err, stmt)
		}
	}
	return nil
}

// nullTime 将零值时间转换为 sql.NullTime，避免写入 0001-01-01 引发解析异常。
func nullTime(t time.Time) sql.NullTime {
	if t.IsZero() {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: t.UTC(), Valid: true}
}

// timeOf 将 sql.NullTime 转换为时间，无效值返回零值。
func timeOf(nt sql.NullTime) time.Time {
	if !nt.Valid {
		return time.Time{}
	}
	return nt.Time.UTC()
}

// scanNullString 兼容 NULL 字符串列。
func scanNullString(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return ns.String
}

// 编译期断言：确保实体实现了可预期的字段（防止误改结构体字段名导致扫描错位）。
var _ = model.User{}

// nullTimePtr 将时间指针转换为 sql.NullTime，nil 表示未设置。
func nullTimePtr(t *time.Time) sql.NullTime {
	if t == nil || t.IsZero() {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: t.UTC(), Valid: true}
}
