package storage

import (
	"context"
	"fmt"
)

// CleanupCatalogOrphans removes historical catalog residue left from interrupted
// or failed workflows.
// Returns deleted counts for versions, sources, applications.
func (s *SQLiteStore) CleanupCatalogOrphans(ctx context.Context) (int64, int64, int64, error) {
	resVersions, err := s.db.ExecContext(
		ctx,
		`DELETE FROM application_versions
		 WHERE source_id IS NULL
		    OR NOT EXISTS (SELECT 1 FROM package_sources ps WHERE ps.id = application_versions.source_id)`,
	)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("cleanup orphan versions: %w", err)
	}
	deletedVersions, _ := resVersions.RowsAffected()

	// Remove stale logical residues: version rows tied to a source whose current
	// version no longer matches, and for which no other current source still
	// advertises that version.
	resStaleVersions, err := s.db.ExecContext(
		ctx,
		`DELETE FROM application_versions
		 WHERE source_id IS NOT NULL
		   AND EXISTS (
		     SELECT 1
		     FROM package_sources ps
		     WHERE ps.id = application_versions.source_id
		       AND TRIM(COALESCE(ps.version, '')) <> ''
		       AND TRIM(ps.version) <> TRIM(application_versions.version)
		   )
		   AND NOT EXISTS (
		     SELECT 1
		     FROM package_sources ps2
		     WHERE ps2.app_id = application_versions.app_id
		       AND TRIM(COALESCE(ps2.version, '')) = TRIM(application_versions.version)
		   )`,
	)
	if err != nil {
		return deletedVersions, 0, 0, fmt.Errorf("cleanup stale versions: %w", err)
	}
	deletedStaleVersions, _ := resStaleVersions.RowsAffected()
	deletedVersions += deletedStaleVersions

	resSources, err := s.db.ExecContext(
		ctx,
		`DELETE FROM package_sources
		 WHERE app_id IS NULL
		    OR NOT EXISTS (SELECT 1 FROM applications a WHERE a.id = package_sources.app_id)`,
	)
	if err != nil {
		return deletedVersions, 0, 0, fmt.Errorf("cleanup orphan sources: %w", err)
	}
	deletedSources, _ := resSources.RowsAffected()

	resApps, err := s.db.ExecContext(
		ctx,
		`DELETE FROM applications
		 WHERE NOT EXISTS (SELECT 1 FROM package_sources ps WHERE ps.app_id = applications.id)
		   AND NOT EXISTS (SELECT 1 FROM application_versions av WHERE av.app_id = applications.id)`,
	)
	if err != nil {
		return deletedVersions, deletedSources, 0, fmt.Errorf("cleanup orphan applications: %w", err)
	}
	deletedApps, _ := resApps.RowsAffected()

	return deletedVersions, deletedSources, deletedApps, nil
}
