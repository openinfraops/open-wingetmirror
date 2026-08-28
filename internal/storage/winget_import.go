package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) FindLatestAppIDByWingetIdentifier(ctx context.Context, identifier string) (int64, bool, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return 0, false, nil
	}

	row := s.db.QueryRowContext(
		ctx,
		`SELECT app_id
		 FROM app_winget_tracking
		 WHERE LOWER(identifier)=LOWER(?)
		 ORDER BY app_id DESC
		 LIMIT 1`,
		identifier,
	)

	var appID int64
	if err := row.Scan(&appID); err != nil {
		if err == sql.ErrNoRows {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("find app by winget identifier: %w", err)
	}
	return appID, true, nil
}

func (s *SQLiteStore) UpdateApplicationByID(ctx context.Context, app model.Application) error {
	if app.ID <= 0 {
		return fmt.Errorf("invalid app id")
	}
	name := strings.TrimSpace(app.Name)
	publisher := strings.TrimSpace(app.Publisher)
	description := strings.TrimSpace(app.Description)
	if name == "" || publisher == "" {
		return fmt.Errorf("name and publisher are required")
	}

	_, err := s.db.ExecContext(
		ctx,
		`UPDATE applications
		 SET name=?, publisher=?, description=?
		 WHERE id=?`,
		name,
		publisher,
		description,
		app.ID,
	)
	if err != nil {
		return fmt.Errorf("update application: %w", err)
	}
	return nil
}

func (s *SQLiteStore) UpsertWingetSourceForApp(ctx context.Context, src model.PackageSource) (int64, error) {
	if src.AppID <= 0 {
		return 0, fmt.Errorf("invalid app id")
	}
	identifier := strings.TrimSpace(src.Identifier)
	if identifier == "" {
		return 0, fmt.Errorf("missing identifier")
	}

	row := s.db.QueryRowContext(
		ctx,
		`SELECT id
		 FROM package_sources
		 WHERE app_id=?
		   AND provider_name='winget'
		   AND LOWER(identifier)=LOWER(?)
		 ORDER BY id DESC
		 LIMIT 1`,
		src.AppID,
		identifier,
	)

	var sourceID int64
	err := row.Scan(&sourceID)
	if err != nil && err != sql.ErrNoRows {
		return 0, fmt.Errorf("find winget source: %w", err)
	}

	if err == sql.ErrNoRows {
		return s.AddSource(ctx, src)
	}

	_, err = s.db.ExecContext(
		ctx,
		`UPDATE package_sources
		 SET type=?, provider_name=?, identifier=?, version=?, url=?, sha256=?, install_command=?, uninstall_command=?, metadata_json=?
		 WHERE id=?`,
		src.Type,
		src.ProviderName,
		identifier,
		strings.TrimSpace(src.Version),
		strings.TrimSpace(src.URL),
		strings.TrimSpace(src.SHA256),
		strings.TrimSpace(src.InstallCommand),
		strings.TrimSpace(src.UninstallCmd),
		strings.TrimSpace(src.MetadataJSON),
		sourceID,
	)
	if err != nil {
		return 0, fmt.Errorf("update winget source: %w", err)
	}

	if strings.TrimSpace(src.Version) != "" {
		_, _ = s.db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO application_versions(app_id, source_id, version, channel) VALUES(?, ?, ?, 'stable')`,
			src.AppID,
			sourceID,
			strings.TrimSpace(src.Version),
		)
	}

	return sourceID, nil
}

func (s *SQLiteStore) UpdateApplicationIdentityByID(ctx context.Context, appID int64, name, publisher string) error {
	if appID <= 0 {
		return fmt.Errorf("invalid app id")
	}
	name = strings.TrimSpace(name)
	publisher = strings.TrimSpace(publisher)
	if name == "" || publisher == "" {
		return fmt.Errorf("name and publisher are required")
	}

	_, err := s.db.ExecContext(
		ctx,
		`UPDATE applications SET name=?, publisher=? WHERE id=?`,
		name,
		publisher,
		appID,
	)
	if err != nil {
		return fmt.Errorf("update application identity: %w", err)
	}
	return nil
}

func (s *SQLiteStore) UpdateApplicationCustomIconByID(ctx context.Context, appID int64, customIconURL string) error {
	if appID <= 0 {
		return fmt.Errorf("invalid app id")
	}
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE applications SET custom_icon_url=? WHERE id=?`,
		strings.TrimSpace(customIconURL),
		appID,
	)
	if err != nil {
		return fmt.Errorf("update application custom icon: %w", err)
	}
	return nil
}

// CleanupFailedBuildWingetResidue removes recent import artifacts when a Winget build fails:
// - drops the just-imported version row for the source,
// - removes the source if it has no remaining versions/validations/publication,
// - removes the application if it became source-less.
// This prevents "ghost" entries in Apps when the package build never completed.
func (s *SQLiteStore) CleanupFailedBuildWingetResidue(ctx context.Context, sourceID int64) error {
	if sourceID <= 0 {
		return nil
	}

	src, err := s.GetSourceByID(ctx, sourceID)
	if err != nil {
		// Nothing to clean if source no longer exists.
		return nil
	}
	if src.Type != model.SourceTypeWinget {
		return nil
	}

	// Remove only very recent version residue for this source/version.
	if strings.TrimSpace(src.Version) != "" {
		_, _ = s.db.ExecContext(
			ctx,
			`DELETE FROM application_versions
			 WHERE source_id = ?
			   AND version = ?
			   AND created_at >= datetime('now','-2 hours')`,
			sourceID,
			strings.TrimSpace(src.Version),
		)
	}

	var versionCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM application_versions WHERE source_id = ?`, sourceID).Scan(&versionCount); err != nil {
		return fmt.Errorf("count source versions: %w", err)
	}

	var validationCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM source_hash_validations WHERE source_id = ?`, sourceID).Scan(&validationCount); err != nil {
		return fmt.Errorf("count source hash validations: %w", err)
	}

	var publishedCount int
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT COUNT(1)
		 FROM package_sources ps
		 JOIN winget_repo_cache rc ON LOWER(rc.identifier) = LOWER(ps.identifier)
		 WHERE ps.id = ?`,
		sourceID,
	).Scan(&publishedCount); err != nil {
		return fmt.Errorf("count source publication: %w", err)
	}

	if versionCount == 0 && validationCount == 0 && publishedCount == 0 {
		_, _ = s.db.ExecContext(
			ctx,
			`DELETE FROM package_sources
			 WHERE id = ?
			   AND created_at >= datetime('now','-2 hours')`,
			sourceID,
		)
	}

	var appSourceCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM package_sources WHERE app_id = ?`, src.AppID).Scan(&appSourceCount); err != nil {
		return fmt.Errorf("count app sources: %w", err)
	}
	if appSourceCount == 0 {
		_, _ = s.db.ExecContext(
			ctx,
			`DELETE FROM applications
			 WHERE id = ?
			   AND created_at >= datetime('now','-2 hours')`,
			src.AppID,
		)
	}

	return nil
}
