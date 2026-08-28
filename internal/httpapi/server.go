package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"intune-autopackager/internal/model"
	"intune-autopackager/internal/packager"
	"intune-autopackager/internal/sources"
	"intune-autopackager/internal/storage"
)

const (
	defaultBootstrapUser     = "admin"
	defaultBootstrapPassword = "Admin!2026"
)

type Server struct {
	store              *storage.SQLiteStore
	engine             *packager.Engine
	addr               string
	jobsMu             sync.Mutex
	jobs               map[string]*model.BuildJob
	wingetCheckMu      sync.Mutex
	wingetCheckRunning bool
	wingetCheckStartedAt time.Time
	wingetCheckFinishedAt time.Time
	wingetCheckTotal int
	wingetCheckProcessed int
	wingetCheckSucceeded int
	wingetCheckFailed int
	wingetCheckLastError string
	wingetCheckHistory []wingetCheckHistoryItem
}

type wingetCheckHistoryItem struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Total      int       `json:"total"`
	Processed  int       `json:"processed"`
	Succeeded  int       `json:"succeeded"`
	Failed     int       `json:"failed"`
	Percent    int       `json:"percent"`
	LastError  string    `json:"last_error"`
}

func wingetCheckPercent(total, processed int) int {
	if total <= 0 {
		return 0
	}
	pct := (processed * 100) / total
	if pct > 100 {
		return 100
	}
	if pct < 0 {
		return 0
	}
	return pct
}

func (s *Server) appendWingetCheckHistoryLocked() {
	item := wingetCheckHistoryItem{
		StartedAt:  s.wingetCheckStartedAt,
		FinishedAt: s.wingetCheckFinishedAt,
		Total:      s.wingetCheckTotal,
		Processed:  s.wingetCheckProcessed,
		Succeeded:  s.wingetCheckSucceeded,
		Failed:     s.wingetCheckFailed,
		Percent:    wingetCheckPercent(s.wingetCheckTotal, s.wingetCheckProcessed),
		LastError:  s.wingetCheckLastError,
	}
	s.wingetCheckHistory = append([]wingetCheckHistoryItem{item}, s.wingetCheckHistory...)
	if len(s.wingetCheckHistory) > 5 {
		s.wingetCheckHistory = s.wingetCheckHistory[:5]
	}
}

func NewServer(addr string, store *storage.SQLiteStore, engine *packager.Engine) *Server {
	return &Server{addr: addr, store: store, engine: engine, jobs: map[string]*model.BuildJob{}}
}

func (s *Server) Run(stop <-chan struct{}) error {
	if n, err := s.store.MarkStaleWingetChecksInterrupted(context.Background()); err != nil {
		log.Printf("winget stale checking cleanup failed: %v", err)
	} else if n > 0 {
		log.Printf("winget stale checking cleanup: %d row(s) marked interrupted", n)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/ui/login", s.handleLoginUI)
	mux.HandleFunc("/ui/users", s.handleUsersUI)
	mux.HandleFunc("/ui/config", s.handleConfigUI)
	mux.HandleFunc("/ui/apps", s.handleAppsUI)
	mux.HandleFunc("/ui/apps/edit", s.handleAppEditUI)
	mux.HandleFunc("/ui/build", s.handleBuildUI)
	mux.HandleFunc("/ui/builds", s.handleBuildsUI)
	mux.HandleFunc("/ui/trash", s.handleTrashUI)
	mux.HandleFunc("/ui/admin", s.handleUsersUI)
	mux.HandleFunc("/ui/packaging", s.handleBuildUI)
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/auth/login", s.handleAuthLogin)
	mux.HandleFunc("/auth/sso/status", s.handleAuthSSOStatus)
	mux.HandleFunc("/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("/auth/me", s.handleAuthMe)
	mux.HandleFunc("/auth/bootstrap-default", s.handleAuthBootstrapDefault)
	mux.HandleFunc("/admin/users", s.handleAdminUsers)
	mux.HandleFunc("/admin/users/delete", s.handleAdminUsersDelete)
	mux.HandleFunc("/admin/users/auth-source", s.handleAdminUserAuthSource)
	mux.HandleFunc("/admin/users/active", s.handleAdminUserActive)
	mux.HandleFunc("/admin/users/roles", s.handleAdminUserRoles)
	mux.HandleFunc("/admin/config/auth-sources", s.handleAdminAuthSourceConfigs)
	mux.HandleFunc("/admin/maintenance/cleanup-orphans", s.handleAdminCleanupOrphans)
	mux.HandleFunc("/apps", s.handleApps)
	mux.HandleFunc("/apps/catalog", s.handleAppsCatalog)
	mux.HandleFunc("/apps/winget/check", s.handleAppsWingetCheck)
	mux.HandleFunc("/apps/", s.handleAppSubRoutes)
	mux.HandleFunc("/app-packages/", s.handleAppPackagesRoute)
	mux.HandleFunc("/classifications", s.handleClassifications)
	mux.HandleFunc("/catalog/search", s.handleCatalogSearch)
	mux.HandleFunc("/catalog/import/winget", s.handleCatalogImportWinget)
	mux.HandleFunc("/winget/repo", s.handleWingetRepo)
	mux.HandleFunc("/winget/repo/sync", s.handleWingetRepoSync)
	mux.HandleFunc("/winget/repo/sync/managed", s.handleWingetRepoSyncManaged)
	mux.HandleFunc("/winget/repo/", s.handleWingetRepoByID)
	mux.HandleFunc("/packages/", s.handlePackageSubRoutes)
	mux.HandleFunc("/trash", s.handleTrash)
	mux.HandleFunc("/trash/", s.handleTrashSubRoutes)
	mux.HandleFunc("/sources", s.handleSources)
	mux.HandleFunc("/sources/", s.handleSourceSubRoutes)
	mux.HandleFunc("/builds", s.handleBuilds)
	mux.HandleFunc("/builds/async", s.handleBuildsAsync)
	mux.HandleFunc("/builds/jobs", s.handleBuildJobs)
	mux.HandleFunc("/builds/jobs/", s.handleBuildJobSubRoutes)
	mux.HandleFunc("/deployments/plan", s.handleDeploymentPlan)
	mux.Handle("/winget/mirror/", http.StripPrefix("/winget/mirror/", http.FileServer(http.Dir(sources.MirrorRootDir()))))
	registerWingetRESTRoutes(mux, s.store)

	httpServer := &http.Server{
		Addr:              s.addr,
		Handler:           loggingMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("HTTP server listening on %s", s.addr)
		errCh <- httpServer.ListenAndServe()
	}()

	select {
	case <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(ctx)
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := homeDashboardPage()
	if !strings.Contains(page, "id='ap-auth-guard'") {
		page = injectAuthGuardScript(page)
	}
	renderHTML(w, page)
}

func (s *Server) handleLoginUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := loginUIPage
	if !strings.Contains(page, "loginRedirectEnhancement") {
		page = injectLoginUIEnhancement(page)
	}
	renderHTML(w, page)
}

func (s *Server) handleUsersUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := usersUIPage
	if !strings.Contains(page, "usersManagementEnhancement") {
		page = injectUsersManagementEnhancement(page)
	}
	renderPageWithMenu(w, "users", page)
}

func (s *Server) handleConfigUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	renderPageWithMenu(w, "config", configUIPage)
}

func (s *Server) handleAppsUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := appsUIPage
	if !strings.Contains(page, "publishWingetPackage") {
		page = injectAppsPackagePublicationEnhancement(page)
	}
	if !strings.Contains(page, "appsAutoRefreshAndDataTableEnhancement") {
		page = injectAppsAutoRefreshAndDataTableEnhancement(page)
	}
	renderPageWithMenu(w, "apps", page)
}

func (s *Server) handleAppEditUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	renderPageWithMenu(w, "apps", appEditUIPage())
}

func (s *Server) handleBuildUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := buildUIPage
	if !strings.Contains(page, "buildNetSearchPanel") {
		page = injectBuildNetSearchPanel(page)
	}
	renderPageWithMenu(w, "build", page)
}

func (s *Server) handleBuildsUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := buildsUIPage
	if !strings.Contains(page, "downloadJobPackage") {
		page = injectBuildsDownloadEnhancement(page)
	}
	renderPageWithMenu(w, "builds", page)
}

func (s *Server) handleTrashUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	renderPageWithMenu(w, "trash", trashUIPage)
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req model.AuthLoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}

	user, err := s.store.AuthenticateUser(r.Context(), req.Source, req.Username, req.Password)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	session, err := s.store.CreateSession(r.Context(), user.ID, 12*time.Hour)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, http.StatusOK, model.AuthLoginResponse{
		Token:     session.Token,
		ExpiresAt: session.ExpiresAt,
		User:      user,
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := bearerToken(r)
	if token == "" {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("missing bearer token"))
		return
	}
	if err := s.store.DeleteSession(r.Context(), token); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "logged-out"})
}

func (s *Server) handleAuthSSOStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	items, err := s.store.ListAuthSourceConfigs(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	enabled := false
	configured := false
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it.Source), model.AuthSourceSAMLv2) {
			enabled = it.IsEnabled
			cfg := it.Settings
			configured = strings.TrimSpace(cfg["idp_entity_id"]) != "" &&
				strings.TrimSpace(cfg["sso_url"]) != "" &&
				strings.TrimSpace(cfg["sp_entity_id"]) != "" &&
				strings.TrimSpace(cfg["acs_url"]) != "" &&
				strings.TrimSpace(cfg["idp_cert_pem"]) != ""
			break
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"available":  enabled && configured,
		"enabled":    enabled,
		"configured": configured,
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.requireUser(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) handleAuthBootstrapDefault(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	total, err := s.store.UserCount(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": total == 0,
			"users":     total,
		})
		return
	}
	if total > 0 {
		writeErr(w, http.StatusConflict, fmt.Errorf("bootstrap unavailable: users already exist"))
		return
	}

	if err := s.store.BootstrapAdmin(r.Context(), defaultBootstrapUser, "Administrator", defaultBootstrapPassword); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":   "bootstrap-complete",
		"username": defaultBootstrapUser,
		"password": defaultBootstrapPassword,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": time.Now().UTC()})
}

func (s *Server) handleApps(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireUser(r); err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		apps, err := s.store.ListApplications(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		for idx := range apps {
			items, err := s.store.ListClassificationsForApp(r.Context(), apps[idx].ID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			apps[idx].Classifications = items
		}
		writeJSON(w, http.StatusOK, apps)
	case http.MethodPost:
		if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		var app model.Application
		if err := json.NewDecoder(r.Body).Decode(&app); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}
		if app.Name == "" || app.Publisher == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("name and publisher are required"))
			return
		}
		id, err := s.store.AddApplication(r.Context(), app)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAppsCatalog(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireUser(r); err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	items, err := s.store.ListApplicationCatalog(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleAppSubRoutes(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireUser(r); err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	if strings.HasSuffix(r.URL.Path, "/winget") {
		s.handleAppWingetSubRoute(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/winget/migrate") {
		s.handleAppWingetMigrateSubRoute(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/meta") {
		s.handleAppMetaSubRoute(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/settings") {
		s.handleAppSettingsSubRoute(w, r)
		return
	}

	appID, ok := parseNumericSubResource(r.URL.Path, "/apps/", "/classifications")
	if !ok {
		http.NotFound(w, r)
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.ListClassificationsForApp(r.Context(), appID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	case http.MethodPost:
		if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		var req struct {
			ClassificationID int64 `json:"classification_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}
		if req.ClassificationID <= 0 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("classification_id is required"))
			return
		}
		if err := s.store.AssignClassificationToApp(r.Context(), appID, req.ClassificationID); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "assigned"})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAppMetaSubRoute(w http.ResponseWriter, r *http.Request) {
	appID, ok := parseNumericSubResource(r.URL.Path, "/apps/", "/meta")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	var req struct {
		Name      string `json:"name"`
		Publisher string `json:"publisher"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if err := s.store.UpdateApplicationIdentityByID(r.Context(), appID, req.Name, req.Publisher); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "updated",
		"app_id":    appID,
		"name":      strings.TrimSpace(req.Name),
		"publisher": strings.TrimSpace(req.Publisher),
	})
}

func (s *Server) handleAppSettingsSubRoute(w http.ResponseWriter, r *http.Request) {
	appID, ok := parseNumericSubResource(r.URL.Path, "/apps/", "/settings")
	if !ok {
		http.NotFound(w, r)
		return
	}

	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	findCatalogItem := func(items []model.ApplicationCatalogItem, id int64) (model.ApplicationCatalogItem, bool) {
		for _, it := range items {
			if it.AppID == id {
				return it, true
			}
		}
		return model.ApplicationCatalogItem{}, false
	}

	switch r.Method {
	case http.MethodGet:
		app, err := s.store.GetApplicationByID(r.Context(), appID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		items, err := s.store.ListApplicationCatalog(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		cat, found := findCatalogItem(items, appID)
		if !found {
			writeErr(w, http.StatusNotFound, fmt.Errorf("application not found"))
			return
		}
		effectiveIcon := strings.TrimSpace(app.CustomIconURL)
		if effectiveIcon == "" {
			effectiveIcon = strings.TrimSpace(cat.WingetIconURL)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"app_id":            app.ID,
			"name":              app.Name,
			"publisher":         app.Publisher,
			"description":       app.Description,
			"winget_id":         cat.WingetID,
			"winget_status":     cat.WingetStatus,
			"winget_current":    cat.WingetCurrent,
			"winget_latest":     cat.WingetLatest,
			"winget_error":      cat.WingetError,
			"winget_checked_at": cat.WingetChecked,
			"winget_icon_url":   cat.WingetIconURL,
			"custom_icon_url":   app.CustomIconURL,
			"effective_icon_url": effectiveIcon,
		})
	case http.MethodPost:
		var req struct {
			WingetID      string `json:"winget_id"`
			CustomIconURL string `json:"custom_icon_url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}

		strictID := strings.TrimSpace(req.WingetID)
		if strictID != "" {
			details, err := sources.WingetShow(r.Context(), strictID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid winget id: %w", err))
				return
			}
			resolvedID := strings.TrimSpace(details.ID)
			if !strings.EqualFold(resolvedID, strictID) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("winget id non strict: utilise l'identifiant exact '%s'", resolvedID))
				return
			}
			strictID = resolvedID
		}

		customIcon := strings.TrimSpace(req.CustomIconURL)
		if customIcon != "" {
			lower := strings.ToLower(customIcon)
			if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("custom_icon_url doit commencer par http:// ou https://"))
				return
			}
		}

		items, err := s.store.ListApplicationCatalog(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		cat, found := findCatalogItem(items, appID)
		if !found {
			writeErr(w, http.StatusNotFound, fmt.Errorf("application not found"))
			return
		}
		currentWingetID := strings.TrimSpace(cat.WingetID)
		if !strings.EqualFold(currentWingetID, strictID) {
			if err := s.store.UpsertAppWingetIdentifier(r.Context(), appID, strictID); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
		}
		if err := s.store.UpdateApplicationCustomIconByID(r.Context(), appID, customIcon); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status":          "settings updated",
			"app_id":          appID,
			"winget_id":       strictID,
			"custom_icon_url": customIcon,
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAppWingetSubRoute(w http.ResponseWriter, r *http.Request) {
	appID, ok := parseNumericSubResource(r.URL.Path, "/apps/", "/winget")
	if !ok {
		http.NotFound(w, r)
		return
	}

	switch r.Method {
	case http.MethodPost:
		if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		var req struct {
			WingetID string `json:"winget_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}
		strictID := strings.TrimSpace(req.WingetID)
		if strictID != "" {
			details, err := sources.WingetShow(r.Context(), strictID)
			if err != nil {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid winget id: %w", err))
				return
			}
			resolvedID := strings.TrimSpace(details.ID)
			if !strings.EqualFold(resolvedID, strictID) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("winget id non strict: utilise l'identifiant exact '%s'", resolvedID))
				return
			}
			strictID = resolvedID
		}
		if err := s.store.UpsertAppWingetIdentifier(r.Context(), appID, strictID); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "winget id updated", "app_id": appID, "winget_id": strictID})
	case http.MethodGet:
		items, err := s.store.ListApplicationCatalog(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		for _, it := range items {
			if it.AppID == appID {
				writeJSON(w, http.StatusOK, map[string]any{
					"app_id":          it.AppID,
					"winget_id":       it.WingetID,
					"winget_status":   it.WingetStatus,
					"current_version": it.WingetCurrent,
					"latest_version":  it.WingetLatest,
					"error":           it.WingetError,
					"checked_at":      it.WingetChecked,
				})
				return
			}
		}
		writeErr(w, http.StatusNotFound, fmt.Errorf("application not found"))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAppWingetMigrateSubRoute(w http.ResponseWriter, r *http.Request) {
	appID, ok := parseNumericSubResource(r.URL.Path, "/apps/", "/winget/migrate")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	items, err := s.store.ListApplicationCatalog(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	wingetID := ""
	for _, it := range items {
		if it.AppID == appID {
			wingetID = strings.TrimSpace(it.WingetID)
			break
		}
	}
	if wingetID == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("winget id is not set for app %d", appID))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()

	output, err := sources.WingetInstallForce(ctx, wingetID, "intuneautorepo-https")
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("migration failed for %s: %w", wingetID, err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "migration-complete",
		"app_id":    appID,
		"winget_id": wingetID,
		"output":    output,
	})
}

func (s *Server) handleClassifications(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireUser(r); err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.ListClassifications(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	case http.MethodPost:
		if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}
		if req.Name == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("name is required"))
			return
		}
		id, err := s.store.AddClassification(r.Context(), req.Name, req.Description)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleCatalogSearch(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("query parameter q is required"))
		return
	}

	limit := 10
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}

	items, err := sources.SearchWinget(r.Context(), q, limit)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider": "winget", "query": q, "items": items})
}

func (s *Server) handleCatalogImportWinget(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Publisher   string `json:"publisher"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("id is required"))
		return
	}

	details, err := sources.WingetShow(r.Context(), req.ID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = details.Name
	}

	publisher := strings.TrimSpace(req.Publisher)
	if publisher == "" {
		publisher = details.Publisher
	}
	if publisher == "" {
		publisher = "Unknown Publisher"
	}

	description := strings.TrimSpace(req.Description)
	if description == "" {
		description = "Imported from winget"
	}

	appID, found, err := s.store.FindLatestAppIDByWingetIdentifier(r.Context(), details.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if found {
		err = s.store.UpdateApplicationByID(r.Context(), model.Application{
			ID:          appID,
			Name:        name,
			Publisher:   publisher,
			Description: description,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	} else {
		appID, err = s.store.AddApplication(r.Context(), model.Application{
			Name:        name,
			Publisher:   publisher,
			Description: description,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}

	metadata, _ := json.Marshal(details)
	sourceID, err := s.store.UpsertWingetSourceForApp(r.Context(), model.PackageSource{
		AppID:          appID,
		Type:           model.SourceTypeWinget,
		ProviderName:   "winget",
		Identifier:     details.ID,
		Version:        details.Version,
		URL:            details.InstallerURL,
		SHA256:         strings.ToLower(details.InstallerSHA),
		InstallCommand: fmt.Sprintf("winget install --id %s --silent --accept-package-agreements --accept-source-agreements", details.ID),
		UninstallCmd:   fmt.Sprintf("winget uninstall --id %s", details.ID),
		MetadataJSON:   string(metadata),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	_ = s.store.UpsertAppWingetIdentifier(r.Context(), appID, details.ID)

	writeJSON(w, http.StatusCreated, map[string]any{
		"app_id":    appID,
		"source_id": sourceID,
		"name":      name,
		"publisher": publisher,
		"details":   details,
	})
}

func (s *Server) handleWingetRepo(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method == http.MethodDelete {
		deleted, err := s.store.ClearWingetRepoItems(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}

	items, err := s.store.ListWingetRepoItems(r.Context(), q, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "limit": limit, "items": items})
}

func (s *Server) handleWingetRepoByID(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/winget/repo/"))
	if id == "" {
		http.NotFound(w, r)
		return
	}

	if r.Method == http.MethodDelete {
		if err := s.store.DeleteWingetRepoItem(r.Context(), id); err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
		return
	}

	item, err := s.store.GetWingetRepoItem(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleWingetRepoSync(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}

	if strings.TrimSpace(req.Query) == "" {
		req.Query = "*"
	}
	if req.Limit <= 0 || req.Limit > 100 {
		req.Limit = 25
	}

	found, err := sources.SearchWinget(r.Context(), req.Query, req.Limit)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}

	synced := make([]model.WingetRepoItem, 0, len(found))
	failures := make([]map[string]string, 0)

	for _, hit := range found {
		if strings.TrimSpace(hit.ID) == "" {
			continue
		}
		details, err := sources.WingetShow(r.Context(), hit.ID)
		if err != nil {
			failures = append(failures, map[string]string{"id": hit.ID, "error": err.Error()})
			continue
		}

		_, mirroredSHA, mirrorErr := sources.MirrorInstaller(r.Context(), details)
		if mirrorErr != nil {
			failures = append(failures, map[string]string{"id": hit.ID, "error": mirrorErr.Error()})
			continue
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
			failures = append(failures, map[string]string{"id": hit.ID, "error": err.Error()})
			continue
		}
		synced = append(synced, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":   req.Query,
		"requested_limit": req.Limit,
		"found":   len(found),
		"synced":  len(synced),
		"items":   synced,
		"failures": failures,
	})
}

func (s *Server) handleWingetRepoSyncManaged(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tracked, err := s.store.ListWingetTrackedApps(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	synced := make([]model.WingetRepoItem, 0, len(tracked))
	failures := make([]map[string]string, 0)

	for _, app := range tracked {
		id := strings.TrimSpace(app.WingetID)
		if id == "" {
			continue
		}

		details, err := sources.WingetShow(r.Context(), id)
		if err != nil {
			failures = append(failures, map[string]string{"id": id, "error": err.Error()})
			continue
		}

		_, mirroredSHA, mirrorErr := sources.MirrorInstaller(r.Context(), details)
		if mirrorErr != nil {
			failures = append(failures, map[string]string{"id": id, "error": mirrorErr.Error()})
			continue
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
			failures = append(failures, map[string]string{"id": id, "error": err.Error()})
			continue
		}
		synced = append(synced, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"tracked":  len(tracked),
		"synced":   len(synced),
		"items":    synced,
		"failures": failures,
	})
}

func (s *Server) handleAppsWingetCheck(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	if r.Method == http.MethodGet {
		s.wingetCheckMu.Lock()
		running := s.wingetCheckRunning
		startedAt := s.wingetCheckStartedAt
		finishedAt := s.wingetCheckFinishedAt
		total := s.wingetCheckTotal
		processed := s.wingetCheckProcessed
		succeeded := s.wingetCheckSucceeded
		failed := s.wingetCheckFailed
		lastError := s.wingetCheckLastError
		history := append([]wingetCheckHistoryItem(nil), s.wingetCheckHistory...)
		s.wingetCheckMu.Unlock()
		if history == nil {
			history = []wingetCheckHistoryItem{}
		}
		percent := wingetCheckPercent(total, processed)
		writeJSON(w, http.StatusOK, map[string]any{
			"running": running,
			"started_at": startedAt,
			"finished_at": finishedAt,
			"total": total,
			"processed": processed,
			"succeeded": succeeded,
			"failed": failed,
			"percent": percent,
			"last_error": lastError,
			"history": history,
		})
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.wingetCheckMu.Lock()
	if s.wingetCheckRunning {
		s.wingetCheckMu.Unlock()
		writeErr(w, http.StatusConflict, fmt.Errorf("winget check already running"))
		return
	}
	s.wingetCheckRunning = true
	s.wingetCheckStartedAt = time.Now().UTC()
	s.wingetCheckFinishedAt = time.Time{}
	s.wingetCheckTotal = 0
	s.wingetCheckProcessed = 0
	s.wingetCheckSucceeded = 0
	s.wingetCheckFailed = 0
	s.wingetCheckLastError = ""
	s.wingetCheckMu.Unlock()

	go s.runWingetCatalogCheck()
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "winget check started"})
}

func (s *Server) runWingetCatalogCheck() {
	defer func() {
		s.wingetCheckMu.Lock()
		s.wingetCheckRunning = false
		s.wingetCheckFinishedAt = time.Now().UTC()
		s.appendWingetCheckHistoryLocked()
		s.wingetCheckMu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()

	tracked, err := s.store.ListWingetTrackedApps(ctx)
	if err != nil {
		log.Printf("winget check list tracked apps failed: %v", err)
		s.wingetCheckMu.Lock()
		s.wingetCheckLastError = err.Error()
		s.wingetCheckMu.Unlock()
		return
	}
	s.wingetCheckMu.Lock()
	s.wingetCheckTotal = len(tracked)
	s.wingetCheckProcessed = 0
	s.wingetCheckSucceeded = 0
	s.wingetCheckFailed = 0
	s.wingetCheckMu.Unlock()
	for _, app := range tracked {
		_ = s.store.MarkWingetCheckRunning(ctx, app.AppID, app.CurrentVersion)
	}

	for _, app := range tracked {
		ok := false
		checkedAt := time.Now().UTC()
		details, err := sources.WingetShow(ctx, app.WingetID)
		if err != nil {
			if saveErr := s.store.SaveWingetCheckResult(ctx, app.AppID, app.CurrentVersion, "", "error", err.Error(), checkedAt); saveErr != nil {
				err = fmt.Errorf("%v; save result failed: %v", err, saveErr)
			}
			s.wingetCheckMu.Lock()
			s.wingetCheckLastError = err.Error()
			s.wingetCheckMu.Unlock()
		} else {
			reqID := strings.TrimSpace(app.WingetID)
			resID := strings.TrimSpace(details.ID)
			if reqID == "" || resID == "" || !strings.EqualFold(reqID, resID) {
				errTxt := fmt.Sprintf("strict id mismatch: expected '%s', got '%s'", reqID, resID)
				if saveErr := s.store.SaveWingetCheckResult(ctx, app.AppID, app.CurrentVersion, "", "error", errTxt, checkedAt); saveErr != nil {
					errTxt = errTxt + "; save result failed: " + saveErr.Error()
				}
				s.wingetCheckMu.Lock()
				s.wingetCheckLastError = errTxt
				s.wingetCheckMu.Unlock()
			} else {
				latest := strings.TrimSpace(details.Version)
				status := "up_to_date"
				if latest == "" {
					status = "unknown"
				} else if strings.TrimSpace(app.CurrentVersion) == "" {
					status = "unknown"
				} else if !strings.EqualFold(strings.TrimSpace(app.CurrentVersion), latest) {
					status = "update_available"
				}
				if saveErr := s.store.SaveWingetCheckResult(ctx, app.AppID, app.CurrentVersion, latest, status, "", checkedAt); saveErr != nil {
					s.wingetCheckMu.Lock()
					s.wingetCheckLastError = saveErr.Error()
					s.wingetCheckMu.Unlock()
				} else {
					ok = true
				}
			}
		}

		s.wingetCheckMu.Lock()
		s.wingetCheckProcessed++
		if ok {
			s.wingetCheckSucceeded++
		} else {
			s.wingetCheckFailed++
		}
		s.wingetCheckMu.Unlock()
	}
}

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleITPackager); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var src model.PackageSource
	if err := json.NewDecoder(r.Body).Decode(&src); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if src.AppID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("app_id is required"))
		return
	}
	if src.ProviderName == "" {
		src.ProviderName = string(src.Type)
	}
	id, err := s.store.AddSource(r.Context(), src)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleSourceSubRoutes(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireUser(r); err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	if strings.HasSuffix(r.URL.Path, "/validate-hash") {
		sourceID, ok := parseNumericSubResource(r.URL.Path, "/sources/", "/validate-hash")
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		user, err := s.requireRole(r, model.RoleHashValidator)
		if err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}

		var req model.HashValidationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}

		result, err := s.store.ValidateSourceHash(r.Context(), sourceID, user.ID, req.SHA256)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}

	if strings.HasSuffix(r.URL.Path, "/validate-hash-winget") {
		sourceID, ok := parseNumericSubResource(r.URL.Path, "/sources/", "/validate-hash-winget")
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		user, err := s.requireRole(r, model.RoleHashValidator)
		if err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}

		src, err := s.store.GetSourceByID(r.Context(), sourceID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		identifier := strings.TrimSpace(src.Identifier)
		if identifier == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("identifier winget manquant pour cette source"))
			return
		}

		details, err := sources.WingetShow(r.Context(), identifier)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		wingetID := strings.TrimSpace(details.ID)
		if wingetID == "" || !strings.EqualFold(wingetID, identifier) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("winget id non strict: attendu '%s', recu '%s'", identifier, wingetID))
			return
		}
		wingetSHA := strings.TrimSpace(details.InstallerSHA)
		if wingetSHA == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("winget ne fournit pas de SHA256 pour cet installateur"))
			return
		}

		result, err := s.store.ValidateSourceHash(r.Context(), sourceID, user.ID, wingetSHA)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"source_id":      result.SourceID,
			"match":          result.Match,
			"message":        result.Message,
			"winget_id":      wingetID,
			"winget_sha256":  strings.ToLower(wingetSHA),
			"validated_against": "winget",
		})
		return
	}

	if strings.HasSuffix(r.URL.Path, "/revoke-hash") {
		sourceID, ok := parseNumericSubResource(r.URL.Path, "/sources/", "/revoke-hash")
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		if _, err := s.requireRole(r, model.RoleHashValidator); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}

		revoked, err := s.store.RevokeSourceHashValidation(r.Context(), sourceID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"source_id": sourceID,
			"revoked":   revoked,
			"unpublished": true,
		})
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleBuilds(w http.ResponseWriter, r *http.Request) {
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
	result, err := s.engine.Build(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeploymentPlan(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireUser(r); err != nil {
		writeErr(w, http.StatusUnauthorized, err)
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

	plan := model.DeploymentPlan{
		AppName:   req.AppName,
		Publisher: req.Publisher,
		Payload:   map[string]any{},
	}

	if req.Provider == "store" {
		plan.Kind = model.DeploymentStore
		plan.Reason = "provider store explicitly requested"
		plan.Payload["hint"] = "Use Intune Microsoft Store app type"
	} else if req.Provider == "winget" {
		plan.Kind = model.DeploymentWinget
		plan.Reason = "provider winget explicitly requested"
		plan.Payload["hint"] = "Use winget identifier from catalog"
	} else {
		plan.Kind = model.DeploymentIntunePK
		plan.Reason = "default package-based deployment"
	}

	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		users, err := s.store.ListUsers(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, users)
	case http.MethodPost:
		var req struct {
			Username    string `json:"username"`
			Email       string `json:"email"`
			DisplayName string `json:"display_name"`
			Password    string `json:"password"`
			AuthSource  string `json:"auth_source"`
			ExternalID  string `json:"external_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}
		id, err := s.store.CreateUserWithSource(r.Context(), req.Username, req.Email, req.DisplayName, req.Password, req.AuthSource, req.ExternalID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminUsersDelete(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	actor, err := s.requireUser(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if req.UserID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("user_id is required"))
		return
	}
	if req.UserID == actor.ID {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("cannot delete current session user"))
		return
	}
	if err := s.store.DeleteUser(r.Context(), req.UserID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

func (s *Server) handleAdminUserAuthSource(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		UserID     int64  `json:"user_id"`
		AuthSource string `json:"auth_source"`
		ExternalID string `json:"external_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if req.UserID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("user_id is required"))
		return
	}
	if err := s.store.SetUserAuthSource(r.Context(), req.UserID, req.AuthSource, req.ExternalID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated"})
}

func (s *Server) handleAdminUserActive(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	actor, err := s.requireUser(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err)
		return
	}

	var req struct {
		UserID  int64 `json:"user_id"`
		IsActive bool `json:"is_active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if req.UserID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("user_id is required"))
		return
	}
	if req.UserID == actor.ID && !req.IsActive {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("cannot disable current session user"))
		return
	}
	if err := s.store.SetUserActive(r.Context(), req.UserID, req.IsActive); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated"})
}

func (s *Server) handleAdminAuthSourceConfigs(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.ListAuthSourceConfigs(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var req struct {
			Source    string            `json:"source"`
			IsEnabled bool              `json:"is_enabled"`
			Settings  map[string]string `json:"settings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
			return
		}
		if err := s.store.UpsertAuthSourceConfig(r.Context(), req.Source, req.IsEnabled, req.Settings); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated"})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminCleanupOrphans(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	deletedVersions, deletedSources, deletedApps, err := s.store.CleanupCatalogOrphans(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":                     "cleanup-complete",
		"deleted_orphan_versions":    deletedVersions,
		"deleted_orphan_sources":     deletedSources,
		"deleted_orphan_applications": deletedApps,
	})
}

func (s *Server) handleAdminUserRoles(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireRole(r, model.RoleAdmin); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		UserID  int64  `json:"user_id"`
		Role    string `json:"role"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid json: %w", err))
		return
	}
	if req.UserID <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("user_id is required"))
		return
	}
	if req.Role == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("role is required"))
		return
	}
	if err := s.store.SetUserRole(r.Context(), req.UserID, req.Role, req.Enabled); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated"})
}

func (s *Server) requireUser(r *http.Request) (model.User, error) {
	token := bearerToken(r)
	if token == "" {
		return model.User{}, fmt.Errorf("missing bearer token")
	}
	return s.store.GetUserByToken(r.Context(), token)
}

func (s *Server) requireRole(r *http.Request, roleName string) (model.User, error) {
	user, err := s.requireUser(r)
	if err != nil {
		return model.User{}, err
	}
	if hasRole(user, model.RoleAdmin) {
		return user, nil
	}
	for _, role := range user.Roles {
		if role.Name == roleName {
			return user, nil
		}
	}
	return model.User{}, fmt.Errorf("insufficient permissions: missing role %s", roleName)
}

func hasRole(user model.User, roleName string) bool {
	for _, role := range user.Roles {
		if role.Name == roleName {
			return true
		}
	}
	return false
}

func bearerToken(r *http.Request) string {
	raw := strings.TrimSpace(r.Header.Get("Authorization"))
	if raw == "" {
		return ""
	}
	parts := strings.SplitN(raw, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func parseNumericSubResource(path, prefix, suffix string) (int64, bool) {
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		return 0, false
	}
	mid := strings.TrimPrefix(path, prefix)
	mid = strings.TrimSuffix(mid, suffix)
	mid = strings.Trim(mid, "/")
	if mid == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(mid, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s host=%s remote=%s ua=%q %s", r.Method, r.URL.Path, r.Host, r.RemoteAddr, r.UserAgent(), time.Since(start))
	})
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func renderHTML(w http.ResponseWriter, html string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(html))
}

func renderPageWithMenu(w http.ResponseWriter, active, page string) {
	page = stripEmbeddedHeader(page)
	if strings.Contains(page, "<body>") {
		page = strings.Replace(page, "<body>", "<body>"+uiNavHeaderHTML(active), 1)
	}
	if strings.Contains(page, "</body>") && !strings.Contains(page, "id='ap-nav-session'") {
		page = strings.Replace(page, "</body>", uiNavSessionScript()+"</body>", 1)
	}
	if !strings.Contains(page, "id='ap-auth-guard'") {
		page = injectAuthGuardScript(page)
	}
	renderHTML(w, page)
}

func injectAuthGuardScript(page string) string {
	if strings.Contains(page, "id='ap-auth-guard'") {
		return page
	}
	script := "<script id='ap-auth-guard'>(function(){try{var token=sessionStorage.getItem('ap_token')||'';if(!token){window.location='/ui/login';}}catch(_){window.location='/ui/login';}})();</script>"
	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectLoginUIEnhancement(page string) string {
	if strings.Contains(page, "loginRedirectEnhancement") {
		return page
	}

	script := `<script id='loginRedirectEnhancement'>(function(){
try{
	var existing = sessionStorage.getItem('ap_token')||'';
	if(existing){
		window.location = '/';
		return;
	}
}catch(_){ }

window.login = async function(){
	try{
		var d = await api('/auth/login','POST',{username:username.value,password:password.value});
		save(d.token,username.value);
		if(typeof setOut === 'function'){
			setOut('Login successful. Redirecting...');
		}
		window.location = '/';
	}catch(e){
		if(typeof setOut === 'function'){
			setOut(e && e.message ? e.message : e);
		}
	}
};
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func stripEmbeddedHeader(page string) string {
	start := strings.Index(page, "<header class='hdr'>")
	if start < 0 {
		return page
	}
	end := strings.Index(page[start:], "</header>")
	if end < 0 {
		return page
	}
	end += start + len("</header>")
	return page[:start] + page[end:]
}

func uiNavHeaderHTML(active string) string {
	link := func(path, label, key string) string {
		if key == active {
			return "<a class='active' href='" + path + "'>" + label + "</a>"
		}
		return "<a href='" + path + "'>" + label + "</a>"
	}
	return "<header class='hdr'><style>.hdr{position:sticky;top:0;background:#fff;border-bottom:1px solid #d6deea}.top{display:flex;justify-content:space-between;padding:10px 20px;gap:10px}.top-right{display:flex;align-items:center;gap:8px}.nav{display:flex;gap:2px;padding:0 12px;background:#fbfdff;border-top:1px solid #edf2f8}.nav a{color:#334155;text-decoration:none;padding:12px 13px;border-bottom:2px solid transparent;font-size:13px}.nav a.active{border-bottom-color:#0078d4}#wingetCheckGlobal{display:none;padding:2px 8px;border-radius:999px;border:1px solid #93c5fd;background:#eff6ff;color:#1e3a8a;font-size:12px}</style><div class='top'><strong>Intune AutoPackager</strong><div class='top-right'><span id='wingetCheckGlobal'>Updates: running</span><div id='sessionUser'>Not signed in</div></div></div><nav class='nav'>" +
		link("/", "Home", "home") +
		link("/ui/apps", "Apps", "apps") +
		link("/ui/build", "Build", "build") +
		link("/ui/trash", "Trash", "trash") +
		link("/ui/users", "Users", "users") +
		link("/ui/config", "Settings", "config") +
		"</nav></header>"
}

func uiNavSessionScript() string {
	return "<script id='ap-nav-session'>(function(){var t=sessionStorage.getItem('ap_token')||'';var u=sessionStorage.getItem('ap_username')||'';var el=document.getElementById('sessionUser');if(el){el.textContent=u||(t?'Signed in':'Not signed in');}var badge=document.getElementById('wingetCheckGlobal');if(!badge||!t){return;}async function poll(){try{var r=await fetch('/apps/winget/check',{headers:{'Authorization':'Bearer '+t}});if(!r.ok){badge.style.display='none';return;}var d=await r.json();if(d&&d.running){var pct=(typeof d.percent==='number'?d.percent:0);var done=(typeof d.processed==='number'?d.processed:0);var total=(typeof d.total==='number'?d.total:0);badge.textContent='Updates: running '+done+'/'+total+' ('+pct+'%)';badge.style.display='inline-block';}else{badge.style.display='none';}}catch(_){badge.style.display='none';}}poll();setInterval(poll,5000);})();</script>"
}

func injectBuildNetSearchPanel(page string) string {
	if strings.Contains(page, "buildNetSearchPanel") {
		return page
	}

	panelHTML := `<section class='card' id='buildNetSearchPanel'><h3>Search Winget Packages Online</h3><style>#buildNetSearchPanel .toolbar{display:flex;gap:10px;align-items:flex-end;flex-wrap:wrap}#buildNetSearchPanel .field{min-width:280px;flex:1}#buildNetSearchPanel .actions{display:flex;gap:8px}#buildNetSearchPanel .hint{margin-top:8px;font-size:12px;color:#475569}#buildNetSearchPanel .status{margin-top:10px;padding:8px 10px;border:1px solid #bfdbfe;background:#eff6ff;color:#1e3a8a;border-radius:8px;font-size:13px;display:none}#buildNetSearchPanel .status.show{display:block}#buildNetSearchPanel .table-wrap{margin-top:10px;border:1px solid #d6deea;border-radius:10px;overflow:auto}#buildNetSearchPanel table{width:100%;border-collapse:collapse;background:#fff}#buildNetSearchPanel th,#buildNetSearchPanel td{padding:10px 12px;border-bottom:1px solid #edf2f7;text-align:left;font-size:13px}#buildNetSearchPanel th{background:#f8fafc;color:#334155;font-weight:600}#buildNetSearchPanel tbody tr:hover{background:#f8fbff}#buildNetSearchPanel .mono{font-family:Consolas,monospace;font-size:12px;color:#0f172a}#buildNetSearchPanel .empty{margin-top:10px;padding:10px;border:1px dashed #cbd5e1;border-radius:8px;color:#475569;background:#f8fafc}</style><div class='toolbar'><div class='field'><label>Search</label><input id='buildNetQ' placeholder='ex: vscode, chrome, 7zip'></div><div class='actions'><button id='buildNetSearchBtn' onclick='searchNetWingetBuild()'>Search</button><button onclick='clearBuildNetResults()'>Clear</button></div></div><div class='hint'>The final created name uses the App Name and Publisher fields above.</div><div id='buildNetStatus' class='status'>Search in progress...</div><div id='buildNetResults'></div></section>`

	page = strings.Replace(page, "</section></main>", "</section>"+panelHTML+"</main>", 1)

	script := `<script>(function(){
function outSafe(v){
	if(typeof out==='function'){
		out(v);
	}
}
async function apiSafe(path, method, body){
	if(typeof api==='function'){
		return api(path, method, body);
	}
	var token = sessionStorage.getItem('ap_token')||'';
	var h = {'Content-Type':'application/json'};
	if(token){h.Authorization='Bearer '+token;}
	var r = await fetch(path,{method:method||'GET',headers:h,body:body?JSON.stringify(body):undefined});
	var t = await r.text();
	var d = {};
	try{d=t?JSON.parse(t):{}}catch(_){d={raw:t};}
	if(!r.ok){throw new Error(d.error||('HTTP '+r.status));}
	return d;
}
function esc(s){
	return String(s==null?'':s)
		.replace(/&/g,'&amp;')
		.replace(/</g,'&lt;')
		.replace(/>/g,'&gt;')
		.replace(/\"/g,'&quot;')
		.replace(/'/g,'&#39;');
}
function setBuildFields(payload){
	var details = payload && payload.details ? payload.details : {};
	var appEl = document.getElementById('app');
	var pubEl = document.getElementById('publisher');
	var sourceEl = document.getElementById('sourceId');
	var providerEl = document.getElementById('provider');
	var modeEl = document.getElementById('mode');
	if(payload && payload.app_id){window.__lastImportedAppID = payload.app_id;}
	if(appEl){appEl.value = (payload && payload.name) || details.name||details.Name||'';}
	if(pubEl){pubEl.value = (payload && payload.publisher) || details.publisher||details.Publisher||'';}
	if(sourceEl && payload && payload.source_id){sourceEl.value = payload.source_id;}
	if(providerEl){providerEl.value = 'winget';}
	if(modeEl){modeEl.value = 'standard-provider';}
}
async function syncImportedAppIdentity(){
	if(!window.__lastImportedAppID){return;}
	var appEl = document.getElementById('app');
	var pubEl = document.getElementById('publisher');
	var name = (appEl && appEl.value ? appEl.value : '').trim();
	var publisher = (pubEl && pubEl.value ? pubEl.value : '').trim();
	if(!name || !publisher){return;}
	await apiSafe('/apps/'+window.__lastImportedAppID+'/meta','POST',{name:name,publisher:publisher});
}
window.clearBuildNetResults = function(){
	var box = document.getElementById('buildNetResults');
	if(box){box.innerHTML='';}
	var status = document.getElementById('buildNetStatus');
	if(status){status.classList.remove('show');}
};
function setSearching(active){
	var status = document.getElementById('buildNetStatus');
	var btn = document.getElementById('buildNetSearchBtn');
	if(status){
		status.classList.toggle('show', !!active);
	}
	if(btn){
		btn.disabled = !!active;
		btn.textContent = active ? 'Search...' : 'Search';
	}
}
window.searchNetWingetBuild = async function(){
	try{
		var qEl = document.getElementById('buildNetQ');
		var q = (qEl && qEl.value ? qEl.value : '').trim();
		if(!q){
			outSafe('Enter a search term.');
			return;
		}
		setSearching(true);
		var d = await apiSafe('/catalog/search?q='+encodeURIComponent(q)+'&limit=20');
		var items = d.items||[];
		var box = document.getElementById('buildNetResults');
		if(!box){return;}
		if(!items.length){
			box.innerHTML = '<div class="empty">No results for this search.</div>';
			return;
		}
		var h = '<div class="table-wrap"><table><thead><tr><th>ID</th><th>Name</th><th>Publisher</th><th>Version</th><th>Action</th></tr></thead><tbody>';
		for(var i=0;i<items.length;i++){
			var it = items[i]||{};
			var id = esc(it.id||it.ID||'');
			var name = esc(it.name||it.Name||'');
			var publisher = esc(it.publisher||it.Publisher||'');
			var version = esc(it.version||it.Version||'');
			h += '<tr><td class="mono">'+id+'</td><td>'+name+'</td><td>'+publisher+'</td><td>'+version+'</td><td><button onclick="importWingetForBuild(\''+id.replace(/'/g,'\\\\\'')+'\')">Import</button></td></tr>';
		}
		h += '</tbody></table></div>';
		box.innerHTML = h;
		outSafe(d);
	} catch(e){
		outSafe(e && e.message ? e.message : e);
	} finally {
		setSearching(false);
	}
};
window.importWingetForBuild = async function(id){
	try{
		if(!id){return;}
		var body = {
			id:id
		};
		var d = await apiSafe('/catalog/import/winget','POST',body);
		setBuildFields(d);
		outSafe(d);
	} catch(e){
		outSafe(e && e.message ? e.message : e);
	}
};
var appField = document.getElementById('app');
var publisherField = document.getElementById('publisher');
if(appField){appField.addEventListener('blur', function(){syncImportedAppIdentity().catch(function(){});});}
if(publisherField){publisherField.addEventListener('blur', function(){syncImportedAppIdentity().catch(function(){});});}

function ensureBuildBanner(){
	var existing = document.getElementById('buildAsyncBanner');
	if(existing){return existing;}
	var el = document.createElement('div');
	el.id = 'buildAsyncBanner';
	el.style.position = 'fixed';
	el.style.top = '10px';
	el.style.left = '50%';
	el.style.transform = 'translateX(-50%)';
	el.style.zIndex = '9999';
	el.style.padding = '10px 14px';
	el.style.borderRadius = '10px';
	el.style.border = '1px solid #93c5fd';
	el.style.background = '#eff6ff';
	el.style.color = '#1e3a8a';
	el.style.fontSize = '13px';
	el.style.boxShadow = '0 6px 20px rgba(15,23,42,.18)';
	el.style.display = 'none';
	document.body.appendChild(el);
	return el;
}

function showBuildBanner(msg){
	var el = ensureBuildBanner();
	el.textContent = msg || 'Build in progress...';
	el.style.display = 'block';
	window.setTimeout(function(){ el.style.display = 'none'; }, 3500);
}

function resetBuildFields(){
	var ids = ['app','publisher','sourceId','remoteUrl','localDir'];
	for(var i=0;i<ids.length;i++){
		var el = document.getElementById(ids[i]);
		if(el){el.value='';}
	}
	window.__lastImportedAppID = null;
}

var prevBuildAsync = window.buildAsync;
if(typeof prevBuildAsync === 'function'){
	window.buildAsync = async function(){
		showBuildBanner('Build in progress... Follow progress in Build history.');
		try{ await syncImportedAppIdentity(); }catch(_){ }
		var result = await prevBuildAsync();
		resetBuildFields();
		return result;
	};
}
})();</script>`

	page = strings.Replace(page, "</body>", script+"</body>", 1)
	return page
}

func appEditUIPage() string {
	return `<!doctype html>
<html lang='en'>
<head>
<meta charset='utf-8'>
<meta name='viewport' content='width=device-width, initial-scale=1'>
<title>Application edit</title>
<link rel='stylesheet' href='https://cdnjs.cloudflare.com/ajax/libs/font-awesome/6.5.2/css/all.min.css' onerror='this.onerror=null;this.href="https://cdn.jsdelivr.net/npm/@fortawesome/fontawesome-free@6.5.2/css/all.min.css"'>
<style>
body{margin:0;font-family:Segoe UI,sans-serif;background:#f5f7fb}
.wrap{max-width:1100px;margin:14px auto;padding:0 14px}
.card{background:#fff;border:1px solid #d6deea;border-radius:12px;padding:14px;margin-top:12px}
.row{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:10px}
label{display:block;font-size:12px;margin:8px 0 4px;color:#5e6b78}
input{width:100%;padding:9px;border:1px solid #c8d2df;border-radius:8px;box-sizing:border-box}
button{border:1px solid #0078d4;border-radius:8px;padding:9px 11px;color:#fff;background:#0078d4;cursor:pointer}
button.refresh-btn{background:#2e7d32;border-color:#2e7d32;padding:7px 10px;border-radius:8px;display:inline-flex;align-items:center;justify-content:center;min-width:34px;line-height:1}button.refresh-btn i{font-size:12px;line-height:1}
button.alt{background:#475569;border-color:#475569}
button.subtle{background:#0f766e;border-color:#0f766e}
.muted{color:#64748b;font-size:12px}
.status{margin-top:10px;padding:8px 10px;border:1px solid #93c5fd;background:#eff6ff;color:#1e3a8a;border-radius:8px;display:none}
.status.show{display:block}
.preview{display:flex;align-items:center;gap:10px;margin-top:8px}
.preview img{width:36px;height:36px;border-radius:8px;border:1px solid #e2e8f0;background:#fff;object-fit:contain}
table{width:100%;border-collapse:collapse}
th,td{border-bottom:1px solid #e5ecf4;padding:8px;text-align:left;font-size:13px}
th{background:#f6f9fd}
.mono{font-family:Consolas,monospace;font-size:12px}
.badge{display:inline-block;padding:2px 7px;border-radius:999px;font-size:11px;border:1px solid #cbd5e1}
.badge.ok{background:#e8f5e9;color:#166534}
.badge.warn{background:#fff4e5;color:#92400e}
.maj-status{display:inline-flex;align-items:center;gap:8px;padding:8px 10px;border:1px solid #cbd5e1;border-radius:10px;background:#f8fafc;color:#334155;font-size:13px;font-weight:600}
.maj-status.ok{border-color:#bbf7d0;background:#f0fdf4;color:#166534}
.maj-status.warn{border-color:#fdba74;background:#fff7ed;color:#9a3412}
.maj-status.progress{border-color:#bfdbfe;background:#eff6ff;color:#1d4ed8}
.maj-status.err{border-color:#fecaca;background:#fef2f2;color:#b91c1c}
</style>
</head>
<body>
<main class='wrap'>
<section class='card'>
<h2>Application edit</h2>
<p class='muted'>Associate a Winget ID, a custom icon, then manage this application packages.</p>
<div id='status' class='status'>Loading...</div>
<input id='appID' type='hidden'>

<div class='row'>
<div><label>Name</label><input id='appName' readonly></div>
<div><label>Publisher</label><input id='appPublisher' readonly></div>
<div><label>Update status</label><div id='appWingetStatus' class='maj-status'>-</div></div>
</div>

<div class='row'>
<div><label>Winget ID</label><input id='wingetID' placeholder='Example: Microsoft.VisualStudioCode'></div>
<div><label>Icon custom URL (http/https)</label><input id='customIconURL' placeholder='https://.../icon.png'></div>
</div>

<div class='preview'>
<img id='iconPreview' alt='Icon'>
<div class='muted' id='iconHint'>Icon preview</div>
</div>

<p class='muted'>If the custom icon is empty, the Winget icon (if available) is used.</p>
<p>
<button onclick='saveSettings()'><i class='fa-solid fa-floppy-disk'></i> Save</button>
<button class='refresh-btn' onclick='refreshPackages()'><i class='fa-solid fa-rotate-right'></i> Refresh packages</button>
<button class='alt' onclick='goBack()'><i class='fa-solid fa-arrow-left'></i> Back to apps</button>
</p>
</section>

<section class='card'>
<h3>Packages</h3>
<div id='pkgInfo' class='muted'>Loading packages...</div>
<table>
<thead>
<tr>
<th>ID</th>
<th>Provider</th>
<th>Identifier</th>
<th>Version</th>
<th>SHA256</th>
<th>Hash</th>
<th>Published</th>
<th>Action</th>
</tr>
</thead>
<tbody id='pkgRows'></tbody>
</table>
</section>
</main>

<script>
(function(){
var token = sessionStorage.getItem('ap_token') || '';

function q(name){ return new URLSearchParams(window.location.search).get(name) || ''; }

function esc(v){
	return String(v == null ? '' : v)
		.replace(/&/g,'&amp;')
		.replace(/</g,'&lt;')
		.replace(/>/g,'&gt;')
		.replace(/"/g,'&quot;')
		.replace(/'/g,'&#39;');
}

function setStatus(msg, show){
	var el = document.getElementById('status');
	if(!el){ return; }
	el.textContent = msg || '';
	el.classList.toggle('show', !!show);
}

function outError(e){
	setStatus((e && e.message) ? e.message : String(e), true);
}

function setPreview(primary, fallback){
	var img = document.getElementById('iconPreview');
	var hint = document.getElementById('iconHint');
	if(!img){ return; }
	var p = (primary || '').trim();
	var f = (fallback || '').trim();
	if(p){ img.src = p; hint.textContent = 'Icon custom active'; return; }
	if(f){ img.src = f; hint.textContent = 'Icon Winget fallback'; return; }
	img.src = 'https://www.google.com/s2/favicons?sz=32&domain=app.com';
	hint.textContent = 'Fallback favicon';
}

async function api(path, method, body){
	var h = {'Content-Type':'application/json'};
	if(token){ h.Authorization = 'Bearer ' + token; }
	var r = await fetch(path, {method: method || 'GET', headers: h, body: body ? JSON.stringify(body) : undefined});
	var t = await r.text();
	var d = {};
	try{ d = t ? JSON.parse(t) : {}; }catch(_){ d = {raw: t}; }
	if(!r.ok){ throw new Error(d.error || ('HTTP ' + r.status)); }
	return d;
}

function hashBadge(sourceID, map){
	var st = map ? (map[String(sourceID)] || map[sourceID]) : null;
	if(!st || !st.has_validation){ return '<span class="badge">-</span>'; }
	if(st.match){ return '<span class="badge ok">Valid</span>'; }
	return '<span class="badge warn">Mismatch</span>';
}

function hashActionButton(source, hashMap){
	var st = hashMap ? (hashMap[String(source.id)] || hashMap[source.id]) : null;
	var hasValidated = !!(st && st.has_validation && st.match);
	if(hasValidated){
		return '<button type="button" class="alt" onclick="revokeHashForPackage(' + esc(source.id) + ')"><i class="fa-solid fa-ban"></i> Revoke hash</button>';
	}
	return '<button type="button" onclick="validateHashForPackage(' + esc(source.id) + ')"><i class="fa-solid fa-shield-check"></i> Validate Winget hash</button>';
}

function publishActionButton(source, repoMap){
	var st = repoMap ? (repoMap[String(source.id)] || repoMap[source.id]) : null;
	var isPublished = !!(st && st.published);
	var label = isPublished ? 'Republish' : 'Publish';
	var icon = isPublished ? 'fa-rotate-right' : 'fa-cloud-arrow-up';
	return '<button type="button" class="subtle" onclick="publishPackageForSource(' + esc(source.id) + ')"><i class="fa-solid ' + icon + '"></i> ' + label + '</button>';
}

function repoBadge(sourceID, map){
	var st = map ? (map[String(sourceID)] || map[sourceID]) : null;
	if(!st || !st.published){ return '<span class="badge warn">No</span>'; }
	return '<span class="badge ok">Yes</span>';
}

function updateWingetStatusBadge(rawStatus, fromV, toV, errTxt){
	var el = document.getElementById('appWingetStatus');
	if(!el){return;}
	var s = String(rawStatus || '').toLowerCase();
	el.className = 'maj-status';
	if(s === 'up_to_date'){
		el.classList.add('ok');
		el.innerHTML = '<i class="fa-solid fa-check"></i> Up to date';
		return;
	}
	if(s === 'update_available'){
		el.classList.add('warn');
		var txt = 'Update available';
		if(fromV && toV){txt += ' ' + fromV + ' -> ' + toV;}
		el.innerHTML = '<i class="fa-solid fa-triangle-exclamation"></i> ' + esc(txt);
		return;
	}
	if(s === 'checking'){
		el.classList.add('progress');
		el.innerHTML = '<i class="fa-solid fa-rotate"></i> Verification in progress';
		return;
	}
	if(s === 'error'){
		el.classList.add('err');
		var e = String(errTxt || '').trim();
		el.innerHTML = '<i class="fa-solid fa-circle-exclamation"></i> ' + esc(e || 'Verification error');
		return;
	}
	el.innerHTML = '<i class="fa-solid fa-minus"></i> Not verified';
}

window.validateHashForPackage = async function(sourceID){
	try{
		if(!sourceID){return;}
		setStatus('Winget hash validation in progress...', true);
		await api('/sources/' + encodeURIComponent(String(sourceID)) + '/validate-hash-winget', 'POST', {});
		setStatus('Winget hash validated for package ' + sourceID + '.', true);
		await refreshPackages();
	}catch(e){
		outError(e);
	}
};

window.revokeHashForPackage = async function(sourceID){
	try{
		if(!sourceID){return;}
		setStatus('Hash revocation in progress...', true);
		await api('/sources/' + encodeURIComponent(String(sourceID)) + '/revoke-hash', 'POST', {});
		setStatus('Hash revoked. Package unpublished immediately.', true);
		await refreshPackages();
	}catch(e){
		outError(e);
	}
};

window.publishPackageForSource = async function(sourceID){
	try{
		if(!sourceID){return;}
		setStatus('Package publication in progress...', true);
		await api('/packages/' + encodeURIComponent(String(sourceID)) + '/publish', 'POST', {});
		setStatus('Package published.', true);
		await refreshPackages();
	}catch(e){
		outError(e);
	}
};

function renderPackages(d){
	var rows = document.getElementById('pkgRows');
	var info = document.getElementById('pkgInfo');
	if(!rows || !info){ return; }
	var src = (d && d.sources) || [];
	var hashMap = (d && d.hash_validations) || {};
	var repoMap = (d && d.winget_repo_status) || {};
	var publishedCount = Number((d && d.published_packages) || 0);
	info.textContent = 'Published packages: ' + publishedCount + ' / ' + src.length;
	rows.innerHTML = '';
	for(var i=0; i<src.length; i++){
		var s = src[i] || {};
		var tr = document.createElement('tr');
		tr.innerHTML = '<td>' + esc(s.id) + '</td>' +
			'<td>' + esc(s.provider_name || '') + '</td>' +
			'<td class="mono">' + esc(s.identifier || '') + '</td>' +
			'<td>' + esc(s.version || '') + '</td>' +
			'<td class="mono">' + (s.sha256 ? esc(s.sha256) : '-') + '</td>' +
			'<td>' + hashBadge(s.id, hashMap) + '</td>' +
			'<td>' + repoBadge(s.id, repoMap) + '</td>' +
			'<td>' + hashActionButton(s, hashMap) + ' ' + publishActionButton(s, repoMap) + '</td>';
		rows.appendChild(tr);
	}
	if(!src.length){
		var tr0 = document.createElement('tr');
		tr0.innerHTML = '<td colspan="8">No packages.</td>';
		rows.appendChild(tr0);
	}
}

window.goBack = function(){ window.location = '/ui/apps'; };

window.refreshPackages = async function(){
	try{
		var appID = String(document.getElementById('appID').value || '').trim();
		if(!appID){ return; }
		var d = await api('/app-packages/' + encodeURIComponent(appID), 'GET');
		renderPackages(d);
	}catch(e){ outError(e); }
};

window.saveSettings = async function(){
	try{
		var appID = String(document.getElementById('appID').value || '').trim();
		if(!appID){ throw new Error('missing app_id'); }
		setStatus('Enregistrement...', true);
		var payload = {
			winget_id: String(document.getElementById('wingetID').value || '').trim(),
			custom_icon_url: String(document.getElementById('customIconURL').value || '').trim(),
		};
		await api('/apps/' + encodeURIComponent(appID) + '/settings', 'POST', payload);
		setStatus('Settings saved.', true);
		await load();
		await refreshPackages();
	}catch(e){
		outError(e);
	}
};

async function load(){
	try{
		if(!token){ window.location = '/ui/login'; return; }
		var appID = q('app_id');
		if(!appID){ throw new Error('app_id missing in URL'); }
		setStatus('Loading...', true);
		var d = await api('/apps/' + encodeURIComponent(appID) + '/settings', 'GET');
		document.getElementById('appID').value = esc(d.app_id);
		document.getElementById('appName').value = esc(d.name);
		document.getElementById('appPublisher').value = esc(d.publisher);
		var status = esc(d.winget_status);
		var fromV = esc(d.winget_current);
		var toV = esc(d.winget_latest);
		updateWingetStatusBadge(status, fromV, toV, d.winget_error || '');
		document.getElementById('wingetID').value = esc(d.winget_id);
		document.getElementById('customIconURL').value = esc(d.custom_icon_url);
		setPreview(d.custom_icon_url, d.winget_icon_url);
		setStatus('', false);
	}catch(e){
		outError(e);
	}
}

document.getElementById('customIconURL').addEventListener('input', function(ev){
	setPreview(ev.target.value, '');
});

load().then(function(){
	refreshPackages();
}).catch(function(e){
	outError(e);
});
})();
</script>
</body>
</html>`
}

func homeDashboardPage() string {
	return "<!doctype html><html lang='en'><head><meta charset='utf-8'><meta name='viewport' content='width=device-width, initial-scale=1'><title>Home</title><link rel='stylesheet' href='https://cdnjs.cloudflare.com/ajax/libs/font-awesome/6.5.2/css/all.min.css' onerror='this.onerror=null;this.href=\"https://cdn.jsdelivr.net/npm/@fortawesome/fontawesome-free@6.5.2/css/all.min.css\"'><style>body{margin:0;font-family:Segoe UI,sans-serif;background:#f5f7fb}.wrap{max-width:1100px;margin:14px auto;padding:0 14px}.card{background:#fff;border:1px solid #d6deea;border-radius:12px;padding:14px}.kpi{margin-top:12px;display:block;text-decoration:none;color:#0f172a;border:1px solid #d6deea;border-radius:12px;background:#fff;padding:16px}.kpi:hover{border-color:#0078d4}.kpi .label{font-size:13px;color:#5e6b78}.kpi .value{font-size:28px;font-weight:700;line-height:1.2}.hint{font-size:12px;color:#5e6b78}</style></head><body>" + uiNavHeaderHTML("home") + "<main class='wrap'><section class='card'><h2>Home</h2><p>Quick view of your catalog.</p><a class='kpi' href='/ui/apps'><div class='label'>Namebre de packages</div><div class='value' id='pkgCount'>-</div><div class='hint'>Click to open the list of packaged apps.</div></a></section></main>" + uiNavSessionScript() + "<script>(async function(){var token=sessionStorage.getItem('ap_token')||'';var countEl=document.getElementById('pkgCount');if(!countEl){return;}try{var h={'Content-Type':'application/json'};if(token){h.Authorization='Bearer '+token;}var r=await fetch('/apps/catalog',{headers:h});if(!r.ok){countEl.textContent='-';return;}var d=await r.json();var items=(d&&d.items)||[];var total=0;for(var i=0;i<items.length;i++){var n=Number(items[i].source_count||0);if(!isNaN(n)){total+=n;}}countEl.textContent=String(total);}catch(_){countEl.textContent='-';}})();</script></body></html>"
}

func injectBuildsDownloadEnhancement(page string) string {
	if strings.Contains(page, "downloadJobPackage") {
		return page
	}
	script := `<script>(function(){
window.downloadJobPackage = async function(id){
	if(!id){return;}
	try{
		var token = sessionStorage.getItem('ap_token')||'';
		if(!token){
			alert('Session expired: please sign in again.');
			return;
		}
		var res = await fetch('/builds/jobs/' + encodeURIComponent(id) + '/download', {
			method:'GET',
			headers:{'Authorization':'Bearer '+token}
		});
		if(!res.ok){
			var txt = await res.text();
			throw new Error(txt || ('HTTP '+res.status));
		}
		var blob = await res.blob();
		var cd = res.headers.get('Content-Disposition') || '';
		var m = /filename="?([^";]+)"?/i.exec(cd);
		var fileName = (m && m[1]) ? m[1] : ('package-' + id + '.bin');
		var url = URL.createObjectURL(blob);
		var a = document.createElement('a');
		a.href = url;
		a.download = fileName;
		document.body.appendChild(a);
		a.click();
		a.remove();
		URL.revokeObjectURL(url);
	}catch(e){
		if(typeof out==='function'){ out(e && e.message ? e.message : e); }
		alert('Download failed: ' + (e && e.message ? e.message : e));
	}
};
function addDownloadButtons(items){
	var body = document.getElementById('rows');
	if(!body || !items || !items.length){return;}
	var rowEls = body.querySelectorAll('tr');
	for(var i=0;i<items.length && i<rowEls.length;i++){
		var it = items[i] || {};
		if(!(it.status === 'done' && it.result && it.result.package_path)){continue;}
		var actionCell = rowEls[i].lastElementChild;
		if(!actionCell || actionCell.querySelector('.dl-btn')){continue;}
		var btn = document.createElement('button');
		btn.className = 'dl-btn';
		btn.title = 'Download package';
		btn.setAttribute('aria-label','Download package');
		btn.style.display = 'inline-flex';
		btn.style.alignItems = 'center';
		btn.style.justifyContent = 'center';
		btn.style.width = '34px';
		btn.style.height = '34px';
		btn.style.padding = '0';
		btn.style.borderRadius = '8px';
		btn.style.border = '1px solid #1d4ed8';
		btn.style.background = '#1d4ed8';
		btn.style.color = '#fff';
		btn.style.verticalAlign = 'middle';
		btn.innerHTML = '<i class="fa-solid fa-download" aria-hidden="true"></i>';
		btn.style.marginLeft = '6px';
		btn.onclick = (function(jobID){
			return function(){ window.downloadJobPackage(jobID); };
		})(it.id);
		actionCell.appendChild(btn);
	}
}

function restyleLogButtons(items){
	var body = document.getElementById('rows');
	if(!body || !items || !items.length){return;}
	var rowEls = body.querySelectorAll('tr');
	for(var i=0;i<items.length && i<rowEls.length;i++){
		var actionCell = rowEls[i].lastElementChild;
		if(!actionCell){continue;}
		var btn = actionCell.querySelector('button');
		if(!btn){continue;}
		btn.setAttribute('title','View logs');
		btn.setAttribute('aria-label','View logs');
		btn.style.display = 'inline-flex';
		btn.style.alignItems = 'center';
		btn.style.justifyContent = 'center';
		btn.style.width = '34px';
		btn.style.height = '34px';
		btn.style.padding = '0';
		btn.style.margin = '0';
		btn.style.borderRadius = '8px';
		btn.style.border = '1px solid #334155';
		btn.style.background = '#334155';
		btn.style.color = '#fff';
		btn.style.verticalAlign = 'middle';
		btn.innerHTML = '<i class="fa-solid fa-scroll" aria-hidden="true"></i>';
	}
}
var prevRender = window.render;
if(typeof prevRender === 'function'){
	window.render = function(items){
		prevRender(items);
		restyleLogButtons(items || window.lastItems || []);
		addDownloadButtons(items || window.lastItems || []);
	};
}
})();</script>`
	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectAppsPublicationStatusEnhancement(page string) string {
	if strings.Contains(page, "decorateWingetPublicationStatus") {
		return page
	}

	script := `<script>(function(){
function ensurePublicationColumn(){
	var body = document.getElementById('appsBody');
	if(!body){return -1;}
	var table = body.closest('table');
	if(!table){return -1;}
	var headRow = table.querySelector('thead tr');
	if(!headRow){return -1;}

	var head = headRow.querySelector('.wg-pub-head');
	if(!head){
		head = document.createElement('th');
		head.className = 'wg-pub-head';
		head.textContent = 'Published';
		if(headRow.children.length > 0){
			headRow.insertBefore(head, headRow.children[headRow.children.length-1]);
		}else{
			headRow.appendChild(head);
		}
	}

	for(var i=0;i<headRow.children.length;i++){
		if(headRow.children[i].classList && headRow.children[i].classList.contains('wg-pub-head')){
			return i;
		}
	}
	return -1;
}

function decorateWingetPublicationStatus(items){
	var body = document.getElementById('appsBody');
	if(!body || !items || !items.length){return;}
	var publicationColumnIndex = ensurePublicationColumn();
	if(publicationColumnIndex < 0){return;}
	var rows = body.querySelectorAll('tr');
	for(var i=0;i<items.length && i<rows.length;i++){
		var it = items[i] || {};
		var row = rows[i];
		if(!row || !row.children){continue;}

		var publicationCell = row.querySelector('.wg-pub-cell');
		if(!publicationCell){
			publicationCell = document.createElement('td');
			publicationCell.className = 'wg-pub-cell';
			if(row.children.length > publicationColumnIndex){
				row.insertBefore(publicationCell, row.children[publicationColumnIndex]);
			}else{
				row.appendChild(publicationCell);
			}
		}

		publicationCell.innerHTML = '';
		if(!it.source_count || Number(it.source_count) === 0){
			publicationCell.textContent = '-';
			continue;
		}

		var badge = document.createElement('span');
		badge.className = 'wg-pub-badge';
		badge.style.padding = '1px 6px';
		badge.style.borderRadius = '10px';
		badge.style.fontSize = '11px';
		badge.style.border = '1px solid #cbd5e1';

		if(it.winget_published){
			badge.textContent = 'Yes';
			badge.style.background = '#e8f5e9';
			badge.style.color = '#1f6b23';
			badge.title = 'At least one package for this application is published in the local Winget source';
		}else{
			badge.textContent = 'No';
			badge.style.background = '#fff4e5';
			badge.style.color = '#92400e';
			badge.title = 'No package for this application is published in the local Winget source';
		}

		publicationCell.appendChild(badge);
	}
}

var prevRenderApps2 = window.renderApps;
if(typeof prevRenderApps2 === 'function'){
	window.renderApps = function(items){
		prevRenderApps2(items);
		decorateWingetPublicationStatus(items || []);
	};
}
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectAppsPackagePublicationEnhancement(page string) string {
	if strings.Contains(page, "publishWingetPackage") {
		return page
	}

	script := `<script>(function(){
function esc(s){
	return String(s==null?'':s)
		.replace(/&/g,'&amp;')
		.replace(/</g,'&lt;')
		.replace(/>/g,'&gt;')
		.replace(/\"/g,'&quot;')
		.replace(/'/g,'&#39;');
}

function hashStatus(sourceID,map){
	var st=(map&&((map[String(sourceID)]||map[sourceID])))||null;
	if(!st||!st.has_validation){return 'Not validated';}
	return st.match?'Valid':'Mismatch';
}

function repoBadge(status){
	if(!status){
		return '<span style="display:inline-block;padding:1px 6px;border-radius:10px;border:1px solid #cbd5e1;background:#fff4e5;color:#92400e;font-size:11px;">No</span>';
	}
	if(status.published){
		var v = status.repo_version ? ' '+esc(status.repo_version) : '';
		return '<span style="display:inline-block;padding:1px 6px;border-radius:10px;border:1px solid #cbd5e1;background:#e8f5e9;color:#1f6b23;font-size:11px;">Yes'+v+'</span>';
	}
	return '<span style="display:inline-block;padding:1px 6px;border-radius:10px;border:1px solid #cbd5e1;background:#fff4e5;color:#92400e;font-size:11px;">No</span>';
}

window.publishWingetPackage = async function(sourceID, appID){
	try{
		if(!sourceID){return;}
		if(typeof out === 'function'){ out('Package publication in progress...'); }
		var d = await api('/packages/' + sourceID + '/publish','POST',{});
		if(typeof out === 'function'){ out(d); }
		if(appID && typeof showPackages === 'function'){ await showPackages(appID); }
		if(typeof loadCatalog === 'function'){ await loadCatalog(); }
	}catch(e){
		if(typeof out === 'function'){ out(e && e.message ? e.message : e); }
	}
};

window.showPackages = async function(appID){
	try{
		var d = await api('/app-packages/' + appID);
		var src = d.sources || [];
		var ver = d.versions || [];
		var hashMap = d.hash_validations || {};
		var repoMap = d.winget_repo_status || {};
		var appName = d.application && d.application.name ? d.application.name : ('App #' + appID);
		var publishedCount = Number(d.published_packages || 0);
		var h = '<h4>' + esc(appName) + '</h4>';
		h += '<p>Published packages in repository: <strong>' + publishedCount + '</strong> / ' + src.length + '</p>';
		h += '<table><thead><tr><th>Package ID</th><th>Provider</th><th>Identifier</th><th>Version</th><th>SHA256</th><th>Hash status</th><th>Repository status</th><th>Action</th></tr></thead><tbody>';
		for(var i=0;i<src.length;i++){
			var s = src[i] || {};
			var sha = s.sha256 || '';
			var repoStatus = repoMap[String(s.id)] || repoMap[s.id] || null;
			h += '<tr>' +
				'<td>' + esc(s.id) + '</td>' +
				'<td>' + esc(s.provider_name || '') + '</td>' +
				'<td>' + esc(s.identifier || '') + '</td>' +
				'<td>' + esc(s.version || '') + '</td>' +
				'<td class="mono">' + (sha ? esc(sha) : '-') + '</td>' +
				'<td>' + hashStatus(s.id, hashMap) + '</td>' +
				'<td>' + repoBadge(repoStatus) + '</td>' +
				'<td>' +
					'<button onclick="validateHash(' + s.id + ',' + appID + ',\'' + esc(sha).replace(/'/g,'&#39;') + '\')">Validate hash</button> ' +
					'<button class="alt" onclick="publishWingetPackage(' + s.id + ',' + appID + ')">Publish</button> ' +
					'<button class="warn" onclick="deletePackage(' + s.id + ',' + appID + ')">Delete package</button>' +
				'</td>' +
			'</tr>';
		}
		if(!src.length){
			h += '<tr><td colspan="8">No packages.</td></tr>';
		}
		h += '</tbody></table>';
		h += '<p>Versions: ' + (ver.map(function(v){ return v.version; }).join(', ') || '-') + '</p>';
		pkgZone.innerHTML = h;
		if(typeof out === 'function'){ out(d); }
	}catch(e){
		if(typeof out === 'function'){ out(e && e.message ? e.message : e); }
	}
};
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectAppsIconEnhancement(page string) string {
	if strings.Contains(page, "applyWingetIcons") {
		return page
	}

	script := `<script>(function(){
function fallbackIcon(name){
	return 'https://www.google.com/s2/favicons?sz=32&domain=' + encodeURIComponent((name||'app').replace(/\s+/g,'') + '.com');
}

function applyWingetIcons(items){
	var body = document.getElementById('appsBody');
	if(!body || !items || !items.length){return;}
	var rows = body.querySelectorAll('tr');
	for(var i=0;i<items.length && i<rows.length;i++){
		var it = items[i] || {};
		var row = rows[i];
		if(!row){continue;}
		var img = row.querySelector('td img');
		if(!img){continue;}
		var icon = (it.custom_icon_url || '').trim();
		if(!icon){
			icon = (it.winget_icon_url || '').trim();
		}
		if(!icon){continue;}
		img.onerror = (function(appName){
			return function(){
				this.onerror = null;
				this.src = fallbackIcon(appName);
			};
		})(it.name || 'app');
		img.src = icon;
	}
}

var prevRenderApps3 = window.renderApps;
if(typeof prevRenderApps3 === 'function'){
	window.renderApps = function(items){
		prevRenderApps3(items);
		applyWingetIcons(items || []);
	};
}
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectAppsAutoRefreshAndDataTableEnhancement(page string) string {
	if strings.Contains(page, "appsAutoRefreshAndDataTableEnhancement") {
		return page
	}

	script := `<script id='appsAutoRefreshAndDataTableEnhancement'>(function(){
var refreshTimer = null;
var wingetCheckTimer = null;
var scriptsReady = false;
	var checkBannerTimer = null;

	function ensureCheckBanner(){
		var el = document.getElementById('appsWingetCheckBanner');
		if(el){return el;}
		el = document.createElement('div');
		el.id = 'appsWingetCheckBanner';
		el.style.display = 'none';
		el.style.margin = '8px 0';
		el.style.padding = '8px 10px';
		el.style.border = '1px solid #93c5fd';
		el.style.background = '#eff6ff';
		el.style.color = '#1e3a8a';
		el.style.borderRadius = '8px';
		var target = document.querySelector('main .card h2');
		if(target && target.parentElement){
			target.parentElement.insertBefore(el, target.nextSibling);
		}
		return el;
	}

	function setCheckBanner(message, visible){
		var el = ensureCheckBanner();
		if(!el){return;}
		el.textContent = message || '';
		el.style.display = visible ? 'block' : 'none';
	}

	function setCheckButtonState(running){
		var btns = document.querySelectorAll("button[onclick*='triggerWingetCheck']");
		for(var i=0;i<btns.length;i++){
			var b = btns[i];
			if(!b){continue;}
			if(!b.dataset.origText){b.dataset.origText = b.textContent || 'Check for updates';}
			b.disabled = !!running;
			b.textContent = running ? 'Update check in progress...' : b.dataset.origText;
		}
	}

	function wireWingetStatusRenderer(){
		if(typeof window.wingetStatus !== 'function'){return;}
		if(window.__appsWingetStatusOverridden){return;}
		window.__appsWingetStatusOverridden = true;
		window.wingetStatus = function(it){
			if(!it || !it.winget_id){ return '-'; }
			var s = String(it.winget_status || '').toLowerCase();
			if(s === 'checking'){
				return '<span title="Verification in progress" style="color:#1d4ed8;font-weight:600">... verification ...</span>';
			}
			if(s === 'up_to_date'){
				return '<span title="Up to date" style="color:#166534;font-weight:600">✓ Up to date</span>';
			}
			if(s === 'update_available'){
				var fromV = String(it.winget_current_version || '').trim();
				var toV = String(it.winget_latest_version || '').trim();
				var tip = 'Update available';
				if(toV && fromV){ tip = 'New release: ' + toV + ' (current: ' + fromV + ')'; }
				else if(toV){ tip = 'New release: ' + toV; }
				return '<span title="' + tip.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;') + '" style="color:#9a3412;font-weight:600">▲ Update available</span>';
			}
			if(s === 'error'){
				var err = String(it.winget_error || '').trim();
				var escErr = err.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');
				return '<span title="' + (escErr || 'Verification error') + '" style="color:#b91c1c;font-weight:600">✗ Error</span>';
			}
			return '<span title="Unknown status" style="color:#475569">-</span>';
		};
	}

function scheduleCatalogRefresh(delayMs){
	if(typeof loadCatalog !== 'function'){return;}
	if(refreshTimer){ window.clearTimeout(refreshTimer); }
	refreshTimer = window.setTimeout(function(){
		loadCatalog().catch(function(){});
	}, typeof delayMs === 'number' ? delayMs : 250);
}

function methodOf(m){
	return String(m||'GET').toUpperCase();
}

function shouldRefreshPath(path, method){
	if(methodOf(method) === 'GET'){return false;}
	var p = String(path||'');
	if(p.indexOf('/apps/catalog') === 0){return false;}
	if(p.indexOf('/apps/winget/check') === 0){return false;}
	if(/^\/(apps|app-packages|packages|sources)\b/.test(p)){return true;}
	return false;
}

function wireAPIRefreshHook(){
	if(typeof window.api !== 'function' || window.__appsApiRefreshHooked){return;}
	window.__appsApiRefreshHooked = true;
	var prevApi = window.api;
	window.api = async function(path, method, body){
		var result = await prevApi(path, method, body);
		if(shouldRefreshPath(path, method)){
			scheduleCatalogRefresh(300);
		}
		return result;
	};
}

function stopWingetCheckPolling(){
	if(wingetCheckTimer){
		window.clearInterval(wingetCheckTimer);
		wingetCheckTimer = null;
	}
}

async function pollWingetCheckAndRefresh(){
	try{
		if(typeof api !== 'function'){return;}
		var status = await api('/apps/winget/check','GET');
		scheduleCatalogRefresh(0);
		if(status && status.running){
			var done = Number(status.processed || 0);
			var total = Number(status.total || 0);
			var pct = Number(status.percent || 0);
			setCheckBanner('Update check in progress: ' + done + '/' + total + ' (' + pct + '%)', true);
			setCheckButtonState(true);
		}else{
			setCheckButtonState(false);
			if(status && status.finished_at){
				setCheckBanner('Update check completed. List refresh done.', true);
				if(checkBannerTimer){window.clearTimeout(checkBannerTimer);}
				checkBannerTimer = window.setTimeout(function(){ setCheckBanner('', false); }, 4500);
			}else{
				setCheckBanner('', false);
			}
			stopWingetCheckPolling();
		}
	}catch(_){
		setCheckButtonState(false);
		stopWingetCheckPolling();
	}
}

function startWingetCheckPolling(){
	stopWingetCheckPolling();
	wingetCheckTimer = window.setInterval(function(){
		pollWingetCheckAndRefresh();
	}, 4000);
	pollWingetCheckAndRefresh();
}

function wireTriggerWingetCheck(){
	if(typeof window.triggerWingetCheck !== 'function' || window.__appsTriggerWingetCheckWrapped){return;}
	window.__appsTriggerWingetCheckWrapped = true;
	var prev = window.triggerWingetCheck;
	window.triggerWingetCheck = async function(){
		setCheckBanner('Starting update check...', true);
		setCheckButtonState(true);
		var res = await prev();
		startWingetCheckPolling();
		return res;
	};
}

function ensureDataTableAssets(){
	if(document.getElementById('apps-dt-css')){return;}
	var css = document.createElement('link');
	css.id = 'apps-dt-css';
	css.rel = 'stylesheet';
	css.href = 'https://cdn.datatables.net/1.13.8/css/jquery.dataTables.min.css';
	document.head.appendChild(css);

	var style = document.createElement('style');
	style.textContent = '.dataTables_wrapper{margin-top:8px}.dataTables_wrapper .dataTables_filter input{border:1px solid #c8d2df;border-radius:8px;padding:6px 8px}.dataTables_wrapper .dataTables_length select{border:1px solid #c8d2df;border-radius:8px;padding:4px 6px}';
	document.head.appendChild(style);
}

function loadScript(src){
	return new Promise(function(resolve, reject){
		var s = document.createElement('script');
		s.src = src;
		s.async = true;
		s.onload = function(){ resolve(); };
		s.onerror = function(){ reject(new Error('failed '+src)); };
		document.head.appendChild(s);
	});
}

async function ensureDataTableScripts(){
	if(scriptsReady){return true;}
	if(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable){
		scriptsReady = true;
		return true;
	}
	try{
		if(!window.jQuery){
			await loadScript('https://code.jquery.com/jquery-3.7.1.min.js');
		}
		if(!(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable)){
			await loadScript('https://cdn.datatables.net/1.13.8/js/jquery.dataTables.min.js');
		}
		scriptsReady = !!(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable);
		return scriptsReady;
	}catch(_){
		return false;
	}
}

function initAppsDataTable(){
	if(!(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable)){return;}
	var table = document.querySelector('main .card table');
	if(!table){return;}
	var headers = table.querySelectorAll('thead th');
	if(headers && headers.length){
		headers[headers.length-1].textContent = '';
	}
	var $ = window.jQuery;
	if($.fn.DataTable.isDataTable(table)){
		$(table).DataTable().destroy();
	}
	function escHtml(v){
		return String(v==null?'':v)
			.replace(/&/g,'&amp;')
			.replace(/</g,'&lt;')
			.replace(/>/g,'&gt;')
			.replace(/\"/g,'&quot;')
			.replace(/'/g,'&#39;');
	}
	function iconUrl(name){
		return 'https://www.google.com/s2/favicons?sz=32&domain='+encodeURIComponent((name||'app').replace(/\s+/g,'')+'.com');
	}
	function iconHTML(it){
		var name = it && it.name ? String(it.name) : 'app';
		var fallback = iconUrl(name);
		var src = '';
		if(it && it.custom_icon_url){ src = String(it.custom_icon_url).trim(); }
		if(!src && it && it.winget_icon_url){ src = String(it.winget_icon_url).trim(); }
		if(!src){ src = fallback; }
		return '<img src="'+escHtml(src)+'" width="18" height="18" onerror="this.onerror=null;this.src=\''+fallback.replace(/'/g,'&#39;')+'\'">';
	}
	function versionsHTML(arr){
		var list = Array.isArray(arr) ? arr : [];
		if(!list.length){return '-';}
		var out = '';
		for(var i=0;i<list.length;i++){
			out += '<span class="badge">' + escHtml(list[i]) + '</span>';
		}
		return out;
	}
	function publishedHTML(it){
		var count = Number(it && it.source_count || 0);
		if(!count){ return '-'; }
		var yes = !!(it && it.winget_published);
		var txt = yes ? 'Yes' : 'No';
		var bg = yes ? '#e8f5e9' : '#fff4e5';
		var fg = yes ? '#1f6b23' : '#92400e';
		var tip = yes
			? 'At least one package for this application is published in the local Winget source'
			: 'No package for this application is published in the local Winget source';
		return '<span title="'+escHtml(tip)+'" style="display:inline-block;padding:1px 6px;border-radius:10px;border:1px solid #cbd5e1;background:'+bg+';color:'+fg+';font-size:11px">'+txt+'</span>';
	}
	function publishedSortValue(it){
		var count = Number(it && it.source_count || 0);
		if(!count){ return 0; }
		return (it && it.winget_published) ? 2 : 1;
	}
	function actionsHTML(it){
		var appID = Number(it && it.app_id || 0);
		if(!appID){return '-';}
		var editHref = '/ui/apps/edit?app_id=' + encodeURIComponent(String(appID));
		return '<a href="'+editHref+'" title="Application edit" aria-label="Edit application" role="button" draggable="false" style="display:inline-flex;align-items:center;justify-content:center;width:34px;height:34px;padding:0;margin:0 4px 0 0;border-radius:8px;border:1px solid #334155;background:#334155;color:#fff;text-decoration:none;vertical-align:middle"><i class="fa-solid fa-pen" aria-hidden="true"></i></a>' +
			'<button type="button" class="warn" onclick="deleteApp('+appID+')" title="Delete (trash)" aria-label="Delete" style="display:inline-flex;align-items:center;justify-content:center;width:34px;height:34px;padding:0;margin:0;border-radius:8px;border:1px solid #8a5a00;background:#8a5a00;color:#fff;vertical-align:middle"><i class="fa-solid fa-trash" aria-hidden="true"></i></button>';
	}
	window.__appsDataTable = $(table).DataTable({
		processing: true,
		paging: true,
		pageLength: 25,
		autoWidth: false,
		order: [],
		ajax: function(_req, callback){
			(function(){
				var p = (typeof api === 'function') ? api('/apps/catalog','GET') : Promise.resolve({items:[]});
				p.then(function(d){
					var items = (d && d.items) ? d.items : [];
					var rows = items.map(function(it){
						return {
							icon: iconHTML(it),
							application: escHtml(it.name || ''),
							publisher: escHtml(it.publisher || ''),
							versions: versionsHTML(it.versions),
							published: publishedHTML(it),
							published_sort: publishedSortValue(it),
							winget: (it && it.winget_id) ? '<span class="mono">'+escHtml(it.winget_id)+'</span>' : '<span style="color:#9a3412">Not linked</span>',
							status: (typeof window.wingetStatus === 'function') ? window.wingetStatus(it) : '-',
							actions: actionsHTML(it)
						};
					});
					callback({data: rows});
				}).catch(function(e){
					if(typeof out === 'function'){ out(e && e.message ? e.message : e); }
					callback({data: []});
				});
			})();
		},
		columns: [
			{data:'icon', orderable:false, searchable:false},
			{data:'application'},
			{data:'publisher'},
			{data:'versions', orderable:false, searchable:false},
			{data:'published', orderable:true, searchable:false},
			{data:'winget', orderable:false, searchable:false},
			{data:'status', orderable:false, searchable:false},
			{data:'actions', orderable:false, searchable:false}
		],
		columnDefs: [
			{ targets: [0,3,5,6,7], render: function(data){ return data; } },
			{ targets: 4, render: function(data, type, row){ if(type === 'sort' || type === 'type'){ return row && typeof row.published_sort !== 'undefined' ? row.published_sort : 0; } return data; } }
		],
		language: {
			search: 'Filter:',
			lengthMenu: '_MENU_ rows',
			info: 'Showing _START_ to _END_ of _TOTAL_',
			processing: 'Loading apps...',
			infoEmpty: 'No applications',
			zeroRecords: 'No results'
		}
	});
	}

function wireRenderAppsDataTable(){
	if(window.__appsLoadCatalogHooked){return;}
	window.__appsLoadCatalogHooked = true;
	var prevLoadCatalog = (typeof window.loadCatalog === 'function') ? window.loadCatalog : null;
	window.loadCatalog = async function(){
		if(window.__appsDataTable && window.__appsDataTable.ajax){
			window.__appsDataTable.ajax.reload(null, false);
			return;
		}
		if(prevLoadCatalog){
			return prevLoadCatalog();
		}
	};
}

async function boot(){
	wireAPIRefreshHook();
	wireTriggerWingetCheck();
	wireWingetStatusRenderer();
	ensureDataTableAssets();
	await ensureDataTableScripts();
	wireRenderAppsDataTable();
	initAppsDataTable();
	scheduleCatalogRefresh(0);
	if(typeof api === 'function'){
		try{
			var status = await api('/apps/winget/check','GET');
			if(status && status.running){
				startWingetCheckPolling();
			}
		}catch(_){ }
	}
}

boot().catch(function(){});
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectAppsAppEditUXEnhancement(page string) string {
	if strings.Contains(page, "appsAppEditUXEnhancement") {
		return page
	}

	script := `<script id='appsAppEditUXEnhancement'>(function(){
function esc(s){
	return String(s==null?'':s)
		.replace(/&/g,'&amp;')
		.replace(/</g,'&lt;')
		.replace(/>/g,'&gt;')
		.replace(/"/g,'&quot;')
		.replace(/'/g,'&#39;');
}

function appEditHref(appID){
	return '/ui/apps/edit?app_id=' + encodeURIComponent(String(appID||''));
}

function stripLegacyPackagesPanel(){
	var pkgZone = document.getElementById('pkgZone');
	if(!pkgZone){return;}
	var pkgCard = pkgZone.closest('.card');
	if(pkgCard){ pkgCard.remove(); }
}

function styleIconAction(el, bg, border){
	if(!el){return;}
	el.style.display = 'inline-flex';
	el.style.alignItems = 'center';
	el.style.justifyContent = 'center';
	el.style.width = '34px';
	el.style.height = '34px';
	el.style.padding = '0';
	el.style.margin = '0 4px 0 0';
	el.style.borderRadius = '8px';
	el.style.border = '1px solid ' + border;
	el.style.background = bg;
	el.style.color = '#fff';
	el.style.textDecoration = 'none';
	el.style.cursor = 'pointer';
	el.style.verticalAlign = 'middle';
	if(el.tagName === 'BUTTON'){
		el.type = 'button';
	}
}

function applyAppEditUX(items){
	var body = document.getElementById('appsBody');
	if(!body || !items){return;}
	stripLegacyPackagesPanel();
	var table = body.closest('table');
	var sourceColIdx = -1;
	if(table){
		var headRow = table.querySelector('thead tr');
		if(headRow){
			for(var h=0; h<headRow.children.length; h++){
				var label = String((headRow.children[h].textContent||'')).trim().toLowerCase();
				if(label === 'sources'){
					sourceColIdx = h;
					break;
				}
			}
			if(sourceColIdx >= 0 && headRow.children[sourceColIdx]){
				headRow.removeChild(headRow.children[sourceColIdx]);
			}
			if(headRow.children.length){
				headRow.children[headRow.children.length-1].textContent = '';
			}
		}
	}
	var rows = body.querySelectorAll('tr');
	for(var i=0;i<rows.length && i<items.length;i++){
		var row = rows[i];
		var it = items[i] || {};
		if(!row || !it || !it.app_id){continue;}

		if(sourceColIdx >= 0 && row.children && row.children.length > sourceColIdx){
			row.removeChild(row.children[sourceColIdx]);
		}

		var idInput = row.querySelector('input[id^="wg-"]');
		if(idInput && idInput.parentElement){
			var idVal = String(it.winget_id || '').trim();
			if(idVal){
				idInput.parentElement.innerHTML = '<span class="mono">' + esc(idVal) + '</span>';
			}else{
				idInput.parentElement.innerHTML = '<span style="color:#9a3412">Not linked</span>';
			}
		}

		var actionCell = row.lastElementChild;
		if(!actionCell){continue;}

		var saveBtn = actionCell.querySelector("button[onclick*='saveWinget']");
		if(saveBtn){saveBtn.remove();}

		var pkgBtn = actionCell.querySelector("button[onclick*='showPackages']");
		if(pkgBtn){pkgBtn.remove();}

		var delBtn = actionCell.querySelector("button[onclick*='deleteApp']");
		if(delBtn){
			styleIconAction(delBtn, '#8a5a00', '#8a5a00');
			delBtn.title = 'Delete (trash)';
			delBtn.setAttribute('aria-label', 'Delete');
			delBtn.innerHTML = '<i class="fa-solid fa-trash" aria-hidden="true"></i>';
		}

		if(!actionCell.querySelector("a[data-role='app-edit-link']")){
			var a = document.createElement('a');
			a.href = appEditHref(it.app_id);
			a.setAttribute('data-role','app-edit-link');
			styleIconAction(a, '#334155', '#334155');
			a.title = 'Application edit';
			a.setAttribute('aria-label','Edit application');
			a.setAttribute('role','button');
			a.setAttribute('draggable','false');
			a.innerHTML = '<i class="fa-solid fa-pen" aria-hidden="true"></i>';
			actionCell.insertBefore(a, actionCell.firstChild);
		}

		var editLink = actionCell.querySelector("a[data-role='app-edit-link']");
		if(editLink){
			actionCell.insertBefore(editLink, actionCell.firstChild);
		}
		if(delBtn){
			actionCell.appendChild(delBtn);
		}
	}
}

if(typeof window.renderApps === 'function' && !window.__appsRenderWrappedForEditUX){
	window.__appsRenderWrappedForEditUX = true;
	var prevRenderApps = window.renderApps;
	window.renderApps = function(items){
		prevRenderApps(items);
		applyAppEditUX(items || []);
	};
}

stripLegacyPackagesPanel();
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}

func injectUsersManagementEnhancement(page string) string {
	if strings.Contains(page, "usersManagementEnhancement") {
		return page
	}

	script := `<script id='usersManagementEnhancement'>(function(){
const ROLE_KEYS = ['admin','it_packager','hash_validator'];
let dtReady = false;
let dtInstance = null;
let currentUsers = [];
let selectedUserID = 0;

function esc(v){
	return String(v==null?'':v)
		.replace(/&/g,'&amp;')
		.replace(/</g,'&lt;')
		.replace(/>/g,'&gt;')
		.replace(/"/g,'&quot;')
		.replace(/'/g,'&#39;');
}

function outSafe(v){
	if(typeof window.out === 'function'){
		window.out(v);
	}
}

async function apiSafe(path, method, body){
	if(typeof window.api === 'function'){
		return window.api(path, method, body);
	}
	const token = sessionStorage.getItem('ap_token')||'';
	const h = {'Content-Type':'application/json'};
	if(token){ h.Authorization = 'Bearer '+token; }
	const r = await fetch(path,{method:method||'GET',headers:h,body:body?JSON.stringify(body):undefined});
	const t = await r.text();
	let d = {};
	try{ d = t ? JSON.parse(t) : {}; }catch(_){ d = {raw:t}; }
	if(!r.ok){ throw new Error(d.error || ('HTTP '+r.status)); }
	return d;
}

function removeLegacyPanels(){
	var cards = document.querySelectorAll('main.wrap .card');
	for(var i=0;i<cards.length;i++){
		var title = (cards[i].querySelector('h2,h3')||{}).textContent || '';
		title = String(title).toLowerCase();
		if(title.indexOf('roles') >= 0 || title.indexOf('gestion utilisateurs') >= 0 || title.indexOf('user management') >= 0){
			cards[i].remove();
		}
	}
}

function roleBadge(role){
	return '<span style="display:inline-block;background:#e8f5e9;color:#1f6b23;border-radius:999px;padding:2px 7px;margin-right:4px;font-size:12px">'+esc(role)+'</span>';
}

function roleNames(u){
	const arr = Array.isArray(u && u.roles) ? u.roles : [];
	return arr.map(function(r){return r && r.name ? r.name : '';}).filter(Boolean);
}

function buildTableSection(){
	const wrap = document.querySelector('main.wrap');
	if(!wrap || document.getElementById('usersTableCard')){return;}
	const card = document.createElement('section');
	card.className = 'card';
	card.id = 'usersTableCard';
	card.innerHTML = '<h3>User list</h3>'+
		'<div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:8px">'+
		'<button id="usersRefreshBtn" type="button" title="Refresh" aria-label="Refresh" style="background:#2e7d32;border-color:#2e7d32;padding:7px 10px;border-radius:8px;display:inline-flex;align-items:center;justify-content:center;min-width:34px;line-height:1"><i class="fa-solid fa-rotate-right" aria-hidden="true"></i></button>'+
		'<button id="usersCreateBtn" type="button">New user</button>'+
		'</div>'+
		'<table id="usersTable"><thead><tr>'+
		'<th>ID</th><th>Username</th><th>Email</th><th>Display Name</th><th>Source</th><th>Roles</th><th>Active</th><th>Actions</th>'+
		'</tr></thead><tbody id="usersTableBody"></tbody></table>';
	wrap.appendChild(card);

	const createModal = document.createElement('div');
	createModal.id = 'userCreateModal';
	createModal.style.cssText = 'position:fixed;inset:0;background:rgba(15,23,42,.58);display:none;align-items:center;justify-content:center;z-index:1000';
	createModal.innerHTML = '<div style="width:min(760px,92vw);background:#fff;border:1px solid #d6deea;border-radius:12px;padding:14px">'+
		'<h3 style="margin-top:0">Create a user</h3>'+
		'<div style="display:grid;gap:8px;grid-template-columns:repeat(auto-fit,minmax(220px,1fr))">'+
		'<label>Username<input id="createUsername" placeholder="it.user"></label>'+
		'<label>Email<input id="createEmail" placeholder="it.user@contoso.com"></label>'+
		'<label>Display Name<input id="createDisplayName" placeholder="IT team"></label>'+
		'<label>Source<select id="createAuthSource"><option value="local">local</option><option value="samlv2">samlv2</option></select></label>'+
		'<label>External ID<input id="createExternalID" placeholder="john.doe@contoso.com"></label>'+
		'<label>Password<input id="createPassword" type="password" placeholder="Required for local"></label>'+
		'</div>'+
		'<div style="margin-top:10px">'+
		'<label><input type="checkbox" id="createRoleAdmin"> admin</label> ' +
		'<label><input type="checkbox" id="createRoleIT"> it_packager</label> ' +
		'<label><input type="checkbox" id="createRoleHash"> hash_validator</label>'+
		'</div>'+
		'<div style="display:flex;gap:8px;margin-top:12px"><button type="button" id="createUserSaveBtn">Create</button><button type="button" id="createUserCloseBtn" style="background:#47627d;border-color:#47627d">Close</button></div>'+
		'</div>';
	document.body.appendChild(createModal);

	const modal = document.createElement('div');
	modal.id = 'userEditModal';
	modal.style.cssText = 'position:fixed;inset:0;background:rgba(15,23,42,.58);display:none;align-items:center;justify-content:center;z-index:1000';
	modal.innerHTML = '<div style="width:min(640px,92vw);background:#fff;border:1px solid #d6deea;border-radius:12px;padding:14px">'+
		'<h3 style="margin-top:0">Edit user</h3>'+
		'<div id="userEditMeta" style="font-size:13px;color:#5e6b78;margin-bottom:10px"></div>'+
		'<div style="display:grid;gap:8px;grid-template-columns:repeat(auto-fit,minmax(220px,1fr))">'+
		'<label>Email<input id="editEmail" placeholder="it.user@contoso.com"></label>'+
		'<label>Source<select id="editAuthSource"><option value="local">local</option><option value="samlv2">samlv2</option></select></label>'+
		'<label>External ID<input id="editExternalID" placeholder="john.doe@contoso.com"></label>'+
		'<label><input type="checkbox" id="editIsActive"> Active account</label>'+
		'</div>'+
		'<div style="margin-top:10px">'+
		'<label><input type="checkbox" id="roleAdmin"> admin</label> ' +
		'<label><input type="checkbox" id="roleIT"> it_packager</label> ' +
		'<label><input type="checkbox" id="roleHash"> hash_validator</label>'+
		'</div>'+
		'<div style="display:flex;gap:8px;margin-top:12px"><button type="button" id="saveUserBtn">Save</button><button type="button" id="deleteUserBtn" style="background:#8a5a00;border-color:#8a5a00">Delete</button><button type="button" id="closeUserBtn" style="background:#47627d;border-color:#47627d">Close</button></div>'+
		'</div>';
	document.body.appendChild(modal);

	createModal.addEventListener('click', function(ev){ if(ev.target === createModal){ closeCreateModal(); } });
	modal.addEventListener('click', function(ev){ if(ev.target === modal){ closeModal(); } });
	document.getElementById('usersRefreshBtn').addEventListener('click', function(){ loadUsers().catch(function(e){ outSafe(e.message||e); }); });
	document.getElementById('usersCreateBtn').addEventListener('click', openCreateModal);
	document.getElementById('createUserCloseBtn').addEventListener('click', closeCreateModal);
	document.getElementById('createUserSaveBtn').addEventListener('click', function(){ createUserFromModal().catch(function(e){ outSafe(e.message||e); }); });
	document.getElementById('closeUserBtn').addEventListener('click', closeModal);
	document.getElementById('saveUserBtn').addEventListener('click', function(){ saveUserEdit().catch(function(e){ outSafe(e.message||e); }); });
	document.getElementById('deleteUserBtn').addEventListener('click', function(){ deleteSelectedUser().catch(function(e){ outSafe(e.message||e); }); });
}

function openCreateModal(){
	document.getElementById('createUsername').value='';
	document.getElementById('createEmail').value='';
	document.getElementById('createDisplayName').value='';
	document.getElementById('createAuthSource').value='local';
	document.getElementById('createExternalID').value='';
	document.getElementById('createPassword').value='';
	document.getElementById('createRoleAdmin').checked=false;
	document.getElementById('createRoleIT').checked=false;
	document.getElementById('createRoleHash').checked=false;
	const m = document.getElementById('userCreateModal');
	if(m){m.style.display='flex';}
}

function closeCreateModal(){
	const m = document.getElementById('userCreateModal');
	if(m){m.style.display='none';}
}

function closeModal(){
	selectedUserID = 0;
	const m = document.getElementById('userEditModal');
	if(m){m.style.display='none';}
}

function openModal(user){
	selectedUserID = Number(user && user.id || 0);
	const roles = roleNames(user);
	document.getElementById('userEditMeta').textContent = 'ID '+selectedUserID+' - '+(user.username||'');
	document.getElementById('editEmail').value = (user.email||'');
	document.getElementById('editAuthSource').value = (user.auth_source||'local');
	document.getElementById('editExternalID').value = (user.external_id||'');
	document.getElementById('editIsActive').checked = !!(user && user.is_active);
	document.getElementById('roleAdmin').checked = roles.indexOf('admin') >= 0;
	document.getElementById('roleIT').checked = roles.indexOf('it_packager') >= 0;
	document.getElementById('roleHash').checked = roles.indexOf('hash_validator') >= 0;
	const m = document.getElementById('userEditModal');
	if(m){m.style.display='flex';}
}

function tableData(items){
	return (items||[]).map(function(u){
		const roles = roleNames(u);
		return {
			id: Number(u.id||0),
			username: u.username||'',
			email: u.email||'',
			display_name: u.display_name||'',
			auth_source: u.auth_source||'local',
			roles_html: roles.length ? roles.map(roleBadge).join('') : '-',
			is_active: u.is_active ? 'Yes' : 'No',
			actions: '<button type="button" class="user-edit-btn" data-id="'+Number(u.id||0)+'">Edit</button>'
		};
	});
}

function initOrRefreshDataTable(items){
	if(!(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable)){
		const body = document.getElementById('usersTableBody');
		if(!body){return;}
		body.innerHTML = '';
		tableData(items).forEach(function(row){
			const tr = document.createElement('tr');
			tr.innerHTML = '<td>'+row.id+'</td><td>'+esc(row.username)+'</td><td>'+esc(row.email)+'</td><td>'+esc(row.display_name)+'</td><td>'+esc(row.auth_source)+'</td><td>'+row.roles_html+'</td><td>'+row.is_active+'</td><td>'+row.actions+'</td>';
			body.appendChild(tr);
		});
		body.querySelectorAll('.user-edit-btn').forEach(function(btn){
			btn.addEventListener('click', function(){
				const id = Number(btn.getAttribute('data-id')||0);
				const user = currentUsers.find(function(x){return Number(x.id||0)===id;});
				if(user){ openModal(user); }
			});
		});
		return;
	}
	const table = window.jQuery('#usersTable');
	if(!dtInstance){
		dtInstance = table.DataTable({
			data: tableData(items),
			columns: [
				{data:'id'},
				{data:'username'},
				{data:'email'},
				{data:'display_name'},
				{data:'auth_source'},
				{data:'roles_html'},
				{data:'is_active'},
				{data:'actions'}
			],
			columnDefs:[
				{targets:5, orderable:false, searchable:false},
				{targets:7, orderable:false, searchable:false}
			],
			pageLength: 25,
			autoWidth: false,
			language:{
				search:'Filter:',
				lengthMenu:'_MENU_ rows',
				info:'Showing _START_ to _END_ of _TOTAL_',
				infoEmpty:'No users',
				zeroRecords:'No results'
			}
		});
		window.jQuery('#usersTable tbody').on('click', '.user-edit-btn', function(){
			const id = Number(this.getAttribute('data-id')||0);
			const user = currentUsers.find(function(x){return Number(x.id||0)===id;});
			if(user){ openModal(user); }
		});
	}else{
		dtInstance.clear();
		dtInstance.rows.add(tableData(items));
		dtInstance.draw(false);
	}
}

function ensureDataTableAssets(){
	if(document.getElementById('users-dt-css')){return;}
	const css = document.createElement('link');
	css.id = 'users-dt-css';
	css.rel = 'stylesheet';
	css.href = 'https://cdn.datatables.net/1.13.8/css/jquery.dataTables.min.css';
	document.head.appendChild(css);

	const style = document.createElement('style');
	style.textContent = '.dataTables_wrapper{margin-top:8px}.dataTables_wrapper .dataTables_filter input{border:1px solid #c8d2df;border-radius:8px;padding:6px 8px}.dataTables_wrapper .dataTables_length select{border:1px solid #c8d2df;border-radius:8px;padding:4px 6px}';
	document.head.appendChild(style);
}

function loadScript(src){
	return new Promise(function(resolve, reject){
		const s = document.createElement('script');
		s.src = src;
		s.async = true;
		s.onload = function(){ resolve(); };
		s.onerror = function(){ reject(new Error('failed '+src)); };
		document.head.appendChild(s);
	});
}

async function ensureDataTableScripts(){
	if(dtReady){return true;}
	if(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable){
		dtReady = true;
		return true;
	}
	try{
		if(!window.jQuery){
			await loadScript('https://code.jquery.com/jquery-3.7.1.min.js');
		}
		if(!(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable)){
			await loadScript('https://cdn.datatables.net/1.13.8/js/jquery.dataTables.min.js');
		}
		dtReady = !!(window.jQuery && window.jQuery.fn && window.jQuery.fn.DataTable);
		return dtReady;
	}catch(_){
		return false;
	}
}

async function loadUsers(){
	const users = await apiSafe('/admin/users','GET');
	currentUsers = Array.isArray(users) ? users : [];
	initOrRefreshDataTable(currentUsers);
	return currentUsers;
}

async function saveUserEdit(){
	if(selectedUserID <= 0){return;}
	const email = (document.getElementById('editEmail').value || '').trim();
	const current = currentUsers.find(function(u){ return Number(u.id||0) === selectedUserID; });
	if(current && String(current.email||'').trim() !== email){
		outSafe('Email is read-only in this version. Recreate user to change email.');
	}
	const source = document.getElementById('editAuthSource').value || 'local';
	const externalID = (document.getElementById('editExternalID').value || '').trim();
	await apiSafe('/admin/users/auth-source','POST',{user_id:selectedUserID,auth_source:source,external_id:externalID});
	const isActive = !!document.getElementById('editIsActive').checked;
	await apiSafe('/admin/users/active','POST',{user_id:selectedUserID,is_active:isActive});

	const roleStates = {
		admin: !!document.getElementById('roleAdmin').checked,
		it_packager: !!document.getElementById('roleIT').checked,
		hash_validator: !!document.getElementById('roleHash').checked,
	};
	for(const roleName of ROLE_KEYS){
		await apiSafe('/admin/users/roles','POST',{user_id:selectedUserID,role:roleName,enabled:!!roleStates[roleName]});
	}
	outSafe({status:'updated', user_id:selectedUserID});
	closeModal();
	await loadUsers();
}

async function deleteSelectedUser(){
	if(selectedUserID <= 0){return;}
	const current = currentUsers.find(function(u){ return Number(u.id||0) === selectedUserID; });
	const label = current ? (current.username || ('#'+selectedUserID)) : ('#'+selectedUserID);
	if(!window.confirm('Confirm deletion of user '+label+'? This action is irreversible.')){
		return;
	}
	await apiSafe('/admin/users/delete','POST',{user_id:selectedUserID});
	outSafe({status:'deleted', user_id:selectedUserID});
	closeModal();
	await loadUsers();
}

async function createUserFromModal(){
	const username = (document.getElementById('createUsername').value||'').trim();
	const email = (document.getElementById('createEmail').value||'').trim();
	const displayName = (document.getElementById('createDisplayName').value||'').trim();
	const authSource = (document.getElementById('createAuthSource').value||'local').trim();
	const externalID = (document.getElementById('createExternalID').value||'').trim();
	const password = (document.getElementById('createPassword').value||'').trim();

	const created = await apiSafe('/admin/users','POST',{username:username,email:email,display_name:displayName,password:password,auth_source:authSource,external_id:externalID});
	const newID = Number((created && created.id) || 0);
	if(newID > 0){
		const roleStates = {
			admin: !!document.getElementById('createRoleAdmin').checked,
			it_packager: !!document.getElementById('createRoleIT').checked,
			hash_validator: !!document.getElementById('createRoleHash').checked,
		};
		for(const roleName of ROLE_KEYS){
			await apiSafe('/admin/users/roles','POST',{user_id:newID,role:roleName,enabled:!!roleStates[roleName]});
		}
	}
	outSafe({status:'created', id:newID});
	closeCreateModal();
	await loadUsers();
}

async function boot(){
	removeLegacyPanels();
	buildTableSection();
	ensureDataTableAssets();
	await ensureDataTableScripts();
	await loadUsers();
	if(typeof window.listUsers === 'function'){
		window.listUsers = function(){
			return loadUsers();
		};
	}
}

boot().catch(function(e){ outSafe(e && e.message ? e.message : e); });
})();</script>`

	return strings.Replace(page, "</body>", script+"</body>", 1)
}
