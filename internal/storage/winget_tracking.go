package storage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) UpsertAppWingetIdentifier(ctx context.Context, appID int64, identifier string) error {
	identifier = strings.TrimSpace(identifier)
	if appID <= 0 {
		return fmt.Errorf("invalid app id")
	}

	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO app_winget_tracking(app_id, identifier, status, current_version, latest_version, last_error, checked_at, updated_at)
		 VALUES(?, ?, 'not_checked', '', '', '', NULL, CURRENT_TIMESTAMP)
		 ON CONFLICT(app_id)
		 DO UPDATE SET identifier=excluded.identifier, status='not_checked', latest_version='', last_error='', updated_at=CURRENT_TIMESTAMP`,
		appID,
		identifier,
	)
	if err != nil {
		return fmt.Errorf("upsert winget identifier: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListWingetTrackedApps(ctx context.Context) ([]model.WingetTrackedApp, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT
			wt.app_id,
			wt.identifier,
			COALESCE((
				SELECT av.version
				FROM application_versions av
				WHERE av.app_id = wt.app_id
				ORDER BY av.created_at DESC, av.id DESC
				LIMIT 1
			), '') AS current_version
		 FROM app_winget_tracking wt
		 WHERE TRIM(wt.identifier) <> ''
		 ORDER BY wt.app_id`,
	)
	if err != nil {
		return nil, fmt.Errorf("list winget tracked apps: %w", err)
	}
	defer rows.Close()

	items := make([]model.WingetTrackedApp, 0)
	for rows.Next() {
		var item model.WingetTrackedApp
		if err := rows.Scan(&item.AppID, &item.WingetID, &item.CurrentVersion); err != nil {
			return nil, fmt.Errorf("scan winget tracked app: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *SQLiteStore) MarkWingetCheckRunning(ctx context.Context, appID int64, currentVersion string) error {
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE app_winget_tracking
		 SET status='checking', current_version=?, last_error='', updated_at=CURRENT_TIMESTAMP
		 WHERE app_id=?`,
		strings.TrimSpace(currentVersion),
		appID,
	)
	if err != nil {
		return fmt.Errorf("mark winget checking: %w", err)
	}
	return nil
}

func (s *SQLiteStore) SaveWingetCheckResult(ctx context.Context, appID int64, currentVersion, latestVersion, status, errText string, checkedAt time.Time) error {
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE app_winget_tracking
		 SET status=?, current_version=?, latest_version=?, last_error=?, checked_at=?, updated_at=CURRENT_TIMESTAMP
		 WHERE app_id=?`,
		strings.TrimSpace(status),
		strings.TrimSpace(currentVersion),
		strings.TrimSpace(latestVersion),
		strings.TrimSpace(errText),
		checkedAt.UTC(),
		appID,
	)
	if err != nil {
		return fmt.Errorf("save winget check result: %w", err)
	}
	return nil
}

func (s *SQLiteStore) MarkStaleWingetChecksInterrupted(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE app_winget_tracking
		 SET status='error',
		     last_error='verification interrompue (redemarrage du service)',
		     updated_at=CURRENT_TIMESTAMP
		 WHERE status='checking'`,
	)
	if err != nil {
		return 0, fmt.Errorf("mark stale winget checks interrupted: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
