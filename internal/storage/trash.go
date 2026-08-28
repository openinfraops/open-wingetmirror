package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"

	"intune-autopackager/internal/model"
)

type trashedApplicationPayload struct {
	Application model.Application     `json:"application"`
	Sources     []model.PackageSource `json:"sources"`
}

func (s *SQLiteStore) ListApplicationVersions(ctx context.Context, appID int64) ([]model.ApplicationVersion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, app_id, source_id, version, channel, created_at FROM application_versions WHERE app_id = ? ORDER BY created_at DESC`, appID)
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	defer rows.Close()

	items := make([]model.ApplicationVersion, 0)
	for rows.Next() {
		var it model.ApplicationVersion
		if err := rows.Scan(&it.ID, &it.AppID, &it.SourceID, &it.Version, &it.Channel, &it.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan version: %w", err)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (s *SQLiteStore) GetApplicationByID(ctx context.Context, id int64) (model.Application, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, name, publisher, description, COALESCE(custom_icon_url, ''), created_at FROM applications WHERE id = ?`, id)
	var app model.Application
	if err := row.Scan(&app.ID, &app.Name, &app.Publisher, &app.Description, &app.CustomIconURL, &app.CreatedAt); err != nil {
		if err == sql.ErrNoRows {
			return model.Application{}, fmt.Errorf("application not found")
		}
		return model.Application{}, fmt.Errorf("query app: %w", err)
	}
	return app, nil
}

func (s *SQLiteStore) DeleteSourceCascade(ctx context.Context, sourceID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM application_versions WHERE source_id = ?`, sourceID)
	if err != nil {
		return fmt.Errorf("delete source versions: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM package_sources WHERE id = ?`, sourceID)
	if err != nil {
		return fmt.Errorf("delete source: %w", err)
	}
	return nil
}

func (s *SQLiteStore) MoveApplicationToTrash(ctx context.Context, appID int64) error {
	app, err := s.GetApplicationByID(ctx, appID)
	if err != nil {
		return err
	}
	sources, err := s.ListSourcesForApp(ctx, appID)
	if err != nil {
		return err
	}

	payloadBytes, _ := json.Marshal(trashedApplicationPayload{Application: app, Sources: sources})
	_, err = s.db.ExecContext(ctx, `INSERT INTO trash_items(item_type, item_key, payload_json) VALUES('application', ?, ?)`, strconv.FormatInt(appID, 10), string(payloadBytes))
	if err != nil {
		return fmt.Errorf("create trash item: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `DELETE FROM applications WHERE id = ?`, appID)
	if err != nil {
		return fmt.Errorf("delete application: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListTrash(ctx context.Context) ([]model.TrashItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, item_type, item_key, payload_json, created_at FROM trash_items ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list trash: %w", err)
	}
	defer rows.Close()

	items := make([]model.TrashItem, 0)
	for rows.Next() {
		var it model.TrashItem
		if err := rows.Scan(&it.ID, &it.ItemType, &it.ItemKey, &it.Payload, &it.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan trash: %w", err)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (s *SQLiteStore) RestoreTrashItem(ctx context.Context, trashID int64) error {
	row := s.db.QueryRowContext(ctx, `SELECT id, item_type, payload_json FROM trash_items WHERE id = ?`, trashID)
	var id int64
	var itemType string
	var payload string
	if err := row.Scan(&id, &itemType, &payload); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("trash item not found")
		}
		return fmt.Errorf("load trash item: %w", err)
	}

	if itemType != "application" {
		return fmt.Errorf("restore unsupported for item_type=%s", itemType)
	}

	var decoded trashedApplicationPayload
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		return fmt.Errorf("decode trash payload: %w", err)
	}

	newAppID, err := s.AddApplication(ctx, decoded.Application)
	if err != nil {
		return err
	}
	for _, src := range decoded.Sources {
		src.ID = 0
		src.AppID = newAppID
		if _, err := s.AddSource(ctx, src); err != nil {
			return fmt.Errorf("restore source: %w", err)
		}
	}

	_, err = s.db.ExecContext(ctx, `DELETE FROM trash_items WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete trash item: %w", err)
	}
	return nil
}

func (s *SQLiteStore) DeleteTrashItem(ctx context.Context, trashID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM trash_items WHERE id = ?`, trashID)
	if err != nil {
		return fmt.Errorf("delete trash item: %w", err)
	}
	return nil
}

func (s *SQLiteStore) PurgeTrash(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM trash_items`)
	if err != nil {
		return fmt.Errorf("purge trash: %w", err)
	}
	return nil
}
