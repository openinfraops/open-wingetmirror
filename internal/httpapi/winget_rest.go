package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"intune-autopackager/internal/model"
	"intune-autopackager/internal/sources"
	"intune-autopackager/internal/storage"
)

type wingetAPIResponse[T any] struct {
	Type              string `json:"$type,omitempty"`
	Data              T      `json:"Data"`
	ContinuationToken string `json:"ContinuationToken,omitempty"`
}

type wingetInformation struct {
	Type                            string                 `json:"$type,omitempty"`
	SourceIdentifier                string                 `json:"SourceIdentifier"`
	ServerSupportedVersions         []string               `json:"ServerSupportedVersions"`
	SourceAgreements                wingetSourceAgreements `json:"SourceAgreements"`
	UnsupportedPackageMatchFields   []string               `json:"UnsupportedPackageMatchFields,omitempty"`
	RequiredPackageMatchFields      []string               `json:"RequiredPackageMatchFields,omitempty"`
	UnsupportedQueryParameters      []string               `json:"UnsupportedQueryParameters,omitempty"`
	RequiredQueryParameters         []string               `json:"RequiredQueryParameters,omitempty"`
	Authentication                  *wingetAuthentication  `json:"Authentication,omitempty"`
}

type wingetSourceAgreements struct {
	Type                 string                  `json:"$type,omitempty"`
	AgreementsIdentifier string                  `json:"AgreementsIdentifier"`
	Agreements           []wingetAgreementDetail `json:"Agreements"`
}

type wingetAgreementDetail struct {
	Type           string `json:"$type,omitempty"`
	AgreementLabel string `json:"AgreementLabel,omitempty"`
	Agreement      string `json:"Agreement,omitempty"`
	AgreementURL   string `json:"AgreementUrl,omitempty"`
}

type wingetAuthentication struct {
	AuthenticationType string `json:"AuthenticationType"`
}

type wingetSearchRequest struct {
	MaximumResults int `json:"MaximumResults"`
	FetchAllManifests bool `json:"FetchAllManifests"`
	Query struct {
		KeyWord string `json:"KeyWord"`
		MatchType string `json:"MatchType"`
	} `json:"Query"`
	Inclusions []wingetPackageMatchFilter `json:"Inclusions"`
	Filters []wingetPackageMatchFilter `json:"Filters"`
}

type wingetPackageMatchFilter struct {
	PackageMatchField string `json:"PackageMatchField"`
	RequestMatch struct {
		KeyWord string `json:"KeyWord"`
		MatchType string `json:"MatchType"`
	} `json:"RequestMatch"`
}

type wingetSearchResponse struct {
	PackageIdentifier string `json:"PackageIdentifier"`
	PackageName string `json:"PackageName"`
	Publisher string `json:"Publisher"`
	Versions []wingetSearchVersion `json:"Versions,omitempty"`
}

type wingetSearchVersion struct {
	PackageVersion string `json:"PackageVersion"`
	Channel string `json:"Channel,omitempty"`
}

type wingetPackageCore struct {
	PackageIdentifier string `json:"PackageIdentifier"`
}

type wingetPackageManifest struct {
	PackageIdentifier string `json:"PackageIdentifier"`
	Versions []wingetManifestVersion `json:"Versions"`
}

type wingetManifestVersion struct {
	PackageVersion string `json:"PackageVersion"`
	Channel string `json:"Channel,omitempty"`
	DefaultLocale wingetDefaultLocale `json:"DefaultLocale"`
	Installers []wingetInstaller `json:"Installers"`
}

type wingetDefaultLocale struct {
	PackageLocale string `json:"PackageLocale"`
	PackageName string `json:"PackageName"`
	Publisher string `json:"Publisher"`
	License string `json:"License"`
	ShortDescription string `json:"ShortDescription"`
}

type wingetInstaller struct {
	InstallerSha256 string `json:"InstallerSha256"`
	InstallerUrl string `json:"InstallerUrl"`
	Architecture string `json:"Architecture"`
	InstallerType string `json:"InstallerType"`
	InstallerSwitches *wingetInstallerSwitches `json:"InstallerSwitches,omitempty"`
}

type wingetInstallerSwitches struct {
	Silent string `json:"Silent,omitempty"`
	SilentWithProgress string `json:"SilentWithProgress,omitempty"`
}

func RunWingetREST(addr string, store *storage.SQLiteStore, stop <-chan struct{}) error {
	return runWingetREST(addr, store, "", "", stop)
}

func RunWingetRESTTLS(addr string, store *storage.SQLiteStore, certFile, keyFile string, stop <-chan struct{}) error {
	if strings.TrimSpace(certFile) == "" || strings.TrimSpace(keyFile) == "" {
		return fmt.Errorf("winget tls listener requires cert and key files")
	}
	return runWingetREST(addr, store, certFile, keyFile, stop)
}

func runWingetREST(addr string, store *storage.SQLiteStore, certFile, keyFile string, stop <-chan struct{}) error {
	mux := http.NewServeMux()
	registerWingetRESTRoutesWithRootAliases(mux, store)
	mux.Handle("/winget/mirror/", http.StripPrefix("/winget/mirror/", http.FileServer(http.Dir(sources.MirrorRootDir()))))

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           loggingMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if strings.TrimSpace(certFile) != "" && strings.TrimSpace(keyFile) != "" {
			errCh <- httpServer.ListenAndServeTLS(certFile, keyFile)
			return
		}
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

func registerWingetRESTRoutes(mux *http.ServeMux, store *storage.SQLiteStore) {
	registerWingetRESTRoutesInternal(mux, store, false)
}

func registerWingetRESTRoutesWithRootAliases(mux *http.ServeMux, store *storage.SQLiteStore) {
	registerWingetRESTRoutesInternal(mux, store, true)
}

func registerWingetRESTRoutesInternal(mux *http.ServeMux, store *storage.SQLiteStore, includeRootAliases bool) {
	h := &wingetRESTHandler{store: store}

	mux.HandleFunc("/api/information", h.handleInformation)
	mux.HandleFunc("/api/manifestSearch", h.handleManifestSearch)
	mux.HandleFunc("/api/packageManifests", h.handlePackageManifests)
	mux.HandleFunc("/api/packageManifests/", h.handlePackageManifestsByID)
	mux.HandleFunc("/api/packages", h.handlePackages)
	mux.HandleFunc("/api/packages/", h.handlePackagesByID)

	if includeRootAliases {
		mux.HandleFunc("/", h.handleInformation)
		mux.HandleFunc("/information", h.handleInformation)
		mux.HandleFunc("/manifestSearch", h.handleManifestSearch)
		mux.HandleFunc("/packageManifests", h.handlePackageManifests)
		mux.HandleFunc("/packageManifests/", h.handlePackageManifestsByID)
		mux.HandleFunc("/packages", h.handlePackages)
		mux.HandleFunc("/packages/", h.handlePackagesByID)
	}
}

type wingetRESTHandler struct {
	store *storage.SQLiteStore
}

func (h *wingetRESTHandler) managedIdentifierSet(ctx context.Context) (map[string]struct{}, error) {
	tracked, err := h.store.ListWingetTrackedApps(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(tracked))
	for _, t := range tracked {
		id := strings.TrimSpace(strings.ToLower(t.WingetID))
		if id == "" {
			continue
		}
		allowed[id] = struct{}{}
	}
	return allowed, nil
}

func filterManagedRepoItems(items []model.WingetRepoItem, allowed map[string]struct{}) []model.WingetRepoItem {
	if len(allowed) == 0 {
		return []model.WingetRepoItem{}
	}
	filtered := make([]model.WingetRepoItem, 0, len(items))
	for _, it := range items {
		if _, ok := allowed[strings.ToLower(strings.TrimSpace(it.Identifier))]; ok {
			filtered = append(filtered, it)
		}
	}
	return filtered
}

func (h *wingetRESTHandler) handleInformation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	info := wingetInformation{
		Type:                    "Microsoft.Marketplace.Storefront.StoreEdgeFD.BusinessLogic.Response.PackageMetadata.PackageMetadataData, StoreEdgeFD",
		SourceIdentifier:        "intune-autopackager-winget",
		ServerSupportedVersions: []string{"1.0.0", "1.1.0", "1.6.0"},
		SourceAgreements: wingetSourceAgreements{
			Type:                 "Microsoft.Marketplace.Storefront.StoreEdgeFD.BusinessLogic.Response.PackageMetadata.SourceAgreements, StoreEdgeFD",
			AgreementsIdentifier: "intune-autopackager-agreement-v1",
			Agreements: []wingetAgreementDetail{{
				Type:           "Microsoft.Marketplace.Storefront.StoreEdgeFD.BusinessLogic.Response.PackageManifest.AgreementDetail, StoreEdgeFD",
				AgreementLabel: "Usage Notice",
				AgreementURL:   "https://aka.ms/microsoft-store-terms-of-transaction",
			}},
		},
		RequiredQueryParameters:    []string{"market"},
		RequiredPackageMatchFields: []string{"market"},
	}
	writeWingetJSON(w, http.StatusOK, wingetAPIResponse[wingetInformation]{
		Type: "Microsoft.Marketplace.Storefront.StoreEdgeFD.BusinessLogic.Response.PackageMetadata.PackageMetadataResponse, StoreEdgeFD",
		Data: info,
	})
}

func (h *wingetRESTHandler) handleManifestSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req wingetSearchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
		return
	}

	q := strings.TrimSpace(req.Query.KeyWord)
	if q == "" {
		q = queryFromMatchFilters(req.Inclusions)
	}
	if q == "" {
		q = queryFromMatchFilters(req.Filters)
	}

	limit := req.MaximumResults
	if limit <= 0 || limit > 200 {
		limit = 100
	}

	items, err := h.store.ListWingetRepoItems(r.Context(), q, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	allowed, err := h.managedIdentifierSet(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	items = filterManagedRepoItems(items, allowed)

	results := make([]wingetSearchResponse, 0, len(items))
	for _, it := range items {
		results = append(results, wingetSearchResponse{
			PackageIdentifier: it.Identifier,
			PackageName:       nonEmpty(it.Name, it.Identifier),
			Publisher:         nonEmpty(it.Publisher, "Unknown Publisher"),
			Versions: []wingetSearchVersion{{
				PackageVersion: nonEmpty(it.Version, "0.0.0"),
				Channel:        "",
			}},
		})
	}

	writeWingetJSON(w, http.StatusOK, wingetAPIResponse[[]wingetSearchResponse]{Data: results})
}

func (h *wingetRESTHandler) handlePackageManifests(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	items, err := h.store.ListWingetRepoItems(r.Context(), "", limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	allowed, err := h.managedIdentifierSet(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	items = filterManagedRepoItems(items, allowed)

	if len(items) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	manifests := make([]wingetPackageManifest, 0, len(items))
	for _, it := range items {
		manifests = append(manifests, buildWingetManifestForRequest(r, it))
	}
	writeWingetJSON(w, http.StatusOK, wingetAPIResponse[[]wingetPackageManifest]{Data: manifests})
}

func (h *wingetRESTHandler) handlePackageManifestsByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	identifier := cleanTailID(r.URL.Path, "/api/packageManifests/", "/packageManifests/")
	if identifier == "" {
		http.NotFound(w, r)
		return
	}

	item, err := h.store.GetWingetRepoItem(r.Context(), identifier)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	allowed, err := h.managedIdentifierSet(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, ok := allowed[strings.ToLower(strings.TrimSpace(item.Identifier))]; !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	manifest := buildWingetManifestForRequest(r, item)
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if version != "" {
		filtered := make([]wingetManifestVersion, 0, 1)
		for _, v := range manifest.Versions {
			if strings.EqualFold(v.PackageVersion, version) {
				filtered = append(filtered, v)
			}
		}
		manifest.Versions = filtered
	}
	if len(manifest.Versions) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	writeWingetJSON(w, http.StatusOK, wingetAPIResponse[wingetPackageManifest]{Data: manifest})
}

func (h *wingetRESTHandler) handlePackages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	items, err := h.store.ListWingetRepoItems(r.Context(), "", 500)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	allowed, err := h.managedIdentifierSet(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	items = filterManagedRepoItems(items, allowed)

	if len(items) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pkgs := make([]wingetPackageCore, 0, len(items))
	for _, it := range items {
		pkgs = append(pkgs, wingetPackageCore{PackageIdentifier: it.Identifier})
	}
	writeWingetJSON(w, http.StatusOK, wingetAPIResponse[[]wingetPackageCore]{Data: pkgs})
}

func (h *wingetRESTHandler) handlePackagesByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	identifier := cleanTailID(r.URL.Path, "/api/packages/", "/packages/")
	if identifier == "" {
		http.NotFound(w, r)
		return
	}
	_, err := h.store.GetWingetRepoItem(r.Context(), identifier)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	allowed, err := h.managedIdentifierSet(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, ok := allowed[strings.ToLower(strings.TrimSpace(identifier))]; !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	writeWingetJSON(w, http.StatusOK, wingetAPIResponse[wingetPackageCore]{
		Data: wingetPackageCore{PackageIdentifier: identifier},
	})
}

func buildWingetManifestForRequest(r *http.Request, it model.WingetRepoItem) wingetPackageManifest {
	installerURL := resolveMirroredInstallerURL(r, it)
	installerType := normalizeInstallerType(it.InstallerType, it.InstallerURL)
	installerSwitches := defaultInstallerSwitches(installerType)

	return wingetPackageManifest{
		PackageIdentifier: it.Identifier,
		Versions: []wingetManifestVersion{{
			PackageVersion: nonEmpty(it.Version, "0.0.0"),
			Channel:        "",
			DefaultLocale: wingetDefaultLocale{
				PackageLocale:     "en-US",
				PackageName:       nonEmpty(it.Name, it.Identifier),
				Publisher:         nonEmpty(it.Publisher, "Unknown Publisher"),
				License:           "Proprietary",
				ShortDescription:  nonEmpty(it.Name, it.Identifier) + " package",
			},
			Installers: []wingetInstaller{{
				InstallerSha256:    nonEmpty(strings.ToLower(strings.TrimSpace(it.InstallerSHA256)), strings.Repeat("0", 64)),
				InstallerUrl:       nonEmpty(installerURL, "https://example.invalid/installer.bin"),
				Architecture:       "x64",
				InstallerType:      installerType,
				InstallerSwitches:  installerSwitches,
			}},
		}},
	}
}

func defaultInstallerSwitches(installerType string) *wingetInstallerSwitches {
	t := strings.ToLower(strings.TrimSpace(installerType))
	switch t {
	case "msi", "wix", "burn":
		return &wingetInstallerSwitches{
			Silent: "/quiet /norestart",
			SilentWithProgress: "/passive /norestart",
		}
	case "inno":
		return &wingetInstallerSwitches{
			Silent: "/VERYSILENT /SP- /NORESTART",
			SilentWithProgress: "/SILENT /SP- /NORESTART",
		}
	case "exe", "nullsoft":
		return &wingetInstallerSwitches{
			Silent: "/S",
			SilentWithProgress: "/S",
		}
	default:
		return nil
	}
}

func resolveMirroredInstallerURL(r *http.Request, it model.WingetRepoItem) string {
	rel := sources.MirrorRelativePath(it.Identifier, it.Version, it.InstallerURL)
	if strings.TrimSpace(rel) == "" {
		return strings.TrimSpace(it.InstallerURL)
	}

	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(it.InstallerURL)), ".zip") {
		dirRel := path.Dir(rel)
		dirFull := filepath.Join(sources.MirrorRootDir(), filepath.FromSlash(dirRel))
		if entries, err := os.ReadDir(dirFull); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := strings.ToLower(strings.TrimSpace(e.Name()))
				if strings.HasSuffix(name, ".exe") {
					rel = path.Join(dirRel, e.Name())
					break
				}
			}
		}
	}

	fullPath := filepath.Join(sources.MirrorRootDir(), filepath.FromSlash(rel))
	if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
		host := strings.TrimSpace(r.Host)
		if host == "" {
			host = "localhost"
		}
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwarded != "" {
			scheme = strings.ToLower(strings.Split(forwarded, ",")[0])
		}

		segments := strings.Split(rel, "/")
		escaped := make([]string, 0, len(segments))
		for _, seg := range segments {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			escaped = append(escaped, url.PathEscape(seg))
		}
		return fmt.Sprintf("%s://%s/winget/mirror/%s", scheme, host, path.Join(escaped...))
	}

	return strings.TrimSpace(it.InstallerURL)
}

func normalizeInstallerType(raw string, installerURL string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if strings.Contains(v, "portable") || strings.Contains(v, "zip") {
		return "portable"
	}
	switch v {
	case "exe", "msi", "msix", "appx", "wix", "portable", "burn", "nullsoft", "inno":
		return v
	}

	urlLower := strings.ToLower(strings.TrimSpace(installerURL))
	if strings.HasSuffix(urlLower, ".zip") {
		return "portable"
	}
	if strings.HasSuffix(urlLower, ".msi") {
		return "msi"
	}
	if strings.HasSuffix(urlLower, ".msix") || strings.HasSuffix(urlLower, ".msixbundle") {
		return "msix"
	}
	if strings.HasSuffix(urlLower, ".appx") || strings.HasSuffix(urlLower, ".appxbundle") {
		return "appx"
	}
	return "exe"
}

func queryFromMatchFilters(filters []wingetPackageMatchFilter) string {
	for _, f := range filters {
		if strings.TrimSpace(f.RequestMatch.KeyWord) != "" {
			return strings.TrimSpace(f.RequestMatch.KeyWord)
		}
	}
	return ""
}

func cleanTailID(path string, prefixes ...string) string {
	trimmed := path
	for _, p := range prefixes {
		if strings.HasPrefix(trimmed, p) {
			trimmed = strings.TrimPrefix(trimmed, p)
			break
		}
	}
	trimmed = strings.TrimSpace(strings.Trim(trimmed, "/"))
	return trimmed
}

func nonEmpty(v, fallback string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	return v
}

func writeWingetJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
