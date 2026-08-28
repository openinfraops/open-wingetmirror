package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) UpsertBuildJob(ctx context.Context, job model.BuildJob) error {
	if strings.TrimSpace(job.ID) == "" {
		return fmt.Errorf("job id is required")
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}

	reqJSON, err := json.Marshal(job.Request)
	if err != nil {
		return fmt.Errorf("marshal build request: %w", err)
	}

	resultJSON := "{}"
	if job.Result != nil {
		b, err := json.Marshal(job.Result)
		if err != nil {
			return fmt.Errorf("marshal build result: %w", err)
		}
		resultJSON = string(b)
	}

	logsJSON := "[]"
	if len(job.Logs) > 0 {
		b, err := json.Marshal(job.Logs)
		if err != nil {
			return fmt.Errorf("marshal build logs: %w", err)
		}
		logsJSON = string(b)
	}

	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO build_jobs(id, status, request_json, result_json, logs_json, error_text, created_at, started_at, finished_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   status = excluded.status,
		   request_json = excluded.request_json,
		   result_json = excluded.result_json,
		   logs_json = excluded.logs_json,
		   error_text = excluded.error_text,
		   started_at = excluded.started_at,
		   finished_at = excluded.finished_at`,
		job.ID,
		string(job.Status),
		string(reqJSON),
		resultJSON,
		logsJSON,
		strings.TrimSpace(job.Error),
		job.CreatedAt,
		job.StartedAt,
		job.FinishedAt,
	)
	if err != nil {
		return fmt.Errorf("upsert build job: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListBuildJobs(ctx context.Context) ([]model.BuildJob, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, status, request_json, result_json, logs_json, error_text, created_at, started_at, finished_at
		 FROM build_jobs
		 ORDER BY created_at DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list build jobs: %w", err)
	}
	defer rows.Close()

	items := make([]model.BuildJob, 0)
	for rows.Next() {
		job, err := scanBuildJob(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list build jobs: %w", err)
	}
	return items, nil
}

func (s *SQLiteStore) GetBuildJob(ctx context.Context, id string) (model.BuildJob, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, status, request_json, result_json, logs_json, error_text, created_at, started_at, finished_at
		 FROM build_jobs
		 WHERE id = ?`,
		strings.TrimSpace(id),
	)

	job, err := scanBuildJob(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.BuildJob{}, fmt.Errorf("job not found")
		}
		return model.BuildJob{}, err
	}
	return job, nil
}

type buildJobScanner interface {
	Scan(dest ...any) error
}

func scanBuildJob(scanner buildJobScanner) (model.BuildJob, error) {
	var job model.BuildJob
	var status string
	var reqJSON string
	var resultJSON string
	var logsJSON string
	var startedAt sql.NullTime
	var finishedAt sql.NullTime
	if err := scanner.Scan(&job.ID, &status, &reqJSON, &resultJSON, &logsJSON, &job.Error, &job.CreatedAt, &startedAt, &finishedAt); err != nil {
		return model.BuildJob{}, err
	}
	job.Status = model.BuildJobStatus(status)
	if startedAt.Valid {
		t := startedAt.Time
		job.StartedAt = &t
	}
	if finishedAt.Valid {
		t := finishedAt.Time
		job.FinishedAt = &t
	}
	if strings.TrimSpace(reqJSON) != "" {
		if err := json.Unmarshal([]byte(reqJSON), &job.Request); err != nil {
			return model.BuildJob{}, fmt.Errorf("decode build request: %w", err)
		}
	}
	if strings.TrimSpace(resultJSON) != "" && strings.TrimSpace(resultJSON) != "{}" {
		var res model.BuildResult
		if err := json.Unmarshal([]byte(resultJSON), &res); err != nil {
			return model.BuildJob{}, fmt.Errorf("decode build result: %w", err)
		}
		job.Result = &res
	}
	if strings.TrimSpace(logsJSON) != "" {
		var logs []string
		if err := json.Unmarshal([]byte(logsJSON), &logs); err == nil {
			job.Logs = logs
		}
	}
	if job.Logs == nil {
		job.Logs = []string{}
	}
	return job, nil
}
