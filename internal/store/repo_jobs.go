package store

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CreateJob inserts an async job.
func (s *Store) CreateJob(ctx context.Context, j *AsyncJob) error {
	if j.CreatedAt.IsZero() {
		j.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(j).Error
}

// GetJob fetches a job by gateway id.
func (s *Store) GetJob(ctx context.Context, id string) (*AsyncJob, error) {
	var j AsyncJob
	if err := s.DB.WithContext(ctx).First(&j, "id = ?", id).Error; err != nil {
		return nil, mapErr(err)
	}
	return &j, nil
}

// UpdateJobProgress writes the polled status back and clears the lease.
//
// The struct + Select form keeps the serializer:json field tags in effect; a
// map[string]any update would bind result_json/error_json as raw []byte and
// store them as BLOBs in SQLite.
//
// Only unfinished jobs are updated: a stale poll that lands after another
// instance settled the same task must not reopen it.
func (s *Store) UpdateJobProgress(ctx context.Context, j *AsyncJob) error {
	res := s.DB.WithContext(ctx).Model(&AsyncJob{}).
		Where("id = ? AND status IN ?", j.ID, []string{"queued", "in_progress"}).
		Select("status", "progress", "duration", "size", "result_json", "error_json",
			"job_id", "next_poll_at", "attempt", "lease_owner", "lease_expires_at",
			"ctx_snapshot").
		Updates(j)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// FinishJob moves a job to a terminal status. It returns false when another
// instance already settled it. A struct update keeps serializer:json in
// effect for result_json/error_json.
//
// The terminal poll's progress, duration and size are written here: a terminal
// poll never goes through UpdateJobProgress, so leaving them out would let a
// finished job keep the previous poll's numbers.
func (s *Store) FinishJob(ctx context.Context, j *AsyncJob, settledMicros int64) (bool, error) {
	res := s.DB.WithContext(ctx).Model(&AsyncJob{}).
		Where("id = ? AND billing_state = ? AND status IN ?", j.ID, "reserve", []string{"queued", "in_progress"}).
		Select("status", "progress", "duration", "size", "settled_micros",
			"result_json", "error_json", "billing_state",
			"finished_at", "lease_owner", "lease_expires_at", "ctx_snapshot").
		Updates(&AsyncJob{
			Status: j.Status, Progress: j.Progress,
			Duration: j.Duration, Size: j.Size,
			SettledMicros: settledMicros,
			Result:        json.RawMessage(j.Result), Error: json.RawMessage(j.Error),
			CtxSnapshot:   j.CtxSnapshot,
			BillingState:  "settled", FinishedAt: ptrTime(time.Now().UTC()),
			LeaseOwner: "", LeaseExpiresAt: nil,
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// SetUpstreamJobID fills in the upstream task id a webhook supplied when the
// create response did not carry one. An existing id is never overwritten.
func (s *Store) SetUpstreamJobID(ctx context.Context, id, upstreamJobID string) (bool, error) {
	res := s.DB.WithContext(ctx).Model(&AsyncJob{}).
		Where("id = ? AND job_id = ? AND billing_state = ? AND status IN ?",
			id, "", "reserve", []string{"queued", "in_progress"}).
		Update("job_id", upstreamJobID)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

func ptrTime(t time.Time) *time.Time { return &t }

// ClaimJobs leases up to n due jobs for this instance. The select-then-update
// runs in a transaction with row locking; PostgreSQL also uses SKIP LOCKED.
func (s *Store) ClaimJobs(ctx context.Context, owner string, n int, leaseTTL time.Duration) ([]*AsyncJob, error) {
	now := time.Now().UTC()
	var claimed []*AsyncJob
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var due []*AsyncJob
		// GORM does not parenthesise a raw Where, so "A AND B AND C OR D" would
		// bind as "(A AND B AND C) OR D" and match another instance's job.
		leasedOrFree := tx.Where("lease_expires_at IS NULL").Or("lease_expires_at < ?", now)
		base := func(t *gorm.DB) *gorm.DB {
			return t.Where("status IN ?", []string{"queued", "in_progress"}).
				Where("next_poll_at <= ?", now).
				Where(leasedOrFree).
				Order("next_poll_at").Limit(n)
		}
		err := base(tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})).Find(&due).Error
		if err != nil {
			// SQLite and older MySQL reject SKIP LOCKED; the transaction lock
			// alone is enough for them.
			if err2 := base(tx).Find(&due).Error; err2 != nil {
				return err2
			}
		}
		if len(due) == 0 {
			return nil
		}
		expires := now.Add(leaseTTL)
		ids := make([]string, len(due))
		for i, j := range due {
			ids[i] = j.ID
			j.LeaseOwner = owner
			j.LeaseExpiresAt = &expires
			j.Attempt++
		}
		if err := tx.Model(&AsyncJob{}).Where("id IN ?", ids).Updates(map[string]any{
			"lease_owner":      owner,
			"lease_expires_at": expires,
			"attempt":          gorm.Expr("attempt + 1"),
		}).Error; err != nil {
			return err
		}
		claimed = due
		return nil
	})
	return claimed, err
}

// RenewJobLease extends a job lease for this owner.
func (s *Store) RenewJobLease(ctx context.Context, id, owner string, ttl time.Duration) error {
	return s.DB.WithContext(ctx).Model(&AsyncJob{}).
		Where("id = ? AND lease_owner = ?", id, owner).
		Update("lease_expires_at", time.Now().UTC().Add(ttl)).Error
}

// ListJobsByUser lists a user's jobs for GET /v1/videos.
func (s *Store) ListJobsByUser(ctx context.Context, userID string, limit int) ([]*AsyncJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []*AsyncJob
	if err := s.DB.WithContext(ctx).
		Where("user_id = ?", userID).Order("created_at DESC").Limit(limit).Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// ResumeJobs returns unfinished jobs (diagnostics / startup recovery).
func (s *Store) ResumeJobs(ctx context.Context) ([]*AsyncJob, error) {
	var out []*AsyncJob
	if err := s.DB.WithContext(ctx).
		Where("status IN ?", []string{"queued", "in_progress"}).Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// ExpireStaleJobs marks jobs older than the timeout as expired.
func (s *Store) ExpireStaleJobs(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-olderThan)
	res := s.DB.WithContext(ctx).Model(&AsyncJob{}).
		Where("status IN ? AND created_at < ?", []string{"queued", "in_progress"}, cutoff).
		Updates(map[string]any{
			"status": "expired", "finished_at": time.Now().UTC(), "billing_state": "settled",
		})
	return res.RowsAffected, res.Error
}

// BumpJob schedules an immediate poll.
func (s *Store) BumpJob(ctx context.Context, id string) error {
	return s.DB.WithContext(ctx).Model(&AsyncJob{}).
		Where("id = ? AND status IN ?", id, []string{"queued", "in_progress"}).
		Updates(map[string]any{
			"next_poll_at": time.Now().UTC(), "lease_expires_at": nil, "lease_owner": "",
		}).Error
}

// MarshalJobJSON marshals a value for a JSON column.
func MarshalJobJSON(v any) []byte {
	b, err := marshalJSON(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }
