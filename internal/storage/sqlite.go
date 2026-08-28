package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"intune-autopackager/internal/model"

	_ "modernc.org/sqlite"
)

type SQLiteStore struct {
	db *sql.DB
}

func OpenSQLite(dbPath string) (*SQLiteStore, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	store := &SQLiteStore{db: db}
	if err := store.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}

	return store, nil
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) migrate(ctx context.Context) error {
	schema := `
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS applications (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	publisher TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE(name, publisher)
);

CREATE TABLE IF NOT EXISTS app_winget_tracking (
	app_id INTEGER PRIMARY KEY,
	identifier TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'not_checked',
	current_version TEXT NOT NULL DEFAULT '',
	latest_version TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	checked_at DATETIME,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY(app_id) REFERENCES applications(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS winget_repo_cache (
	identifier TEXT PRIMARY KEY,
	name TEXT NOT NULL DEFAULT '',
	publisher TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	installer_type TEXT NOT NULL DEFAULT '',
	installer_url TEXT NOT NULL DEFAULT '',
	installer_sha256 TEXT NOT NULL DEFAULT '',
	homepage TEXT NOT NULL DEFAULT '',
	publisher_url TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS package_sources (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	app_id INTEGER NOT NULL,
	type TEXT NOT NULL,
	provider_name TEXT NOT NULL,
	identifier TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL DEFAULT '',
	sha256 TEXT NOT NULL DEFAULT '',
	install_command TEXT NOT NULL DEFAULT '',
	uninstall_command TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY(app_id) REFERENCES applications(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS application_versions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	app_id INTEGER NOT NULL,
	source_id INTEGER,
	version TEXT NOT NULL,
	channel TEXT NOT NULL DEFAULT 'stable',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE(app_id, version, channel),
	FOREIGN KEY(app_id) REFERENCES applications(id) ON DELETE CASCADE,
	FOREIGN KEY(source_id) REFERENCES package_sources(id) ON DELETE SET NULL
);

CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL UNIQUE,
	email TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL DEFAULT '',
	auth_source TEXT NOT NULL DEFAULT 'local',
	external_id TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	is_active INTEGER NOT NULL DEFAULT 1,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS roles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	description TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS user_roles (
	user_id INTEGER NOT NULL,
	role_id INTEGER NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY(user_id, role_id),
	FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
	FOREIGN KEY(role_id) REFERENCES roles(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS sessions (
	token TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL,
	expires_at DATETIME NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS auth_source_configs (
	source TEXT PRIMARY KEY,
	is_enabled INTEGER NOT NULL DEFAULT 0,
	settings_json TEXT NOT NULL DEFAULT '{}',
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS app_classifications (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	description TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS application_classifications (
	app_id INTEGER NOT NULL,
	classification_id INTEGER NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY(app_id, classification_id),
	FOREIGN KEY(app_id) REFERENCES applications(id) ON DELETE CASCADE,
	FOREIGN KEY(classification_id) REFERENCES app_classifications(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS source_hash_validations (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	source_id INTEGER NOT NULL,
	user_id INTEGER NOT NULL,
	provided_sha256 TEXT NOT NULL,
	is_match INTEGER NOT NULL,
	message TEXT NOT NULL DEFAULT '',
	validated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	FOREIGN KEY(source_id) REFERENCES package_sources(id) ON DELETE CASCADE,
	FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS build_jobs (
	id TEXT PRIMARY KEY,
	status TEXT NOT NULL,
	request_json TEXT NOT NULL,
	result_json TEXT NOT NULL DEFAULT '{}',
	logs_json TEXT NOT NULL DEFAULT '[]',
	error_text TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	started_at DATETIME,
	finished_at DATETIME
);

CREATE TABLE IF NOT EXISTS trash_items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	item_type TEXT NOT NULL,
	item_key TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT OR IGNORE INTO roles(name, description) VALUES
	('admin', 'Manage users and role assignments'),
	('it_packager', 'Can create and trigger package builds'),
	('hash_validator', 'Can validate and approve source hashes');

INSERT OR IGNORE INTO auth_source_configs(source, is_enabled, settings_json) VALUES
	('local', 1, '{}'),
	('samlv2', 0, '{}');
`
	_, err := s.db.ExecContext(ctx, schema)
	if err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE applications ADD COLUMN custom_icon_url TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("add applications.custom_icon_url: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE users ADD COLUMN auth_source TEXT NOT NULL DEFAULT 'local'`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("add users.auth_source: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE users ADD COLUMN external_id TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("add users.external_id: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE users ADD COLUMN email TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("add users.email: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_users_auth_source ON users(auth_source)`); err != nil {
		return fmt.Errorf("create idx_users_auth_source: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_users_source_external_id ON users(auth_source, external_id) WHERE TRIM(external_id) <> ''`); err != nil {
		return fmt.Errorf("create idx_users_source_external_id: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE build_jobs ADD COLUMN logs_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("add build_jobs.logs_json: %w", err)
		}
	}
	return nil
}

func (s *SQLiteStore) AddApplication(ctx context.Context, app model.Application) (int64, error) {
	app.Name = strings.TrimSpace(app.Name)
	app.Publisher = strings.TrimSpace(app.Publisher)
	app.Description = strings.TrimSpace(app.Description)
	if app.Name == "" || app.Publisher == "" {
		return 0, fmt.Errorf("add application: name and publisher are required")
	}

	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO applications(name, publisher, description, custom_icon_url) VALUES(?, ?, ?, ?)
		 ON CONFLICT(name, publisher)
		 DO UPDATE SET description=excluded.description`,
		app.Name,
		app.Publisher,
		app.Description,
		strings.TrimSpace(app.CustomIconURL),
	)
	if err != nil {
		return 0, fmt.Errorf("add application: %w", err)
	}
	_ = result

	existing, err := s.FindApplicationByNamePublisher(ctx, app.Name, app.Publisher)
	if err != nil {
		return 0, err
	}
	return existing.ID, nil
}

func (s *SQLiteStore) FindApplicationByNamePublisher(ctx context.Context, name, publisher string) (model.Application, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, name, publisher, description, COALESCE(custom_icon_url, ''), created_at
		 FROM applications
		 WHERE name = ? AND publisher = ?`,
		name,
		publisher,
	)

	var app model.Application
	if err := row.Scan(&app.ID, &app.Name, &app.Publisher, &app.Description, &app.CustomIconURL, &app.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.Application{}, fmt.Errorf("application not found")
		}
		return model.Application{}, fmt.Errorf("query application: %w", err)
	}
	return app, nil
}

func (s *SQLiteStore) ListApplications(ctx context.Context) ([]model.Application, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, publisher, description, COALESCE(custom_icon_url, ''), created_at FROM applications ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list applications: %w", err)
	}
	defer rows.Close()

	apps := make([]model.Application, 0)
	for rows.Next() {
		var app model.Application
		if err := rows.Scan(&app.ID, &app.Name, &app.Publisher, &app.Description, &app.CustomIconURL, &app.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan application: %w", err)
		}
		apps = append(apps, app)
	}
	return apps, rows.Err()
}

func (s *SQLiteStore) AddSource(ctx context.Context, src model.PackageSource) (int64, error) {
	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO package_sources(app_id, type, provider_name, identifier, version, url, sha256, install_command, uninstall_command, metadata_json)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		src.AppID,
		src.Type,
		src.ProviderName,
		src.Identifier,
		src.Version,
		src.URL,
		src.SHA256,
		src.InstallCommand,
		src.UninstallCmd,
		src.MetadataJSON,
	)
	if err != nil {
		return 0, fmt.Errorf("add source: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("source id: %w", err)
	}
	if src.Version != "" {
		_, _ = s.db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO application_versions(app_id, source_id, version, channel) VALUES(?, ?, ?, 'stable')`,
			src.AppID,
			id,
			src.Version,
		)
	}
	return id, nil
}

func (s *SQLiteStore) GetSourceByID(ctx context.Context, id int64) (model.PackageSource, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, app_id, type, provider_name, identifier, version, url, sha256, install_command, uninstall_command, metadata_json, created_at
		 FROM package_sources
		 WHERE id = ?`,
		id,
	)

	var src model.PackageSource
	if err := row.Scan(
		&src.ID,
		&src.AppID,
		&src.Type,
		&src.ProviderName,
		&src.Identifier,
		&src.Version,
		&src.URL,
		&src.SHA256,
		&src.InstallCommand,
		&src.UninstallCmd,
		&src.MetadataJSON,
		&src.CreatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.PackageSource{}, fmt.Errorf("source not found")
		}
		return model.PackageSource{}, fmt.Errorf("query source: %w", err)
	}
	return src, nil
}

func (s *SQLiteStore) ListSourcesForApp(ctx context.Context, appID int64) ([]model.PackageSource, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, app_id, type, provider_name, identifier, version, url, sha256, install_command, uninstall_command, metadata_json, created_at
		 FROM package_sources
		 WHERE app_id = ?
		 ORDER BY created_at DESC`,
		appID,
	)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	defer rows.Close()

	sources := make([]model.PackageSource, 0)
	for rows.Next() {
		var src model.PackageSource
		if err := rows.Scan(
			&src.ID,
			&src.AppID,
			&src.Type,
			&src.ProviderName,
			&src.Identifier,
			&src.Version,
			&src.URL,
			&src.SHA256,
			&src.InstallCommand,
			&src.UninstallCmd,
			&src.MetadataJSON,
			&src.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan source: %w", err)
		}
		sources = append(sources, src)
	}
	return sources, rows.Err()
}

func (s *SQLiteStore) FindBestSource(ctx context.Context, appName, publisher, preferredProvider string) (model.PackageSource, error) {
	app, err := s.FindApplicationByNamePublisher(ctx, appName, publisher)
	if err != nil {
		return model.PackageSource{}, err
	}

	if preferredProvider != "" {
		row := s.db.QueryRowContext(
			ctx,
			`SELECT id, app_id, type, provider_name, identifier, version, url, sha256, install_command, uninstall_command, metadata_json, created_at
			 FROM package_sources
			 WHERE app_id = ? AND lower(provider_name) = lower(?)
			 ORDER BY created_at DESC
			 LIMIT 1`,
			app.ID,
			preferredProvider,
		)
		var src model.PackageSource
		if err := row.Scan(
			&src.ID,
			&src.AppID,
			&src.Type,
			&src.ProviderName,
			&src.Identifier,
			&src.Version,
			&src.URL,
			&src.SHA256,
			&src.InstallCommand,
			&src.UninstallCmd,
			&src.MetadataJSON,
			&src.CreatedAt,
		); err == nil {
			return src, nil
		}
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, app_id, type, provider_name, identifier, version, url, sha256, install_command, uninstall_command, metadata_json, created_at
		 FROM package_sources
		 WHERE app_id = ?
		 ORDER BY
			CASE type
				WHEN 'vendor' THEN 1
				WHEN 'winget' THEN 2
				WHEN 'remote' THEN 3
				WHEN 'local' THEN 4
				WHEN 'store' THEN 5
				ELSE 99
			END,
			created_at DESC`,
		app.ID,
	)
	if err != nil {
		return model.PackageSource{}, fmt.Errorf("find source: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var src model.PackageSource
		if err := rows.Scan(
			&src.ID,
			&src.AppID,
			&src.Type,
			&src.ProviderName,
			&src.Identifier,
			&src.Version,
			&src.URL,
			&src.SHA256,
			&src.InstallCommand,
			&src.UninstallCmd,
			&src.MetadataJSON,
			&src.CreatedAt,
		); err != nil {
			return model.PackageSource{}, fmt.Errorf("scan source: %w", err)
		}
		return src, nil
	}

	return model.PackageSource{}, fmt.Errorf("no source found for %s/%s", appName, publisher)
}
