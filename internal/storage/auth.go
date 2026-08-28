package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"intune-autopackager/internal/model"

	"golang.org/x/crypto/bcrypt"
)

func (s *SQLiteStore) CreateUser(ctx context.Context, username, displayName, password string) (int64, error) {
	return s.CreateUserWithSource(ctx, username, "", displayName, password, model.AuthSourceLocal, "")
}

func (s *SQLiteStore) CreateUserWithSource(ctx context.Context, username, email, displayName, password, authSource, externalID string) (int64, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	email = strings.ToLower(strings.TrimSpace(email))
	displayName = strings.TrimSpace(displayName)
	authSource = normalizeAuthSource(authSource)
	externalID = strings.TrimSpace(externalID)

	if username == "" {
		return 0, fmt.Errorf("username is required")
	}

	passwordHash, err := passwordHashForSource(password, authSource)
	if err != nil {
		return 0, err
	}

	if authSource == model.AuthSourceSAMLv2 && externalID == "" {
		return 0, fmt.Errorf("external_id is required for samlv2 users")
	}

	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO users(username, email, display_name, auth_source, external_id, password_hash, is_active) VALUES(?, ?, ?, ?, ?, ?, 1)`,
		username,
		email,
		displayName,
		authSource,
		externalID,
		passwordHash,
	)
	if err != nil {
		return 0, fmt.Errorf("create user: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("user id: %w", err)
	}
	return id, nil
}

func (s *SQLiteStore) GetUserByUsername(ctx context.Context, username string) (model.User, error) {
	return s.GetUserByUsernameAndSource(ctx, username, model.AuthSourceLocal)
}

func (s *SQLiteStore) GetUserByUsernameAndSource(ctx context.Context, username, authSource string) (model.User, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, username, email, display_name, auth_source, external_id, password_hash, is_active, created_at FROM users WHERE username = ? AND auth_source = ?`,
		strings.ToLower(strings.TrimSpace(username)),
		normalizeAuthSource(authSource),
	)

	var u model.User
	var active int
	if err := row.Scan(&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.AuthSource, &u.ExternalID, &u.PasswordHash, &active, &u.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.User{}, fmt.Errorf("user not found")
		}
		return model.User{}, fmt.Errorf("query user: %w", err)
	}
	u.IsActive = active == 1
	roles, err := s.ListRolesByUserID(ctx, u.ID)
	if err != nil {
		return model.User{}, err
	}
	u.Roles = roles
	return u, nil
}

func (s *SQLiteStore) ListUsers(ctx context.Context) ([]model.User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, username, email, display_name, auth_source, external_id, password_hash, is_active, created_at FROM users ORDER BY auth_source, username`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	users := make([]model.User, 0)
	for rows.Next() {
		var u model.User
		var active int
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.AuthSource, &u.ExternalID, &u.PasswordHash, &active, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		u.IsActive = active == 1
		roles, err := s.ListRolesByUserID(ctx, u.ID)
		if err != nil {
			return nil, err
		}
		u.Roles = roles
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *SQLiteStore) AuthenticateUser(ctx context.Context, source, username, password string) (model.User, error) {
	authSource := normalizeAuthSource(source)
	u, err := s.GetUserByUsernameAndSource(ctx, username, authSource)
	if err != nil {
		return model.User{}, fmt.Errorf("authenticate failed")
	}
	if !u.IsActive {
		return model.User{}, fmt.Errorf("user disabled")
	}
	if authSource != model.AuthSourceLocal {
		return model.User{}, fmt.Errorf("authenticate failed: source %s requires external identity flow", authSource)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return model.User{}, fmt.Errorf("authenticate failed")
	}
	return u, nil
}

func (s *SQLiteStore) CreateSession(ctx context.Context, userID int64, ttl time.Duration) (model.Session, error) {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	token, err := newToken(32)
	if err != nil {
		return model.Session{}, err
	}
	expiresAt := time.Now().UTC().Add(ttl)
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions(token, user_id, expires_at) VALUES(?, ?, ?)`, token, userID, expiresAt)
	if err != nil {
		return model.Session{}, fmt.Errorf("create session: %w", err)
	}
	return model.Session{Token: token, UserID: userID, ExpiresAt: expiresAt}, nil
}

func (s *SQLiteStore) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token = ?`, token)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetUserByToken(ctx context.Context, token string) (model.User, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT u.id, u.username, u.email, u.display_name, u.auth_source, u.external_id, u.password_hash, u.is_active, u.created_at
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token = ? AND s.expires_at > CURRENT_TIMESTAMP`,
		token,
	)

	var u model.User
	var active int
	if err := row.Scan(&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.AuthSource, &u.ExternalID, &u.PasswordHash, &active, &u.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.User{}, fmt.Errorf("invalid session")
		}
		return model.User{}, fmt.Errorf("query session: %w", err)
	}
	u.IsActive = active == 1
	roles, err := s.ListRolesByUserID(ctx, u.ID)
	if err != nil {
		return model.User{}, err
	}
	u.Roles = roles
	return u, nil
}

func (s *SQLiteStore) ListRolesByUserID(ctx context.Context, userID int64) ([]model.Role, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT r.id, r.name, r.description
		 FROM user_roles ur
		 JOIN roles r ON r.id = ur.role_id
		 WHERE ur.user_id = ?
		 ORDER BY r.name`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	defer rows.Close()

	roles := make([]model.Role, 0)
	for rows.Next() {
		var role model.Role
		if err := rows.Scan(&role.ID, &role.Name, &role.Description); err != nil {
			return nil, fmt.Errorf("scan role: %w", err)
		}
		roles = append(roles, role)
	}
	return roles, rows.Err()
}

func (s *SQLiteStore) SetUserRole(ctx context.Context, userID int64, roleName string, enabled bool) error {
	if roleName == "" {
		return fmt.Errorf("role is required")
	}
	if enabled {
		_, err := s.db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO user_roles(user_id, role_id)
			 SELECT ?, id FROM roles WHERE name = ?`,
			userID,
			roleName,
		)
		if err != nil {
			return fmt.Errorf("assign role: %w", err)
		}
		return nil
	}

	_, err := s.db.ExecContext(
		ctx,
		`DELETE FROM user_roles
		 WHERE user_id = ?
		   AND role_id = (SELECT id FROM roles WHERE name = ?)`,
		userID,
		roleName,
	)
	if err != nil {
		return fmt.Errorf("remove role: %w", err)
	}
	return nil
}

func (s *SQLiteStore) SetUserAuthSource(ctx context.Context, userID int64, authSource, externalID string) error {
	if userID <= 0 {
		return fmt.Errorf("user_id is required")
	}
	authSource = normalizeAuthSource(authSource)
	externalID = strings.TrimSpace(externalID)

	if authSource == model.AuthSourceSAMLv2 && externalID == "" {
		return fmt.Errorf("external_id is required for samlv2 users")
	}

	passwordHash := ""
	if authSource == model.AuthSourceLocal {
		var currentHash string
		if err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&currentHash); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("user not found")
			}
			return fmt.Errorf("query user: %w", err)
		}
		passwordHash = currentHash
	}

	result, err := s.db.ExecContext(
		ctx,
		`UPDATE users
		 SET auth_source = ?,
		     external_id = ?,
		     password_hash = CASE WHEN ? = '' THEN password_hash ELSE ? END
		 WHERE id = ?`,
		authSource,
		externalID,
		passwordHash,
		passwordHash,
		userID,
	)
	if err != nil {
		return fmt.Errorf("update user auth source: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update user auth source: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("user not found")
	}
	return nil
}

func (s *SQLiteStore) SetUserActive(ctx context.Context, userID int64, isActive bool) error {
	if userID <= 0 {
		return fmt.Errorf("user_id is required")
	}
	active := 0
	if isActive {
		active = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET is_active = ? WHERE id = ?`, active, userID)
	if err != nil {
		return fmt.Errorf("update user active: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update user active: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("user not found")
	}
	return nil
}

func (s *SQLiteStore) DeleteUser(ctx context.Context, userID int64) error {
	if userID <= 0 {
		return fmt.Errorf("user_id is required")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("user not found")
	}
	return nil
}

func (s *SQLiteStore) BootstrapAdmin(ctx context.Context, username, displayName, password string) error {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM users`).Scan(&total); err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if total > 0 {
		return nil
	}
	id, err := s.CreateUser(ctx, username, displayName, password)
	if err != nil {
		return err
	}
	if err := s.SetUserRole(ctx, id, model.RoleAdmin, true); err != nil {
		return err
	}
	if err := s.SetUserRole(ctx, id, model.RoleITPackager, true); err != nil {
		return err
	}
	if err := s.SetUserRole(ctx, id, model.RoleHashValidator, true); err != nil {
		return err
	}
	return nil
}

func (s *SQLiteStore) ValidateSourceHash(ctx context.Context, sourceID, userID int64, providedSHA string) (model.HashValidationResult, error) {
	src, err := s.GetSourceByID(ctx, sourceID)
	if err != nil {
		return model.HashValidationResult{}, err
	}
	provided := strings.ToLower(strings.TrimSpace(providedSHA))
	if provided == "" {
		return model.HashValidationResult{}, fmt.Errorf("sha256 is required")
	}

	match := true
	message := "hash stored"
	if src.SHA256 != "" {
		match = strings.EqualFold(strings.TrimSpace(src.SHA256), provided)
		if match {
			message = "hash matches source catalog"
		} else {
			message = "hash mismatch with source catalog"
		}
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE package_sources SET sha256 = ? WHERE id = ?`, provided, sourceID)
		if err != nil {
			return model.HashValidationResult{}, fmt.Errorf("update source sha256: %w", err)
		}
		message = "hash set on source"
	}

	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO source_hash_validations(source_id, user_id, provided_sha256, is_match, message)
		 VALUES(?, ?, ?, ?, ?)`,
		sourceID,
		userID,
		provided,
		boolToInt(match),
		message,
	)
	if err != nil {
		return model.HashValidationResult{}, fmt.Errorf("record hash validation: %w", err)
	}

	return model.HashValidationResult{
		SourceID: sourceID,
		Match:    match,
		Message:  message,
	}, nil
}

func newToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func normalizeAuthSource(source string) string {
	v := strings.ToLower(strings.TrimSpace(source))
	if v == "" {
		return model.AuthSourceLocal
	}
	switch v {
	case model.AuthSourceLocal, model.AuthSourceSAMLv2:
		return v
	default:
		return ""
	}
}

func passwordHashForSource(password, authSource string) (string, error) {
	if authSource == "" {
		return "", fmt.Errorf("auth_source is required and must be one of: local, samlv2")
	}
	if authSource == model.AuthSourceSAMLv2 {
		return "", nil
	}
	if strings.TrimSpace(password) == "" {
		return "", fmt.Errorf("password is required for local users")
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hashed), nil
}

func (s *SQLiteStore) UserCount(ctx context.Context) (int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM users`).Scan(&total); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return total, nil
}
