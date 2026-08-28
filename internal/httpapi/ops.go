package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"intune-autopackager/internal/model"
	"intune-autopackager/internal/sources"
)

func appendJobLog(job *model.BuildJob, message string) {
	ts := time.Now().UTC().Format(time.RFC3339)
	job.Logs = append(job.Logs, fmt.Sprintf("[%s] %s", ts, message))
}

func (s *Server) handleBuildsAsync(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req model.BuildRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}

	jobID := fmt.Sprintf("job-%d", time.Now().UnixNano())
	now := time.Now().UTC()
	job := &model.BuildJob{ID: jobID, Status: model.BuildJobQueued, CreatedAt: now, Request: req}
	appendJobLog(job, "Job queued")
	appendJobLog(job, fmt.Sprintf("Request mode=%s provider=%s app=%s source_id=%d", req.Mode, req.Provider, req.AppName, req.SourceID))
	if err := s.store.UpsertBuildJob(r.Context(), *job); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	s.jobsMu.Lock()
	s.jobs[jobID] = job
	s.jobsMu.Unlock()

	go func() {
		started := time.Now().UTC()
		s.jobsMu.Lock()
		job.Status = model.BuildJobRunning
		job.StartedAt = &started
		appendJobLog(job, "Build started")
		jobSnapshot := *job
		s.jobsMu.Unlock()
		_ = s.store.UpsertBuildJob(context.Background(), jobSnapshot)

		buildCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		s.jobsMu.Lock()
		appendJobLog(job, "Engine build running (timeout 30m)")
		jobSnapshot = *job
		s.jobsMu.Unlock()
		_ = s.store.UpsertBuildJob(context.Background(), jobSnapshot)

		res, err := s.engine.Build(buildCtx, req)
		finished := time.Now().UTC()

		s.jobsMu.Lock()
		defer s.jobsMu.Unlock()
		job.FinishedAt = &finished
		if err != nil {
			job.Status = model.BuildJobFailed
			job.Error = err.Error()
			if req.SourceID > 0 {
				if cleanupErr := s.store.CleanupFailedBuildWingetResidue(context.Background(), req.SourceID); cleanupErr != nil {
					appendJobLog(job, "Cleanup warning: "+cleanupErr.Error())
				} else {
					appendJobLog(job, "Post-failure cleanup executed for source "+strconv.FormatInt(req.SourceID, 10))
				}
			}
			appendJobLog(job, "Build failed: "+err.Error())
			jobSnapshot = *job
			go func(j model.BuildJob) { _ = s.store.UpsertBuildJob(context.Background(), j) }(jobSnapshot)
			return
		}
		job.Status = model.BuildJobDone
		job.Result = &res
		if res.PackagePath != "" {
			appendJobLog(job, "Package generated: "+res.PackagePath)
		}
		if res.InstallCommand != "" {
			appendJobLog(job, "Install command: "+res.InstallCommand)
		}
		if len(res.Notes) > 0 {
			for _, note := range res.Notes {
				appendJobLog(job, "Note: "+note)
			}
		}
		appendJobLog(job, "Build completed")
		jobSnapshot = *job
		go func(j model.BuildJob) { _ = s.store.UpsertBuildJob(context.Background(), j) }(jobSnapshot)
	}()

	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleBuildJobs(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	jobs, err := s.store.ListBuildJobs(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

func (s *Server) handleBuildJobSubRoutes(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/builds/jobs/")
	tail = strings.TrimSpace(strings.Trim(tail, "/"))
	if tail == "" {
		http.NotFound(w, r)
		return
	}

	if strings.HasSuffix(tail, "/logs") {
		id := strings.TrimSuffix(tail, "/logs")
		id = strings.TrimSpace(strings.Trim(id, "/"))
		if id == "" {
			http.NotFound(w, r)
			return
		}
		job, err := s.store.GetBuildJob(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":     id,
			"status": job.Status,
			"error":  job.Error,
			"logs":   job.Logs,
			"result": job.Result,
		})
		return
	}

	if strings.HasSuffix(tail, "/download") {
		id := strings.TrimSuffix(tail, "/download")
		id = strings.TrimSpace(strings.Trim(id, "/"))
		if id == "" {
			http.NotFound(w, r)
			return
		}

		job, err := s.store.GetBuildJob(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		status := job.Status
		result := job.Result

		if status != model.BuildJobDone || result == nil || strings.TrimSpace(result.PackagePath) == "" {
			writeErr(w, http.StatusConflict, fmt.Errorf("package not available for this job"))
			return
		}

		pkgPath := filepath.Clean(strings.TrimSpace(result.PackagePath))
		info, err := os.Stat(pkgPath)
		if err != nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("package file not found"))
			return
		}
		if info.IsDir() {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid package path"))
			return
		}

		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(pkgPath)))
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, pkgPath)
		return
	}

	job, err := s.store.GetBuildJob(r.Context(), tail)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleAppPackagesRoute(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	idRaw := strings.TrimPrefix(r.URL.Path, "/app-packages/")
	idRaw = strings.TrimSpace(strings.Trim(idRaw, "/"))
	appID, err := strconv.ParseInt(idRaw, 10, 64)
	if err != nil || appID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid app id"))
		return
	}

	switch r.Method {
	case http.MethodGet:
		app, err := s.store.GetApplicationByID(r.Context(), appID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		sources, err := s.store.ListSourcesForApp(r.Context(), appID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		hashStatuses, err := s.store.ListLatestHashValidationByApp(r.Context(), appID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		versions, err := s.store.ListApplicationVersions(r.Context(), appID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}

		repoBySource := map[string]map[string]any{}
		publishedCount := 0
		for _, src := range sources {
			status := map[string]any{
				"published":    false,
				"repo_version": "",
				"identifier":   strings.TrimSpace(src.Identifier),
			}

			id := strings.TrimSpace(src.Identifier)
			if id != "" {
				item, err := s.store.GetWingetRepoItem(r.Context(), id)
				if err == nil {
					status["published"] = true
					status["repo_version"] = strings.TrimSpace(item.Version)
					publishedCount++
				}
			}

			repoBySource[strconv.FormatInt(src.ID, 10)] = status
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"application":       app,
			"sources":           sources,
			"versions":          versions,
			"hash_validations":  hashStatuses,
			"winget_repo_status": repoBySource,
			"published_packages": publishedCount,
		})
	case http.MethodDelete:
		if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		if err := s.store.MoveApplicationToTrash(r.Context(), appID); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "app moved to trash", "app_id": appID})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handlePackageSubRoutes(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/packages/")
	tail = strings.TrimSpace(strings.Trim(tail, "/"))
	if tail == "" {
		http.NotFound(w, r)
		return
	}

	if strings.HasSuffix(tail, "/publish") {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		idRaw := strings.TrimSuffix(tail, "/publish")
		idRaw = strings.TrimSpace(strings.Trim(idRaw, "/"))
		sourceID, err := strconv.ParseInt(idRaw, 10, 64)
		if err != nil || sourceID <= 0 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid package id"))
			return
		}

		src, err := s.store.GetSourceByID(r.Context(), sourceID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}

		identifier := strings.TrimSpace(src.Identifier)
		if identifier == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("identifier winget manquant pour ce package"))
			return
		}

		details, err := sources.WingetShow(r.Context(), identifier)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}

		_, mirroredSHA, mirrorErr := sources.MirrorInstaller(r.Context(), details)
		if mirrorErr != nil {
			writeErr(w, http.StatusBadGateway, mirrorErr)
			return
		}
		if strings.TrimSpace(mirroredSHA) != "" {
			details.InstallerSHA = mirroredSHA
		}

		metaBytes, _ := json.Marshal(details)
		item := model.WingetRepoItem{
			Identifier:      details.ID,
			Name:            details.Name,
			Publisher:       details.Publisher,
			Version:         details.Version,
			InstallerType:   details.InstallerType,
			InstallerURL:    details.InstallerURL,
			InstallerSHA256: strings.ToLower(details.InstallerSHA),
			Homepage:        details.Homepage,
			PublisherURL:    details.PublisherURL,
			MetadataJSON:    string(metaBytes),
		}
		if err := s.store.UpsertWingetRepoItem(r.Context(), item); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "published",
			"package_id":  sourceID,
			"identifier":  item.Identifier,
			"repo_version": item.Version,
		})
		return
	}

	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sourceID, err := strconv.ParseInt(tail, 10, 64)
	if err != nil || sourceID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid package id"))
		return
	}
	if err := s.store.DeleteSourceCascade(r.Context(), sourceID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "package deleted", "package_id": sourceID})
}

func (s *Server) handleTrash(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := s.store.ListTrash(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodDelete:
		if err := s.store.PurgeTrash(r.Context()); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "trash purged"})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleTrashSubRoutes(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/trash/")
	tail = strings.TrimSpace(strings.Trim(tail, "/"))
	if tail == "" {
		http.NotFound(w, r)
		return
	}

	if strings.HasSuffix(tail, "/restore") {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		idRaw := strings.TrimSuffix(tail, "/restore")
		idRaw = strings.TrimSpace(strings.Trim(idRaw, "/"))
		id, err := strconv.ParseInt(idRaw, 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid trash id"))
			return
		}
		if err := s.store.RestoreTrashItem(r.Context(), id); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "restored", "trash_id": id})
		return
	}

	id, err := strconv.ParseInt(tail, 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid trash id"))
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.store.DeleteTrashItem(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "trash_id": id})
}
