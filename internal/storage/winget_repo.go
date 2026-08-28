package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) UpsertWingetRepoItem(ctx context.Context, item model.WingetRepoItem) error {
	id := strings.TrimSpace(item.Identifier)
	if id == "" {
		return fmt.Errorf("identifier is required")
	}

	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO winget_repo_cache(
			identifier, name, publisher, version, installer_type, installer_url, installer_sha256, homepage, publisher_url, metadata_json, updated_at
		 ) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(identifier) DO UPDATE SET
			name=excluded.name,
			publisher=excluded.publisher,
			version=excluded.version,
			installer_type=excluded.installer_type,
			installer_url=excluded.installer_url,
			installer_sha256=excluded.installer_sha256,
			homepage=excluded.homepage,
			publisher_url=excluded.publisher_url,
			metadata_json=excluded.metadata_json,
			updated_at=CURRENT_TIMESTAMP`,
		id,
		strings.TrimSpace(item.Name),
		strings.TrimSpace(item.Publisher),
		strings.TrimSpace(item.Version),
		strings.TrimSpace(item.InstallerType),
		strings.TrimSpace(item.InstallerURL),
		strings.TrimSpace(item.InstallerSHA256),
		strings.TrimSpace(item.Homepage),
		strings.TrimSpace(item.PublisherURL),
		strings.TrimSpace(item.MetadataJSON),
	)
	if err != nil {
		return fmt.Errorf("upsert winget repo item: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListWingetRepoItems(ctx context.Context, query string, limit int) ([]model.WingetRepoItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	where := ""
	args := make([]any, 0, 2)
	if strings.TrimSpace(query) != "" {
		q := "%" + strings.ToLower(strings.TrimSpace(query)) + "%"
		where = "WHERE LOWER(identifier) LIKE ? OR LOWER(name) LIKE ? OR LOWER(publisher) LIKE ?"
		args = append(args, q, q, q)
	}
	args = append(args, limit)

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT identifier, name, publisher, version, installer_type, installer_url, installer_sha256, homepage, publisher_url, metadata_json, updated_at
		 FROM winget_repo_cache `+where+`
		 ORDER BY updated_at DESC, identifier ASC
		 LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("list winget repo cache: %w", err)
	}
	defer rows.Close()

	items := make([]model.WingetRepoItem, 0)
	for rows.Next() {
		var item model.WingetRepoItem
		if err := rows.Scan(
			&item.Identifier,
			&item.Name,
			&item.Publisher,
			&item.Version,
			&item.InstallerType,
			&item.InstallerURL,
			&item.InstallerSHA256,
			&item.Homepage,
			&item.PublisherURL,
			&item.MetadataJSON,
			&item.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan winget repo cache: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *SQLiteStore) GetWingetRepoItem(ctx context.Context, identifier string) (model.WingetRepoItem, error) {
	id := strings.TrimSpace(identifier)
	if id == "" {
		return model.WingetRepoItem{}, fmt.Errorf("identifier is required")
	}

	row := s.db.QueryRowContext(
		ctx,
		`SELECT identifier, name, publisher, version, installer_type, installer_url, installer_sha256, homepage, publisher_url, metadata_json, updated_at
		 FROM winget_repo_cache
		 WHERE LOWER(identifier)=LOWER(?)`,
		id,
	)

	var item model.WingetRepoItem
	if err := row.Scan(
		&item.Identifier,
		&item.Name,
		&item.Publisher,
		&item.Version,
		&item.InstallerType,
		&item.InstallerURL,
		&item.InstallerSHA256,
		&item.Homepage,
		&item.PublisherURL,
		&item.MetadataJSON,
		&item.UpdatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return model.WingetRepoItem{}, fmt.Errorf("winget repo item not found")
		}
		return model.WingetRepoItem{}, fmt.Errorf("get winget repo item: %w", err)
	}
	return item, nil
}

func (s *SQLiteStore) DeleteWingetRepoItem(ctx context.Context, identifier string) error {
	id := strings.TrimSpace(identifier)
	if id == "" {
		return fmt.Errorf("identifier is required")
	}

	result, err := s.db.ExecContext(
		ctx,
		`DELETE FROM winget_repo_cache WHERE LOWER(identifier)=LOWER(?)`,
		id,
	)
	if err != nil {
		return fmt.Errorf("delete winget repo item: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete winget repo item rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("winget repo item not found")
	}

	return nil
}

func (s *SQLiteStore) ClearWingetRepoItems(ctx context.Context) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM winget_repo_cache`)
	if err != nil {
		return 0, fmt.Errorf("clear winget repo items: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("clear winget repo items rows affected: %w", err)
	}

	return affected, nil
}
