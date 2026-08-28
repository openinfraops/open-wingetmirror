package storage

import (
	"context"
	"database/sql"
	"fmt"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) ListLatestHashValidationByApp(ctx context.Context, appID int64) (map[int64]model.SourceHashValidationStatus, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT
			shv.source_id,
			shv.user_id,
			shv.provided_sha256,
			shv.is_match,
			shv.message,
			shv.validated_at
		 FROM source_hash_validations shv
		 JOIN package_sources ps ON ps.id = shv.source_id
		 WHERE ps.app_id = ?
		 AND shv.id IN (
			SELECT MAX(id)
			FROM source_hash_validations
			GROUP BY source_id
		 )`,
		appID,
	)
	if err != nil {
		return nil, fmt.Errorf("list hash validations: %w", err)
	}
	defer rows.Close()

	out := make(map[int64]model.SourceHashValidationStatus)
	for rows.Next() {
		var (
			item    model.SourceHashValidationStatus
			isMatch int
			sha     sql.NullString
			msg     sql.NullString
			at      sql.NullString
		)
		if err := rows.Scan(&item.SourceID, &item.ValidatorID, &sha, &isMatch, &msg, &at); err != nil {
			return nil, fmt.Errorf("scan hash validation: %w", err)
		}
		item.Match = isMatch == 1
		item.ProvidedSHA = sha.String
		item.Message = msg.String
		item.ValidatedAt = at.String
		item.HasValidation = true
		out[item.SourceID] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SQLiteStore) RevokeSourceHashValidation(ctx context.Context, sourceID int64) (bool, error) {
	if sourceID <= 0 {
		return false, fmt.Errorf("invalid source id")
	}

	src, err := s.GetSourceByID(ctx, sourceID)
	if err != nil {
		return false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin revoke hash tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	res, err := tx.ExecContext(ctx, `DELETE FROM source_hash_validations WHERE source_id = ?`, sourceID)
	if err != nil {
		return false, fmt.Errorf("delete source hash validations: %w", err)
	}
	affected, _ := res.RowsAffected()

	identifier := src.Identifier
	if identifier != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM winget_repo_cache WHERE LOWER(identifier)=LOWER(?)`, identifier); err != nil {
			return false, fmt.Errorf("unpublish winget repo item: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit revoke hash tx: %w", err)
	}

	return affected > 0, nil
}
