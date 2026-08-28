package storage

import (
	"context"
	"fmt"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) AddClassification(ctx context.Context, name, description string) (int64, error) {
	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO app_classifications(name, description) VALUES(?, ?)
		 ON CONFLICT(name) DO UPDATE SET description = excluded.description`,
		name,
		description,
	)
	if err != nil {
		return 0, fmt.Errorf("add classification: %w", err)
	}
	id, err := result.LastInsertId()
	if err == nil && id > 0 {
		return id, nil
	}

	var existingID int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM app_classifications WHERE name = ?`, name).Scan(&existingID); err != nil {
		return 0, fmt.Errorf("query classification: %w", err)
	}
	return existingID, nil
}

func (s *SQLiteStore) ListClassifications(ctx context.Context) ([]model.ApplicationClassification, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, description, created_at FROM app_classifications ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list classifications: %w", err)
	}
	defer rows.Close()

	items := make([]model.ApplicationClassification, 0)
	for rows.Next() {
		var c model.ApplicationClassification
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan classification: %w", err)
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

func (s *SQLiteStore) AssignClassificationToApp(ctx context.Context, appID, classificationID int64) error {
	_, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO application_classifications(app_id, classification_id) VALUES(?, ?)`,
		appID,
		classificationID,
	)
	if err != nil {
		return fmt.Errorf("assign classification: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListClassificationsForApp(ctx context.Context, appID int64) ([]model.ApplicationClassification, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT c.id, c.name, c.description, c.created_at
		 FROM application_classifications ac
		 JOIN app_classifications c ON c.id = ac.classification_id
		 WHERE ac.app_id = ?
		 ORDER BY c.name`,
		appID,
	)
	if err != nil {
		return nil, fmt.Errorf("list app classifications: %w", err)
	}
	defer rows.Close()

	items := make([]model.ApplicationClassification, 0)
	for rows.Next() {
		var c model.ApplicationClassification
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan app classification: %w", err)
		}
		items = append(items, c)
	}
	return items, rows.Err()
}
