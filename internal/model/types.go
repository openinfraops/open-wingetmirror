package model

import "time"

type SourceType string

const (
	SourceTypeStore  SourceType = "store"
	SourceTypeWinget SourceType = "winget"
	SourceTypeVendor SourceType = "vendor"
	SourceTypeRemote SourceType = "remote"
	SourceTypeLocal  SourceType = "local"
)

type BuildMode string

const (
	BuildModeCustomLocal      BuildMode = "custom-local"
	BuildModeCustomRemote     BuildMode = "custom-remote"
	BuildModeStandardProvider BuildMode = "standard-provider"
)

type Application struct {
	ID              int64                       `json:"id"`
	Name            string                      `json:"name"`
	Publisher       string                      `json:"publisher"`
	Description     string                      `json:"description"`
	CustomIconURL   string                      `json:"custom_icon_url,omitempty"`
	Classifications []ApplicationClassification `json:"classifications,omitempty"`
	CreatedAt       time.Time                   `json:"created_at"`
}

type ApplicationClassification struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

type ApplicationVersion struct {
	ID        int64     `json:"id"`
	AppID     int64     `json:"app_id"`
	SourceID  int64     `json:"source_id"`
	Version   string    `json:"version"`
	Channel   string    `json:"channel"`
	CreatedAt time.Time `json:"created_at"`
}

type ApplicationCatalogItem struct {
	AppID         int64    `json:"app_id"`
	Name          string   `json:"name"`
	Publisher     string   `json:"publisher"`
	Description   string   `json:"description"`
	Versions      []string `json:"versions"`
	LatestVersion string   `json:"latest_version"`
	SourceCount   int      `json:"source_count"`
	UpdatedAt     string   `json:"updated_at"`
	WingetID      string   `json:"winget_id,omitempty"`
	WingetStatus  string   `json:"winget_status,omitempty"`
	WingetCurrent string   `json:"winget_current_version,omitempty"`
	WingetLatest  string   `json:"winget_latest_version,omitempty"`
	WingetError   string   `json:"winget_error,omitempty"`
	WingetChecked string   `json:"winget_checked_at,omitempty"`
	WingetPublished bool   `json:"winget_published"`
	WingetRepoVersion string `json:"winget_repo_version,omitempty"`
	WingetIconURL string `json:"winget_icon_url,omitempty"`
	CustomIconURL string `json:"custom_icon_url,omitempty"`
}

type WingetTrackedApp struct {
	AppID          int64  `json:"app_id"`
	WingetID       string `json:"winget_id"`
	CurrentVersion string `json:"current_version"`
}

type WingetRepoItem struct {
	Identifier      string    `json:"identifier"`
	Name            string    `json:"name"`
	Publisher       string    `json:"publisher"`
	Version         string    `json:"version"`
	InstallerType   string    `json:"installer_type"`
	InstallerURL    string    `json:"installer_url"`
	InstallerSHA256 string    `json:"installer_sha256"`
	Homepage        string    `json:"homepage"`
	PublisherURL    string    `json:"publisher_url"`
	MetadataJSON    string    `json:"metadata_json"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type PackageSource struct {
	ID             int64      `json:"id"`
	AppID          int64      `json:"app_id"`
	Type           SourceType `json:"type"`
	ProviderName   string     `json:"provider_name"`
	Identifier     string     `json:"identifier"`
	Version        string     `json:"version"`
	URL            string     `json:"url"`
	SHA256         string     `json:"sha256"`
	InstallCommand string     `json:"install_command"`
	UninstallCmd   string     `json:"uninstall_command"`
	MetadataJSON   string     `json:"metadata_json"`
	CreatedAt      time.Time  `json:"created_at"`
}

type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	Email        string    `json:"email,omitempty"`
	DisplayName  string    `json:"display_name"`
	AuthSource   string    `json:"auth_source"`
	ExternalID   string    `json:"external_id,omitempty"`
	PasswordHash string    `json:"-"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
	Roles        []Role    `json:"roles,omitempty"`
}

type Role struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Session struct {
	Token     string    `json:"token"`
	UserID    int64     `json:"user_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

const (
	RoleAdmin         = "admin"
	RoleITPackager    = "it_packager"
	RoleHashValidator = "hash_validator"
	AuthSourceLocal   = "local"
	AuthSourceSAMLv2  = "samlv2"
)

type AuthLoginRequest struct {
	Source   string `json:"source,omitempty"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type AuthLoginResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	User      User      `json:"user"`
}

type AuthSourceConfig struct {
	Source    string            `json:"source"`
	IsEnabled bool              `json:"is_enabled"`
	Settings  map[string]string `json:"settings,omitempty"`
	UpdatedAt time.Time         `json:"updated_at"`
}

type HashValidationRequest struct {
	SHA256 string `json:"sha256"`
}

type HashValidationResult struct {
	SourceID int64  `json:"source_id"`
	Match    bool   `json:"match"`
	Message  string `json:"message"`
}

type SourceHashValidationStatus struct {
	SourceID      int64  `json:"source_id"`
	Match         bool   `json:"match"`
	Message       string `json:"message"`
	ProvidedSHA   string `json:"provided_sha256"`
	ValidatedAt   string `json:"validated_at"`
	ValidatorID   int64  `json:"validator_id"`
	HasValidation bool   `json:"has_validation"`
}

type BuildRequest struct {
	Mode          BuildMode `json:"mode"`
	AppName       string    `json:"app_name"`
	Publisher     string    `json:"publisher"`
	SourceID      int64     `json:"source_id"`
	RemoteURL     string    `json:"remote_url"`
	RemoteSHA256  string    `json:"remote_sha256"`
	LocalInputDir string    `json:"local_input_dir"`
	SetupFile     string    `json:"setup_file"`
	OutputDir     string    `json:"output_dir"`
	Provider      string    `json:"provider"`
}

type BuildResult struct {
	Mode             BuildMode `json:"mode"`
	AppName          string    `json:"app_name"`
	Provider         string    `json:"provider"`
	ResolvedSourceID int64     `json:"resolved_source_id"`
	DownloadedFile   string    `json:"downloaded_file"`
	DownloadedSHA256 string    `json:"downloaded_sha256"`
	PackagePath      string    `json:"package_path"`
	PackageType      string    `json:"package_type"`
	InstallCommand   string    `json:"install_command"`
	UninstallCommand string    `json:"uninstall_command"`
	Notes            []string  `json:"notes"`
}

type BuildJobStatus string

const (
	BuildJobQueued  BuildJobStatus = "queued"
	BuildJobRunning BuildJobStatus = "running"
	BuildJobDone    BuildJobStatus = "done"
	BuildJobFailed  BuildJobStatus = "failed"
)

type BuildJob struct {
	ID         string         `json:"id"`
	Status     BuildJobStatus `json:"status"`
	CreatedAt  time.Time      `json:"created_at"`
	StartedAt  *time.Time     `json:"started_at,omitempty"`
	FinishedAt *time.Time     `json:"finished_at,omitempty"`
	Request    BuildRequest   `json:"request"`
	Result     *BuildResult   `json:"result,omitempty"`
	Error      string         `json:"error,omitempty"`
	Logs       []string       `json:"logs,omitempty"`
}

type TrashItem struct {
	ID        int64     `json:"id"`
	ItemType  string    `json:"item_type"`
	ItemKey   string    `json:"item_key"`
	Payload   string    `json:"payload_json"`
	CreatedAt time.Time `json:"created_at"`
}

type DeploymentKind string

const (
	DeploymentStore    DeploymentKind = "store"
	DeploymentWinget   DeploymentKind = "winget"
	DeploymentIntunePK DeploymentKind = "intune-package"
)

type DeploymentPlan struct {
	Kind      DeploymentKind `json:"kind"`
	AppName   string         `json:"app_name"`
	Publisher string         `json:"publisher"`
	Reason    string         `json:"reason"`
	Payload   map[string]any `json:"payload"`
}
