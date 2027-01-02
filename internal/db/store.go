package db

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"go.kenn.io/benchdb/internal/storage"
)

// Store composes the generated queries into the get-or-create operations the
// ingestion path needs, and owns primary-key generation. IDs are UUIDv7 encoded
// as a 32-character lowercase hex string (no dashes), matching the legacy
// Python genprimkey behavior (uuid7().hex), so rows stay sortable by insertion
// time. The data layer owns ID generation; callers leave the ID
// fields of the params structs zero.
type Store struct {
	q                  *Queries
	recentRunBatchSize int32
}

const (
	// Narrow q searches use complete historical latest-per-fingerprint
	// semantics. Above this case count, production clones need bounded discovery
	// instead of full matched-history aggregation.
	seriesQCompleteCaseLimit = 64
	// Broad q searches walk a capped newest-commit window. The defaults keep the
	// web's page_size=10 search comfortably below the clone statement timeout,
	// while bounding large API page-size requests.
	seriesQRecentCommitMinLimit   = int32(320)
	seriesQRecentCommitMaxLimit   = int32(512)
	seriesQRecentCommitPageFactor = int32(32)
	// Default browse starts from recent result-bearing commits rather than a
	// global latest-per-fingerprint aggregation. Keep the window large enough to
	// page past repeated runs while staying interactive on production clones.
	seriesBrowseRecentCommitMinLimit   = int32(80)
	seriesBrowseRecentCommitMaxLimit   = int32(160)
	seriesBrowseRecentCommitPageFactor = int32(3)
	// Cursor and hardware-scoped browse need extra bounded lookahead because
	// already-emitted or repeated fingerprints are filtered after the candidate
	// commit window is selected. Keep the cap explicit so the browse query
	// remains bounded on production-sized history tables.
	seriesBrowseScopedCommitLimit = int32(512)
	// Browse/search row enrichment needs enough recent points for the 100-commit
	// stats window and sparkline, but full histories remain on history endpoints.
	seriesMembersTailLimit = int32(256)
)

// NewStore wraps anything satisfying DBTX (a *pgxpool.Pool, a connection, or a
// transaction).
func NewStore(db DBTX) *Store {
	return &Store{q: New(db)}
}

// genID returns a UUIDv7 as a 32-character lowercase hex string.
func genID() (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return hex.EncodeToString(u[:]), nil
}

// getOrCreate runs the legacy get-or-create algorithm: select by natural key;
// if absent, insert with a fresh id; if the insert lost an ON CONFLICT DO
// NOTHING race (no row returned), re-select the winner. sel must return
// pgx.ErrNoRows when the row is absent.
func getOrCreate(
	ctx context.Context,
	sel func(context.Context) (string, error),
	ins func(ctx context.Context, id string) (string, error),
) (string, error) {
	id, err := sel(ctx)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	newID, err := genID()
	if err != nil {
		return "", err
	}
	id, err = ins(ctx, newID)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", valueTooLong(err)
	}
	// ON CONFLICT DO NOTHING raced: the row now exists, written by another tx.
	return sel(ctx)
}

// valueTooLong turns PostgreSQL's refusal of an oversized value into
// storage.ErrValueTooLong, because sending it again cannot help. An index
// refuses entries over about 2,700 bytes after compression, so the limit
// cannot be checked before the insert.
func valueTooLong(err error) error {
	const stringDataRightTruncation, programLimitExceeded = "22001", "54000"
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || (pgErr.Code != stringDataRightTruncation && pgErr.Code != programLimitExceeded) {
		return err
	}
	return fmt.Errorf("%w: %w", storage.ErrValueTooLong, err)
}

// GetOrCreateCase returns the id of the case with this name and tags, inserting
// it if absent. tags is raw JSON (jsonb).
func (s *Store) GetOrCreateCase(ctx context.Context, name string, tags []byte) (string, error) {
	return getOrCreate(ctx,
		func(ctx context.Context) (string, error) {
			return s.q.GetCaseByNameTags(ctx, GetCaseByNameTagsParams{Name: name, Tags: tags})
		},
		func(ctx context.Context, id string) (string, error) {
			return s.q.InsertCase(ctx, InsertCaseParams{ID: id, Name: name, Tags: tags})
		},
	)
}

// GetOrCreateUserByEmail returns the id of the user with this email, inserting
// a row (with the given display name and an unusable password marker) if
// absent. The name and password of an existing row are left untouched — first
// write wins, matching the get-or-create semantics used for the other tables.
func (s *Store) GetOrCreateUserByEmail(ctx context.Context, email, name, password string) (string, error) {
	return getOrCreate(ctx,
		func(ctx context.Context) (string, error) {
			return s.q.GetUserByEmail(ctx, email)
		},
		func(ctx context.Context, id string) (string, error) {
			return s.q.InsertUser(ctx, InsertUserParams{ID: id, Email: email, Name: name, Password: password})
		},
	)
}

// GetUserByID returns the identity and lifecycle fields of a user, or
// storage.ErrNotFound.
func (s *Store) GetUserByID(ctx context.Context, id string) (storage.User, error) {
	row, err := s.q.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.User{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.User{}, err
	}
	return userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject), nil
}

// GetUserByEmail returns the user with the given email, or storage.ErrNotFound.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (storage.User, error) {
	row, err := s.q.GetUserRowByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.User{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.User{}, err
	}
	return userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject), nil
}

// ResolveOIDCUser finds or creates the account bound to (issuer, subject).
// An existing account bound to that identity is reused (or rejected with
// storage.ErrUserDisabled if disabled). An unbound pre-migration account with
// the same email is claimed once when still enabled. A different subject with
// an email already owned by another account fails closed with
// storage.ErrEmailConflict instead of taking over that account.
func (s *Store) ResolveOIDCUser(ctx context.Context, issuer, subject, email, name, password string) (storage.User, error) {
	if issuer == "" || subject == "" || email == "" {
		return storage.User{}, errors.New("oidc issuer, subject, and email are required")
	}
	iss, sub := issuer, subject
	if row, err := s.q.GetUserByOIDCIdentity(ctx, GetUserByOIDCIdentityParams{
		OidcIssuer: &iss, OidcSubject: &sub,
	}); err == nil {
		user := userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject)
		if user.DisabledAt != nil {
			return storage.User{}, storage.ErrUserDisabled
		}
		return user, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return storage.User{}, err
	}

	if row, err := s.q.ClaimUnboundUserForOIDC(ctx, ClaimUnboundUserForOIDCParams{
		Email: email, OidcIssuer: &iss, OidcSubject: &sub, Name: name,
	}); err == nil {
		return userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject), nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return storage.User{}, err
	}

	id, err := genID()
	if err != nil {
		return storage.User{}, err
	}
	row, err := s.q.InsertOIDCUser(ctx, InsertOIDCUserParams{
		ID: id, Email: email, Name: name, Password: password, OidcIssuer: &iss, OidcSubject: &sub,
	})
	if err == nil {
		return userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return storage.User{}, err
	}

	// Conflict on either (oidc_issuer, oidc_subject) from a concurrent login or
	// on email from a different/disabled account.
	if existing, err := s.q.GetUserByOIDCIdentity(ctx, GetUserByOIDCIdentityParams{
		OidcIssuer: &iss, OidcSubject: &sub,
	}); err == nil {
		user := userFromRow(existing.ID, existing.Email, existing.Name, existing.DisabledAt, existing.SessionVersion, existing.OidcIssuer, existing.OidcSubject)
		if user.DisabledAt != nil {
			return storage.User{}, storage.ErrUserDisabled
		}
		return user, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return storage.User{}, err
	}
	return storage.User{}, storage.ErrEmailConflict
}

// RevokeUserSessions ends every session the user has, on all devices.
func (s *Store) RevokeUserSessions(ctx context.Context, userID string) error {
	return s.q.RevokeUserSessions(ctx, userID)
}

// DisableUserByEmail disables the user with the given email, ends their
// sessions and CLI logins, and revokes all active API tokens in one
// transaction.
func (s *Store) DisableUserByEmail(ctx context.Context, email string, now time.Time) (storage.User, int64, error) {
	nowUTC := now.UTC().Truncate(time.Microsecond)
	var user storage.User
	var revoked int64
	err := s.inTx(ctx, func(q *Queries) error {
		existing, err := q.GetUserRowByEmail(ctx, email)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		row, err := q.DisableUser(ctx, DisableUserParams{ID: existing.ID, Now: nowUTC})
		if err != nil {
			return err
		}
		revoked, err = q.RevokeAllUserAPITokens(ctx, RevokeAllUserAPITokensParams{
			UserID:    existing.ID,
			RevokedAt: &nowUTC,
		})
		if err != nil {
			return err
		}
		user = userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject)
		return nil
	})
	if err != nil {
		return storage.User{}, 0, err
	}
	return user, revoked, nil
}

// EnableUserByEmail clears disabled_at for the user with the given email.
// Previously revoked tokens and ended sessions stay that way, and a CLI login
// that began before the account was enabled has to start again.
func (s *Store) EnableUserByEmail(ctx context.Context, email string) (storage.User, error) {
	var user storage.User
	err := s.inTx(ctx, func(q *Queries) error {
		existing, err := q.GetUserRowByEmail(ctx, email)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		row, err := q.EnableUser(ctx, existing.ID)
		if err != nil {
			return err
		}
		user = userFromRow(row.ID, row.Email, row.Name, row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject)
		return nil
	})
	return user, err
}

func userFromRow(id, email, name string, disabledAt *time.Time, sessionVersion int64, issuer, subject *string) storage.User {
	return storage.User{
		ID:             id,
		Email:          email,
		Name:           name,
		DisabledAt:     utcTimePtr(disabledAt),
		SessionVersion: sessionVersion,
		OIDCIssuer:     issuer,
		OIDCSubject:    subject,
	}
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// DeleteExpiredCLILoginCodes removes expired one-time CLI login codes.
func (s *Store) DeleteExpiredCLILoginCodes(ctx context.Context, now time.Time) error {
	return s.q.DeleteExpiredCLILoginCodes(ctx, now)
}

// InsertCLILoginCode stores the hash of a short-lived one-time CLI login code.
func (s *Store) InsertCLILoginCode(ctx context.Context, codeHash string, login storage.Login, createdAt, expiresAt time.Time) error {
	return s.q.InsertCLILoginCode(ctx, InsertCLILoginCodeParams{
		CodeHash:       codeHash,
		UserID:         login.UserID,
		SessionVersion: login.SessionVersion,
		CreatedAt:      createdAt,
		ExpiresAt:      expiresAt,
	})
}

// RedeemCLILoginCode marks an unexpired CLI login code as used and returns its
// login. ok is false when the code is unknown, expired, or already redeemed.
func (s *Store) RedeemCLILoginCode(ctx context.Context, codeHash string, now time.Time) (storage.Login, bool, error) {
	row, err := s.q.RedeemCLILoginCode(ctx, RedeemCLILoginCodeParams{CodeHash: codeHash, RedeemedAt: &now})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.Login{}, false, nil
	}
	if err != nil {
		return storage.Login{}, false, err
	}
	return storage.Login{UserID: row.UserID, SessionVersion: row.SessionVersion}, true, nil
}

func (s *Store) CreateAlertRule(ctx context.Context, p storage.InsertAlertRuleParams) (storage.AlertRule, error) {
	id, err := genID()
	if err != nil {
		return storage.AlertRule{}, err
	}
	row, err := s.q.InsertAlertRule(ctx, InsertAlertRuleParams{
		ID:          id,
		UserID:      p.UserID,
		Name:        p.Name,
		Repository:  p.Repository,
		Baseline:    p.Baseline,
		Threshold:   p.Threshold,
		ThresholdZ:  p.ThresholdZ,
		RunReason:   p.RunReason,
		Enabled:     p.Enabled,
		CreatedAt:   p.CreatedAt,
		ConfirmRuns: int32(p.ConfirmRuns),
	})
	if err != nil {
		return storage.AlertRule{}, err
	}
	return alertRuleFromRow(row), nil
}

func (s *Store) GetAlertRule(ctx context.Context, id string) (storage.AlertRule, error) {
	row, err := s.q.GetAlertRule(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.AlertRule{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.AlertRule{}, err
	}
	return alertRuleFromRow(row), nil
}

func (s *Store) ListAlertRulesByUser(ctx context.Context, userID string) ([]storage.AlertRule, error) {
	rows, err := s.q.ListAlertRulesByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return alertRulesFromRows(rows), nil
}

func (s *Store) ListEnabledAlertRules(ctx context.Context) ([]storage.AlertRule, error) {
	rows, err := s.q.ListEnabledAlertRules(ctx)
	if err != nil {
		return nil, err
	}
	return alertRulesFromRows(rows), nil
}

// UpdateAlertRule replaces a rule's fields. A reset also forgets the runs the
// rule scored, so it starts again from its newest finalized run.
func (s *Store) UpdateAlertRule(ctx context.Context, p storage.UpdateAlertRuleParams) (storage.AlertRule, error) {
	var row AlertRule
	err := s.inTx(ctx, func(q *Queries) error {
		var err error
		row, err = q.UpdateAlertRule(ctx, UpdateAlertRuleParams{
			ID:              p.ID,
			UserID:          p.UserID,
			Name:            p.Name,
			Repository:      p.Repository,
			Baseline:        p.Baseline,
			Threshold:       p.Threshold,
			ThresholdZ:      p.ThresholdZ,
			RunReason:       p.RunReason,
			Enabled:         p.Enabled,
			UpdatedAt:       p.UpdatedAt,
			ConfirmRuns:     int32(p.ConfirmRuns),
			ResetEvaluation: p.ResetEvaluation,
		})
		if err != nil || !p.ResetEvaluation {
			return err
		}
		if err := q.DeleteAlertPendingRuns(ctx, p.ID); err != nil {
			return err
		}
		return q.DeleteAlertScoredRuns(ctx, p.ID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.AlertRule{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.AlertRule{}, err
	}
	return alertRuleFromRow(row), nil
}

// inTx runs write in one transaction, or in a savepoint when the store
// already runs inside one.
func (s *Store) inTx(ctx context.Context, write func(*Queries) error) error {
	beginner, ok := s.q.db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("this write requires transaction support")
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteAlertRule(ctx context.Context, id, userID string) error {
	n, err := s.q.DeleteAlertRule(ctx, DeleteAlertRuleParams{ID: id, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return storage.ErrNotFound
	}
	return nil
}

// WithAlertRuleLock runs sync in one transaction that holds a lock on the
// owner's alert rules, so overlapping syncs for one owner run one at a time
// and a failed sync changes nothing.
func (s *Store) WithAlertRuleLock(ctx context.Context, ownerID string, sync func(*Store) error) error {
	beginner, ok := s.q.db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("alert rule sync requires transaction support")
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "alert-rules:"+ownerID); err != nil {
		return err
	}
	if err := sync(NewStore(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) UpdateAlertRuleEvaluation(
	ctx context.Context,
	p storage.UpdateAlertRuleEvaluationParams,
) (storage.AlertRule, error) {
	row, err := s.q.UpdateAlertRuleEvaluation(ctx, UpdateAlertRuleEvaluationParams{
		ID:              p.ID,
		State:           p.State,
		LastEvaluatedAt: &p.EvaluatedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.AlertRule{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.AlertRule{}, err
	}
	return alertRuleFromRow(row), nil
}

// TouchAlertRuleEvaluation records an evaluation that changed no state and,
// with ScoredRun, the run it scored, in one transaction.
func (s *Store) TouchAlertRuleEvaluation(
	ctx context.Context,
	p storage.TouchAlertRuleEvaluationParams,
) (storage.AlertRuleTouch, error) {
	streaks, err := encodeRegressionStreaks(p.RegressionStreaks)
	if err != nil {
		return storage.AlertRuleTouch{}, err
	}
	var touch storage.AlertRuleTouch
	err = s.inTx(ctx, func(q *Queries) error {
		row, err := q.TouchAlertRuleEvaluation(ctx, TouchAlertRuleEvaluationParams{
			EvaluatedAt:       &p.EvaluatedAt,
			ID:                p.ID,
			State:             p.State,
			Repository:        p.Repository,
			Baseline:          p.Baseline,
			Threshold:         p.Threshold,
			ThresholdZ:        p.ThresholdZ,
			RunReason:         p.RunReason,
			LeaseToken:        p.LeaseToken,
			ConfirmRuns:       int32(p.ConfirmRuns),
			RegressionStreaks: streaks,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		touch = storage.AlertRuleTouch{Rule: alertRuleFromRow(row), Touched: true}
		return insertScoredRun(ctx, q, p.ID, p.ScoredRun, p.EvaluatedAt)
	})
	if err != nil {
		return storage.AlertRuleTouch{}, err
	}
	if !touch.Touched {
		rule, err := s.GetAlertRule(ctx, p.ID)
		if err != nil {
			return storage.AlertRuleTouch{}, err
		}
		return storage.AlertRuleTouch{Rule: rule}, nil
	}
	return touch, nil
}

func (s *Store) CreateAlertEvent(ctx context.Context, p storage.InsertAlertEventParams) (storage.AlertEvent, error) {
	id, err := genID()
	if err != nil {
		return storage.AlertEvent{}, err
	}
	row, err := s.q.InsertAlertEvent(ctx, InsertAlertEventParams{
		ID:           id,
		RuleID:       p.RuleID,
		Kind:         p.Kind,
		Status:       p.Status,
		StatusReason: p.StatusReason,
		RunID:        p.RunID,
		CommitSha:    p.CommitSHA,
		ReportUrl:    p.ReportURL,
		Summary:      p.Summary,
		CreatedAt:    p.CreatedAt,
	})
	if err != nil {
		return storage.AlertEvent{}, err
	}
	return alertEventFromRow(row), nil
}

// TransitionAlertRule changes a rule's state, records the event, and records
// the event's run as scored, in one transaction.
func (s *Store) TransitionAlertRule(
	ctx context.Context,
	p storage.TransitionAlertRuleParams,
) (storage.AlertRuleTransition, error) {
	eventID, err := genID()
	if err != nil {
		return storage.AlertRuleTransition{}, err
	}
	streaks, err := encodeRegressionStreaks(p.RegressionStreaks)
	if err != nil {
		return storage.AlertRuleTransition{}, err
	}
	if streaks == nil {
		streaks = []byte("{}")
	}
	var transition *storage.AlertRuleTransition
	err = s.inTx(ctx, func(q *Queries) error {
		row, err := q.TransitionAlertRule(ctx, TransitionAlertRuleParams{
			ID:                p.ID,
			FromState:         p.FromState,
			ToState:           p.ToState,
			Repository:        p.Repository,
			Baseline:          p.Baseline,
			Threshold:         p.Threshold,
			ThresholdZ:        p.ThresholdZ,
			RunReason:         p.RunReason,
			EventID:           eventID,
			Kind:              p.EventKind,
			Status:            p.Status,
			StatusReason:      p.StatusReason,
			RunID:             p.RunID,
			CommitSha:         p.CommitSHA,
			ReportUrl:         p.ReportURL,
			Summary:           p.Summary,
			EvaluatedAt:       &p.EvaluatedAt,
			LeaseToken:        p.LeaseToken,
			ConfirmRuns:       int32(p.ConfirmRuns),
			RegressionStreaks: streaks,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		result := alertTransitionFromRow(row)
		transition = &result
		return insertScoredRun(ctx, q, p.ID, p.ScoredRun, p.EvaluatedAt)
	})
	if err != nil {
		return storage.AlertRuleTransition{}, err
	}
	if transition == nil {
		rule, err := s.GetAlertRule(ctx, p.ID)
		if err != nil {
			return storage.AlertRuleTransition{}, err
		}
		return storage.AlertRuleTransition{Rule: rule}, nil
	}
	return *transition, nil
}

func (s *Store) ListAlertEventsByRule(
	ctx context.Context,
	p storage.ListAlertEventsParams,
) ([]storage.AlertEvent, error) {
	rows, err := s.q.ListAlertEventsByRule(ctx, ListAlertEventsByRuleParams{RuleID: p.RuleID, Limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return alertEventsFromRows(rows), nil
}

func insertScoredRun(ctx context.Context, q *Queries, ruleID string, run *storage.ScoredAlertRun, at time.Time) error {
	if run == nil {
		return nil
	}
	err := q.InsertAlertScoredRun(ctx, InsertAlertScoredRunParams{
		RuleID: ruleID, RunID: run.RunID, FinalizedAt: timestamptz(run.FinalizedAt), ScoredAt: timestamptz(at),
	})
	if err != nil {
		return err
	}
	return q.DeleteAlertPendingRun(ctx, DeleteAlertPendingRunParams{RuleID: ruleID, RunID: run.RunID})
}

// MarkAlertRunPending records that a run is waiting for its commit metadata,
// so selection retries it after runs never attempted. marked is false when
// the lease is no longer the caller's or the rule's settings changed; the
// rule row stays locked until the mark is written, so a concurrent reset
// cannot be undone by it.
func (s *Store) MarkAlertRunPending(ctx context.Context, p storage.MarkAlertRunPendingParams) (marked bool, err error) {
	err = s.inTx(ctx, func(q *Queries) error {
		_, err := q.LockAlertRuleForPending(ctx, LockAlertRuleForPendingParams{
			ID: p.RuleID, LeaseToken: &p.LeaseToken, Repository: p.Repository, Baseline: p.Baseline,
			Threshold: p.Threshold, ThresholdZ: p.ThresholdZ, RunReason: p.RunReason,
			ConfirmRuns: int32(p.ConfirmRuns),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		marked = true
		return q.MarkAlertRunPending(ctx, MarkAlertRunPendingParams{
			RuleID: p.RuleID, RunID: p.RunID, AttemptedAt: timestamptz(p.AttemptedAt),
		})
	})
	return marked && err == nil, err
}

// ClaimAlertRule takes the rule's evaluation lease, identified by token, until
// the given time unless another evaluator holds an unexpired one, and returns
// the rule as it is now. claimed is false when the rule is leased or gone. The
// lease is a row value, not a held connection.
func (s *Store) ClaimAlertRule(
	ctx context.Context, ruleID, token string, now, until time.Time,
) (rule storage.AlertRule, claimed bool, err error) {
	row, err := s.q.ClaimAlertRule(ctx, ClaimAlertRuleParams{
		ID: ruleID, LeaseToken: &token, Now: timestamptz(now), LeaseUntil: timestamptz(until),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.AlertRule{}, false, nil
	}
	if err != nil {
		return storage.AlertRule{}, false, err
	}
	return alertRuleFromRow(row), true, nil
}

// ExtendAlertRuleLease renews a lease its holder still owns and has not let
// expire. owned is false when the lease expired or another evaluator took it.
func (s *Store) ExtendAlertRuleLease(
	ctx context.Context, ruleID, token string, now, until time.Time,
) (owned bool, err error) {
	n, err := s.q.ExtendAlertRuleLease(ctx, ExtendAlertRuleLeaseParams{
		ID: ruleID, LeaseToken: &token, Now: timestamptz(now), LeaseUntil: timestamptz(until),
	})
	return n == 1, err
}

// ReleaseAlertRule ends the lease if token still holds it.
func (s *Store) ReleaseAlertRule(ctx context.Context, ruleID, token string) error {
	return s.q.ReleaseAlertRule(ctx, ReleaseAlertRuleParams{ID: ruleID, EvaluationLeaseToken: &token})
}

// StartAlertRule starts an unstarted rule at its newest finalized run. A rule
// that is already started, or has no finalized run, is returned unchanged.
func (s *Store) StartAlertRule(ctx context.Context, ruleID string) (storage.AlertRule, error) {
	row, err := s.q.StartAlertRule(ctx, ruleID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.GetAlertRule(ctx, ruleID)
	}
	if err != nil {
		return storage.AlertRule{}, err
	}
	return alertRuleFromRow(row), nil
}

func (s *Store) SelectAlertRuns(
	ctx context.Context,
	p storage.SelectAlertRunsParams,
) ([]storage.AlertCandidateRun, error) {
	rows, err := s.q.SelectAlertRunsToScore(ctx, SelectAlertRunsToScoreParams{RuleID: p.RuleID, RowLimit: p.Limit})
	if err != nil {
		return nil, err
	}
	out := make([]storage.AlertCandidateRun, 0, len(rows))
	for _, row := range rows {
		out = append(out, storage.AlertCandidateRun{
			RunID: row.RunID, CommitSHA: row.CommitSha, FinalizedAt: row.EvaluatedAt.Time.UTC(), Late: row.Late,
		})
	}
	return out, nil
}

// EnqueueAlertDeliveries queues up to p.Limit events the target has no delivery
// for, oldest first, and returns how many it queued. It starts after the
// target's saved cursor. Events can commit out of order, so the cursor moves
// only while event writers are locked out; a run with nothing new takes no
// lock.
func (s *Store) EnqueueAlertDeliveries(
	ctx context.Context,
	p storage.EnqueueAlertDeliveriesParams,
) (int, error) {
	target := GetAlertDeliveryProgressParams{Channel: p.Channel, Target: p.Target}
	progress, err := s.q.GetAlertDeliveryProgress(ctx, target)
	if err != nil {
		return 0, err
	}
	if progress.NewestSeq <= progress.LastSeq {
		return 0, nil
	}
	var enqueued int64
	err = s.inTx(ctx, func(q *Queries) error {
		if err := q.LockAlertEventWrites(ctx); err != nil {
			return err
		}
		progress, err := q.GetAlertDeliveryProgress(ctx, target)
		if err != nil {
			return err
		}
		events, err := q.SelectAlertEventsWithoutDelivery(ctx, SelectAlertEventsWithoutDeliveryParams{
			AfterSeq: progress.LastSeq, Channel: p.Channel, Target: p.Target, Limit: p.Limit,
		})
		if err != nil {
			return err
		}
		ids := make([]string, len(events))
		eventIDs := make([]string, len(events))
		for i, event := range events {
			if ids[i], err = genID(); err != nil {
				return err
			}
			eventIDs[i] = event.ID
		}
		enqueued, err = q.InsertAlertDeliveries(ctx, InsertAlertDeliveriesParams{
			Ids: ids, EventIds: eventIDs, Channel: p.Channel, Target: p.Target, CreatedAt: p.CreatedAt,
		})
		if err != nil {
			return err
		}
		// A full batch may leave events behind it, so stop at its last one.
		lastSeq := progress.NewestSeq
		if len(events) > 0 && len(events) == int(p.Limit) {
			lastSeq = events[len(events)-1].Seq
		}
		return q.AdvanceAlertDeliveryCursor(ctx, AdvanceAlertDeliveryCursorParams{
			Channel: p.Channel, Target: p.Target, LastSeq: lastSeq,
		})
	})
	if err != nil {
		return 0, err
	}
	return int(enqueued), nil
}

func (s *Store) ClaimPendingAlertDeliveries(
	ctx context.Context,
	p storage.ClaimPendingAlertDeliveriesParams,
) ([]storage.AlertDelivery, error) {
	rows, err := s.q.ClaimPendingAlertDeliveries(ctx, ClaimPendingAlertDeliveriesParams{
		Channel:    p.Channel,
		Target:     p.Target,
		Now:        &p.Now,
		LeaseUntil: &p.LeaseUntil,
		Limit:      p.Limit,
	})
	if err != nil {
		return nil, err
	}
	return alertDeliveriesFromClaimedRows(rows), nil
}

func (s *Store) MarkAlertDeliveryDelivered(
	ctx context.Context,
	p storage.MarkAlertDeliveryDeliveredParams,
) (storage.AlertDelivery, error) {
	row, err := s.q.MarkAlertDeliveryDelivered(ctx, MarkAlertDeliveryDeliveredParams{
		ID:          p.ID,
		AttemptedAt: &p.AttemptedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.AlertDelivery{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.AlertDelivery{}, err
	}
	return alertDeliveryFromRow(row), nil
}

func (s *Store) MarkAlertDeliveryFailed(
	ctx context.Context,
	p storage.MarkAlertDeliveryFailedParams,
) (storage.AlertDelivery, error) {
	row, err := s.q.MarkAlertDeliveryFailed(ctx, MarkAlertDeliveryFailedParams{
		ID:            p.ID,
		AttemptedAt:   &p.AttemptedAt,
		NextAttemptAt: &p.NextAttemptAt,
		LastError:     &p.Error,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.AlertDelivery{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.AlertDelivery{}, err
	}
	return alertDeliveryFromRow(row), nil
}

// GetOrCreateContext returns the id of the context with these tags.
func (s *Store) GetOrCreateContext(ctx context.Context, tags []byte) (string, error) {
	return getOrCreate(ctx,
		func(ctx context.Context) (string, error) {
			return s.q.GetContextByTags(ctx, tags)
		},
		func(ctx context.Context, id string) (string, error) {
			return s.q.InsertContext(ctx, InsertContextParams{ID: id, Tags: tags})
		},
	)
}

// GetOrCreateInfo returns the id of the info with these tags. info has no unique
// index, so a concurrent race may duplicate (the legacy code tolerates this).
func (s *Store) GetOrCreateInfo(ctx context.Context, tags []byte) (string, error) {
	return getOrCreate(ctx,
		func(ctx context.Context) (string, error) {
			return s.q.GetInfoByTags(ctx, tags)
		},
		func(ctx context.Context, id string) (string, error) {
			return s.q.InsertInfo(ctx, InsertInfoParams{ID: id, Tags: tags})
		},
	)
}

// GetOrCreateHardware returns the id of the hardware identified by the natural
// columns of p (everything except ID and Hash), inserting it if absent. The
// caller supplies the computed Hash; ID is generated here.
func (s *Store) GetOrCreateHardware(ctx context.Context, p storage.InsertHardwareParams) (string, error) {
	dbp := toInsertHardwareParams(p)
	sel := GetHardwareByNaturalKeyParams{
		Type:              dbp.Type,
		Name:              dbp.Name,
		ArchitectureName:  dbp.ArchitectureName,
		KernelName:        dbp.KernelName,
		OsName:            dbp.OsName,
		OsVersion:         dbp.OsVersion,
		CpuModelName:      dbp.CpuModelName,
		CpuL1dCacheBytes:  dbp.CpuL1dCacheBytes,
		CpuL1iCacheBytes:  dbp.CpuL1iCacheBytes,
		CpuL2CacheBytes:   dbp.CpuL2CacheBytes,
		CpuL3CacheBytes:   dbp.CpuL3CacheBytes,
		CpuCoreCount:      dbp.CpuCoreCount,
		CpuThreadCount:    dbp.CpuThreadCount,
		CpuFrequencyMaxHz: dbp.CpuFrequencyMaxHz,
		MemoryBytes:       dbp.MemoryBytes,
		GpuCount:          dbp.GpuCount,
		GpuProductNames:   dbp.GpuProductNames,
		Info:              dbp.Info,
		OptionalInfo:      dbp.OptionalInfo,
	}
	return getOrCreate(ctx,
		func(ctx context.Context) (string, error) {
			return s.q.GetHardwareByNaturalKey(ctx, sel)
		},
		func(ctx context.Context, id string) (string, error) {
			dbp.ID = id
			return s.q.InsertHardware(ctx, dbp)
		},
	)
}

// GetOrCreateCommit returns the id of the commit with p's (sha, repository),
// inserting it if absent. ID is generated here.
func (s *Store) GetOrCreateCommit(ctx context.Context, p storage.InsertCommitParams) (string, error) {
	dbp := toInsertCommitParams(p)
	return getOrCreate(ctx,
		func(ctx context.Context) (string, error) {
			return s.q.GetCommitByShaRepo(ctx, GetCommitByShaRepoParams{Sha: dbp.Sha, Repository: dbp.Repository})
		},
		func(ctx context.Context, id string) (string, error) {
			dbp.ID = id
			return s.q.InsertCommit(ctx, dbp)
		},
	)
}

// UpsertDefaultBranchCommit inserts a default-branch commit or promotes an
// existing off-branch or unknown commit row to the default branch. An already
// recorded default-branch commit is left untouched without firing triggers.
func (s *Store) UpsertDefaultBranchCommit(ctx context.Context, p storage.InsertCommitParams) (string, error) {
	newID, err := genID()
	if err != nil {
		return "", err
	}
	dbp := toInsertCommitParams(p)
	dbp.ID = newID
	id, err := s.q.UpsertDefaultBranchCommit(ctx, UpsertDefaultBranchCommitParams(dbp))
	if err == nil {
		return id, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return s.q.GetCommitByShaRepo(ctx, GetCommitByShaRepoParams{Sha: dbp.Sha, Repository: dbp.Repository})
	}
	return "", valueTooLong(err)
}

// GetCommitID returns the id of the commit with (sha, repository), or
// storage.ErrNotFound when no such row exists.
func (s *Store) GetCommitID(ctx context.Context, sha, repository string) (string, error) {
	id, err := s.q.GetCommitByShaRepo(ctx, GetCommitByShaRepoParams{Sha: sha, Repository: repository})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", storage.ErrNotFound
	}
	return id, err
}

// GetCommitState returns the id and default-branch classification of the commit
// with (sha, repository), or storage.ErrNotFound when no such row exists.
func (s *Store) GetCommitState(ctx context.Context, sha, repository string) (storage.CommitState, error) {
	row, err := s.q.GetCommitStateByShaRepo(ctx, GetCommitStateByShaRepoParams{Sha: sha, Repository: repository})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.CommitState{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.CommitState{}, err
	}
	return storage.CommitState{
		ID:           row.ID,
		Sha:          row.Sha,
		Parent:       row.Parent,
		Branch:       row.Branch,
		Timestamp:    row.Timestamp,
		ForkPointSha: row.ForkPointSha,
	}, nil
}

// HasRunCommitResult reports whether runID already has an active result for
// commitID.
func (s *Store) HasRunCommitResult(ctx context.Context, runID, commitID string) (bool, error) {
	return s.q.HasRunCommitResult(ctx, HasRunCommitResultParams{RunID: runID, CommitID: &commitID})
}

// FullCommitSHA returns the full SHA of the only stored commit that starts with
// prefix, or storage.ErrNotFound when there is none or more than one.
func (s *Store) FullCommitSHA(ctx context.Context, prefix, repository string) (string, error) {
	found, err := s.q.SelectFullCommitSHAs(ctx, SelectFullCommitSHAsParams{Prefix: prefix, Repository: repository})
	if err != nil {
		return "", err
	}
	if len(found) != 1 {
		return "", storage.ErrNotFound
	}
	return found[0], nil
}

// SelectUnknownCommitRepairCandidates returns commit rows that still need Git
// metadata repair. Repository and cursor values are matched exactly as supplied.
func (s *Store) SelectUnknownCommitRepairCandidates(
	ctx context.Context,
	p storage.UnknownCommitCandidateParams,
) ([]storage.UnknownCommitCandidate, error) {
	rows, err := s.q.SelectUnknownCommitRepairCandidates(ctx, SelectUnknownCommitRepairCandidatesParams{
		Repository:      p.Repository,
		AfterRepository: p.AfterRepository,
		AfterSha:        p.AfterSha,
		LimitPlusOne:    p.LimitPlusOne,
	})
	if err != nil {
		return nil, err
	}
	out := make([]storage.UnknownCommitCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, storage.UnknownCommitCandidate{
			ID:         row.ID,
			Sha:        row.Sha,
			Repository: row.Repository,
		})
	}
	return out, nil
}

// UpdateUnknownCommit fills metadata for one still-unknown commit row and
// returns the affected row count. A row repaired by another worker is left
// untouched and reports zero rows affected.
func (s *Store) UpdateUnknownCommit(ctx context.Context, p storage.UpdateUnknownCommitParams) (int64, error) {
	return s.q.UpdateUnknownCommit(ctx, UpdateUnknownCommitParams{
		ID:           p.ID,
		Parent:       p.Parent,
		Message:      p.Message,
		AuthorName:   p.AuthorName,
		AuthorLogin:  p.AuthorLogin,
		AuthorAvatar: p.AuthorAvatar,
		Timestamp:    &p.Timestamp,
		Branch:       p.Branch,
		ForkPointSha: p.ForkPointSha,
	})
}

// FirstMissingAncestor follows parents from sha and returns the first commit
// that is not stored, sha itself included. It returns "" when the chain reaches
// a commit without a parent or limit commits in a row are stored.
func (s *Store) FirstMissingAncestor(ctx context.Context, repository, sha string, limit int32) (string, error) {
	missing, err := s.q.GetFirstMissingAncestor(ctx, GetFirstMissingAncestorParams{
		Repository: repository, Sha: sha, DepthLimit: limit,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return missing, err
}

// InsertBenchmarkResult inserts a result with a freshly generated id and returns
// it. Unlike the get-or-create helpers, every call inserts a new row.
func (s *Store) InsertBenchmarkResult(ctx context.Context, p storage.InsertBenchmarkResultParams) (string, error) {
	id, err := genID()
	if err != nil {
		return "", err
	}
	dbp := toInsertBenchmarkResultParams(p)
	dbp.ID = id

	tx, err := s.LockRun(ctx, p.RunID)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A concurrent publisher may have inserted this submission before sealing
	// the run. Let the ingester validate its replay identity in that case.
	if p.SubmissionKey != nil {
		_, err := NewStore(tx).GetBenchmarkResultBySubmissionKey(ctx, *p.SubmissionKey)
		if err == nil {
			return "", storage.ErrConflict
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return "", err
		}
	}
	var finalized bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ci_run_report WHERE run_id = $1)`, p.RunID).Scan(&finalized); err != nil {
		return "", err
	}
	if finalized {
		return "", storage.ErrRunFinalized
	}
	inserted, err := New(tx).InsertBenchmarkResult(ctx, dbp)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.ConstraintName == "benchmark_result_submission_key_index" || pgErr.ConstraintName == "result_submission_pkey") {
		return "", storage.ErrConflict
	}
	if err != nil {
		return "", valueTooLong(err)
	}
	return inserted, tx.Commit(ctx)
}

// GetBenchmarkResultBySubmissionKey returns the replay identity for a client key.
func (s *Store) GetBenchmarkResultBySubmissionKey(ctx context.Context, key string) (storage.SubmissionResult, error) {
	row, err := s.q.GetBenchmarkResultBySubmissionKey(ctx, key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.SubmissionResult{}, storage.ErrNotFound
		}
		return storage.SubmissionResult{}, err
	}
	return storage.SubmissionResult{
		ID: row.ID, RunID: row.RunID, HistoryFingerprint: row.HistoryFingerprint,
		PayloadSHA256: row.PayloadSha256,
	}, nil
}

// GetBenchmarkResultByID returns the stored result row, or storage.ErrNotFound
// when no result has that id.
func (s *Store) GetBenchmarkResultByID(ctx context.Context, id string) (storage.BenchmarkResult, error) {
	row, err := s.q.GetBenchmarkResultByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.BenchmarkResult{}, storage.ErrNotFound
		}
		return storage.BenchmarkResult{}, err
	}
	return benchmarkResultFromRow(row), nil
}

// CountBenchmarkResults returns the number of stored results. The seed uses it to
// stay idempotent (skip when the database already holds results).
func (s *Store) CountBenchmarkResults(ctx context.Context) (int64, error) {
	return s.q.CountBenchmarkResults(ctx)
}

// GetBenchmarkResultDetail returns the result joined to its case, context, info,
// hardware, and (optional) commit, for the result-detail read endpoint, or
// storage.ErrNotFound when no result has that id.
func (s *Store) GetBenchmarkResultDetail(ctx context.Context, id string) (storage.ResultDetailRow, error) {
	row, err := s.q.GetBenchmarkResultDetail(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ResultDetailRow{}, storage.ErrNotFound
		}
		return storage.ResultDetailRow{}, err
	}
	return resultDetailFromRow(row), nil
}

// SelectHistoryForFingerprint returns the history membership series for a
// fingerprint (non-errored, default-branch, commit-joined).
func (s *Store) SelectHistoryForFingerprint(ctx context.Context, fingerprint string) ([]storage.HistoryRow, error) {
	rows, err := s.q.SelectHistoryForFingerprint(ctx, fingerprint)
	if err != nil {
		return nil, err
	}
	return historyRowsFromRows(rows), nil
}

// SelectHistoryForBenchmark returns every default-branch history member for a
// logical benchmark, retaining fingerprint boundaries and fleet metadata.
func (s *Store) SelectHistoryForBenchmark(ctx context.Context, benchmarkID string) ([]storage.BenchmarkHistoryRow, error) {
	rows, err := s.q.SelectHistoryForBenchmark(ctx, benchmarkID)
	if err != nil {
		return nil, err
	}
	return benchmarkHistoryRowsFromRows(rows), nil
}

// SelectHistoryForFingerprintsAsOf returns the baseline-distribution windows:
// each fingerprint's membership series restricted to commits at or before asOf.
func (s *Store) SelectHistoryForFingerprintsAsOf(ctx context.Context, fingerprints []string, asOf time.Time) ([]storage.HistoryRow, error) {
	rows, err := s.q.SelectHistoryForFingerprintsAsOf(ctx, SelectHistoryForFingerprintsAsOfParams{
		HistoryFingerprints: fingerprints,
		AsOf:                &asOf,
	})
	if err != nil {
		return nil, err
	}
	return historyAsOfRowsFromRows(rows), nil
}

// SelectTrendSeries lists the series of one repository.
func (s *Store) SelectTrendSeries(ctx context.Context, p storage.TrendSeriesParams) ([]storage.TrendSeriesRow, error) {
	rows, err := s.q.SelectTrendSeries(ctx, SelectTrendSeriesParams{
		Repository: p.Repository, Machines: p.Machines, Since: p.Since, Until: p.Until,
	})
	if err != nil {
		return nil, err
	}
	out := make([]storage.TrendSeriesRow, len(rows))
	for i, r := range rows {
		out[i] = storage.TrendSeriesRow(r)
	}
	return out, nil
}

// SelectTrendRows returns the fingerprints' members at their newest commits.
func (s *Store) SelectTrendRows(ctx context.Context, p storage.TrendRowsParams) (storage.TrendRows, error) {
	rows, err := s.q.SelectTrendRows(ctx, SelectTrendRowsParams{
		HistoryFingerprints: p.Fingerprints, Since: p.Since, Until: p.Until,
		Commits: int64(p.Commits), Series: int64(p.Series), RunTag: p.RunTag,
	})
	if err != nil {
		return storage.TrendRows{}, err
	}
	out := storage.TrendRows{Rows: make([]storage.HistoryRow, len(rows))}
	for i, r := range rows {
		out.OlderCommits = r.OlderCommits
		out.Rows[i] = storage.HistoryRow{
			ID: r.ID, HistoryFingerprint: r.HistoryFingerprint, Unit: r.Unit, Data: denseFloats(r.Data),
			CommitSha: r.CommitSha, CommitMessage: r.CommitMessage, CommitTimestamp: r.CommitTimestamp, Timestamp: r.Timestamp, RunTag: r.RunTag,
		}
	}
	return out, nil
}

// CountCommitsBetween walks the stored parents, so it needs no GitHub request.
func (s *Store) CountCommitsBetween(ctx context.Context, repository string, ranges []storage.CommitRange, limit int) (map[storage.CommitRange]int, error) {
	params := CountCommitsBetweenParams{Repository: repository, DepthLimit: int32(limit)}
	for _, r := range ranges {
		params.Earlier, params.Later = append(params.Earlier, r.Earlier), append(params.Later, r.Later)
	}
	rows, err := s.q.CountCommitsBetween(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make(map[storage.CommitRange]int, len(rows))
	for _, row := range rows {
		out[storage.CommitRange{Earlier: row.Earlier, Later: row.Later}] = int(row.Commits)
	}
	return out, nil
}

// GetResultForCompare returns one result's compare fields, or storage.ErrNotFound
// when no result has that id.
func (s *Store) GetResultForCompare(ctx context.Context, id string) (storage.CompareResultRow, error) {
	row, err := s.q.GetResultForCompare(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.CompareResultRow{}, storage.ErrNotFound
		}
		return storage.CompareResultRow{}, err
	}
	return compareResultFromRow(row), nil
}

// SelectBenchmarkResults returns the filtered, cursor-paginated result list.
func (s *Store) SelectBenchmarkResults(ctx context.Context, p storage.ListResultsParams) ([]storage.ResultListRow, error) {
	rows, err := s.q.SelectBenchmarkResults(ctx, SelectBenchmarkResultsParams{
		RunID:     p.RunID,
		BatchID:   p.BatchID,
		RunReason: p.RunReason,
		Earliest:  p.Earliest,
		Latest:    p.Latest,
		Cursor:    p.Cursor,
		PageSize:  p.PageSize,
	})
	if err != nil {
		return nil, err
	}
	return resultListRowsFromRows(rows), nil
}

// SelectRecentRuns returns grouped run summaries for the landing page.
func (s *Store) SelectRecentRuns(ctx context.Context, p storage.RecentRunsParams) ([]storage.RecentRunRow, error) {
	beginner, ok := s.q.db.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return nil, errors.New("recent runs requires transaction support")
	}
	// Discovery and aggregation must see the same results as batches advance.
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	var runIDs, repositories []string
	if p.Search == "" && !p.NeedsAttention {
		runIDs, repositories, err = recentRunKeys(ctx, q, p, s.RecentRunBatchSize())
		if err != nil {
			return nil, err
		}
	}
	rows, err := q.SelectRecentRuns(ctx, SelectRecentRunsParams{
		RecentRunIds:       runIDs,
		RecentRepositories: repositories,
		Search:             p.Search,
		OffsetCount:        p.Offset,
		PageSize:           p.PageSize,
		Repository:         p.Repository,
		NeedsAttention:     p.NeedsAttention,
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return recentRunRowsFromRows(rows), nil
}

// RecentRunCandidateBatchSize bounds each discovery read and its scale profile.
const RecentRunCandidateBatchSize = int32(4096)

// WithRecentRunBatchSize returns a copy of s that reads at most size candidate
// rows per recent-run discovery batch. Non-positive values keep
// RecentRunCandidateBatchSize.
func (s *Store) WithRecentRunBatchSize(size int32) *Store {
	out := *s
	out.recentRunBatchSize = size
	return &out
}

// RecentRunBatchSize returns the candidate batch size used for recent-run
// discovery.
func (s *Store) RecentRunBatchSize() int32 {
	if s.recentRunBatchSize > 0 {
		return s.recentRunBatchSize
	}
	return RecentRunCandidateBatchSize
}

// recentRunKeys stops after finding the requested page of distinct
// (run_id, repository) pairs. Only one set of seen keys survives between
// batches, so deep pages use linear space.
func recentRunKeys(ctx context.Context, q *Queries, p storage.RecentRunsParams, batchSize int32) ([]string, []string, error) {
	type runRepoKey struct{ runID, repository string }
	params := SelectRecentRunCandidatesParams{Repository: p.Repository, BatchSize: batchSize}
	seen := make(map[runRepoKey]bool)
	var ids, repos []string
	skipped := int32(0)
	for int32(len(ids)) < p.PageSize {
		rows, err := q.SelectRecentRunCandidates(ctx, params)
		if err != nil {
			return nil, nil, fmt.Errorf("find recent runs: %w", err)
		}
		for _, row := range rows {
			key := runRepoKey{row.RunID, row.CommitRepoUrl}
			if seen[key] {
				continue
			}
			seen[key] = true
			if skipped < p.Offset {
				skipped++
				continue
			}
			ids = append(ids, row.RunID)
			repos = append(repos, row.CommitRepoUrl)
			if int32(len(ids)) == p.PageSize {
				return ids, repos, nil
			}
		}
		if len(rows) < int(batchSize) {
			break
		}
		last := rows[len(rows)-1]
		params.CursorTimestamp = &last.Timestamp
		params.CursorRunID = &last.RunID
		params.CursorRepository = &last.CommitRepoUrl
	}
	return ids, repos, nil
}

// SelectRepositories returns every repository with a live result in hot
// storage, the backlog, or the archive. It reads run_membership, so the
// archived Store serves it from PostgreSQL without opening a fact file. Order:
// latest commit timestamp of the repository, newest first, then name;
// repositories without a timestamped commit sort last by name.
func (s *Store) SelectRepositories(ctx context.Context) ([]storage.RepositoryRow, error) {
	rows, err := s.q.SelectRepositories(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]storage.RepositoryRow, 0, len(rows))
	for _, repository := range rows {
		out = append(out, storage.RepositoryRow{Repository: repository})
	}
	return out, nil
}

// SelectBenchmarkMachines returns the machines with a stored benchmark track,
// by name, within repository when it is not nil.
func (s *Store) SelectBenchmarkMachines(ctx context.Context, repository *string) ([]string, error) {
	return s.q.SelectBenchmarkMachines(ctx, repository)
}

// SelectSeriesPage returns the filtered, cursor-paginated series list: one row
// per history fingerprint with its newest-commit member and point count.
func (s *Store) SelectSeriesPage(ctx context.Context, p storage.SeriesListParams) ([]storage.SeriesPageRow, error) {
	namePattern, tagsPattern := storage.SearchPatterns(p.Q)
	if p.Fingerprint != nil {
		rows, err := s.q.SelectSeriesPageForFingerprint(ctx, SelectSeriesPageForFingerprintParams{
			Fingerprint: *p.Fingerprint,
			ActiveSince: p.ActiveSince,
			ActiveUntil: p.ActiveUntil,
			CursorTs:    p.CursorTs,
			CursorFp:    p.CursorFp,
			NamePattern: namePattern,
			TagsPattern: tagsPattern,
			Hardware:    p.Hardware,
			Repository:  p.Repository,
			PageSize:    p.PageSize,
		})
		if err != nil {
			return nil, err
		}
		return seriesPageRowsFromFingerprintRows(rows), nil
	}
	if p.Q != nil && *p.Q != "" {
		caseIDs, err := s.q.SelectSeriesCaseIDsForQ(ctx, SelectSeriesCaseIDsForQParams{NamePattern: *namePattern, TagsPattern: *tagsPattern})
		if err != nil {
			return nil, err
		}
		if len(caseIDs) == 0 {
			return nil, nil
		}
		if len(caseIDs) <= seriesQCompleteCaseLimit || seriesQNeedsCompleteSearch(p) {
			rows, err := s.q.SelectSeriesPageForQCaseIDs(ctx, SelectSeriesPageForQCaseIDsParams{
				CaseIds:     caseIDs,
				Repository:  p.Repository,
				Hardware:    p.Hardware,
				ActiveSince: p.ActiveSince,
				ActiveUntil: p.ActiveUntil,
				CursorTs:    p.CursorTs,
				CursorFp:    p.CursorFp,
				PageSize:    p.PageSize,
			})
			if err != nil {
				return nil, err
			}
			return seriesPageRowsFromQCaseIDRows(rows), nil
		}
		rows, err := s.q.SelectSeriesPageForQRecent(ctx, SelectSeriesPageForQRecentParams{
			CaseIds:           caseIDs,
			ActiveUntil:       p.ActiveUntil,
			CursorTs:          p.CursorTs,
			SearchCommitLimit: seriesQRecentCommitLimit(p.PageSize),
			Hardware:          p.Hardware,
			Repository:        p.Repository,
			ActiveSince:       p.ActiveSince,
			CursorFp:          p.CursorFp,
			PageSize:          p.PageSize,
		})
		if err != nil {
			return nil, err
		}
		return seriesPageRowsFromQRecentRows(rows), nil
	}

	rows, err := s.q.SelectSeriesPage(ctx, SelectSeriesPageParams{
		ActiveSince:       p.ActiveSince,
		ActiveUntil:       p.ActiveUntil,
		CursorTs:          p.CursorTs,
		Repository:        p.Repository,
		SearchCommitLimit: seriesBrowseRecentCommitLimit(p),
		Hardware:          p.Hardware,
		CursorFp:          p.CursorFp,
		PageSize:          p.PageSize,
	})
	if err != nil {
		return nil, err
	}
	return seriesPageRowsFromRows(rows), nil
}

// SelectBenchmarkList reads the page, the status counts and the pending flag
// in one read-only repeatable-read transaction, so a worker that finishes
// mid-request cannot pair an outdated page with a settled pending flag.
func (s *Store) SelectBenchmarkList(ctx context.Context, p storage.BenchmarkListParams) (storage.BenchmarkList, error) {
	beginner, ok := s.q.db.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return storage.BenchmarkList{}, errors.New("benchmark list requires transaction support")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return storage.BenchmarkList{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := New(meteredDB{DBTX: tx, budget: storage.ReadBudgetFrom(ctx)})
	// One extra row tells whether another page follows.
	page := p
	page.PageSize++
	rows, err := benchmarkPageRows(ctx, q, page)
	if err != nil {
		return storage.BenchmarkList{}, fmt.Errorf("select benchmark page: %w", err)
	}
	more := len(rows) > int(p.PageSize)
	if more {
		rows = rows[:p.PageSize]
	}
	counts, err := benchmarkStatusCounts(ctx, q, p)
	if err != nil {
		return storage.BenchmarkList{}, fmt.Errorf("count benchmark statuses: %w", err)
	}
	pending, err := q.BenchmarkVerdictsPending(ctx, p.Repository)
	if err != nil {
		return storage.BenchmarkList{}, fmt.Errorf("check pending benchmark statuses: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return storage.BenchmarkList{}, err
	}
	return storage.BenchmarkList{Rows: rows, StatusCounts: counts, Pending: pending, More: more}, nil
}

// benchmarkPageRows returns one row per logical benchmark, aggregated over
// its stored machine tracks.
func benchmarkPageRows(ctx context.Context, q *Queries, p storage.BenchmarkListParams) ([]storage.BenchmarkPageRow, error) {
	namePattern, tagsPattern := storage.SearchPatterns(p.Q)
	params := SelectBenchmarkPageParams{
		NamePattern: namePattern, TagsPattern: tagsPattern, Hardware: p.Hardware, Repository: p.Repository,
		BenchmarkID: p.BenchmarkID, ActiveSince: p.ActiveSince,
		ActiveUntil: p.ActiveUntil, PageSize: p.PageSize,
	}
	if p.Status != nil {
		rank, err := benchmarkStatusRank(*p.Status)
		if err != nil {
			return nil, err
		}
		params.StatusRank = &rank
	}
	if p.Cursor != nil {
		rank, err := benchmarkStatusRank(p.Cursor.Status)
		if err != nil {
			return nil, err
		}
		params.CursorRank, params.CursorName, params.CursorID = &rank, &p.Cursor.Name, &p.Cursor.ID
	}
	rows, err := q.SelectBenchmarkPage(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]storage.BenchmarkPageRow, 0, len(rows))
	for _, row := range rows {
		status, err := benchmarkStatusFromRank(row.StatusRank)
		if err != nil {
			return nil, err
		}
		var unit, changeMachine *string
		changePercent := row.ChangePercent
		if row.Unit != "" {
			unit = &row.Unit
		} else {
			changePercent = nil
		}
		if changePercent != nil {
			changeMachine = &row.ChangeMachine
		}
		out = append(out, storage.BenchmarkPageRow{
			BenchmarkID:           row.BenchmarkID,
			Repository:            row.Repository,
			CaseName:              row.CaseName,
			CaseTags:              row.CaseTags,
			Unit:                  unit,
			Status:                status,
			ChangePercent:         changePercent,
			ChangeMachine:         changeMachine,
			MachineNames:          row.MachineNames,
			PointCount:            row.PointCount,
			PreviewTracks:         row.PreviewTracks,
			LatestResultID:        row.LatestResultID,
			LatestResultTimestamp: row.LatestResultTimestamp,
			LatestCommitSha:       row.LatestCommitSha,
			LatestCommitTimestamp: row.LatestCommitTimestamp,
			LatestUnit:            row.LatestUnit,
			LatestData:            row.LatestData,
		})
	}
	return out, nil
}

// benchmarkStatusCounts counts benchmarks per status in the page's scope,
// before its status filter and cursor.
func benchmarkStatusCounts(ctx context.Context, q *Queries, p storage.BenchmarkListParams) (map[string]int64, error) {
	namePattern, tagsPattern := storage.SearchPatterns(p.Q)
	rows, err := q.CountBenchmarkStatuses(ctx, CountBenchmarkStatusesParams{
		NamePattern: namePattern, TagsPattern: tagsPattern, Hardware: p.Hardware, Repository: p.Repository,
		BenchmarkID: p.BenchmarkID, ActiveSince: p.ActiveSince, ActiveUntil: p.ActiveUntil,
	})
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(benchmarkStatusRanks))
	for _, status := range benchmarkStatusRanks {
		counts[status] = 0
	}
	for _, row := range rows {
		status, err := benchmarkStatusFromRank(row.StatusRank)
		if err != nil {
			return nil, err
		}
		counts[status] = row.Benchmarks
	}
	return counts, nil
}

// benchmarkStatusRanks lists benchmark statuses in page order; a status's
// index is the rank the benchmark queries compute.
var benchmarkStatusRanks = []string{"regressed", "improved", "stable", "insufficient"}

func benchmarkStatusRank(status string) (int32, error) {
	rank := slices.Index(benchmarkStatusRanks, status)
	if rank < 0 {
		return 0, fmt.Errorf("unknown benchmark status %q", status)
	}
	return int32(rank), nil
}

func benchmarkStatusFromRank(rank int32) (string, error) {
	if rank < 0 || int(rank) >= len(benchmarkStatusRanks) {
		return "", fmt.Errorf("unknown benchmark status rank %d", rank)
	}
	return benchmarkStatusRanks[rank], nil
}

func seriesQNeedsCompleteSearch(p storage.SeriesListParams) bool {
	return p.Hardware != nil || p.Repository != nil || p.ActiveSince != nil || p.ActiveUntil != nil
}

func seriesQRecentCommitLimit(pageSize int32) int32 {
	limit := pageSize * seriesQRecentCommitPageFactor
	if limit < seriesQRecentCommitMinLimit {
		return seriesQRecentCommitMinLimit
	}
	if limit > seriesQRecentCommitMaxLimit {
		return seriesQRecentCommitMaxLimit
	}
	return limit
}

func seriesBrowseRecentCommitLimit(p storage.SeriesListParams) int32 {
	limit := min(max(p.PageSize*seriesBrowseRecentCommitPageFactor, seriesBrowseRecentCommitMinLimit), seriesBrowseRecentCommitMaxLimit)
	if p.CursorTs != nil || p.Hardware != nil {
		return max(limit, seriesBrowseScopedCommitLimit)
	}
	return limit
}

// CreateAPIToken mints an api_token row with a generated id and returns the
// id. last_used_at and revoked_at start NULL. It returns
// storage.ErrLoginEnded when p.Login is no longer valid.
func (s *Store) CreateAPIToken(ctx context.Context, p storage.InsertAPITokenParams) (string, error) {
	id, err := genID()
	if err != nil {
		return "", err
	}
	id, err = s.q.InsertAPIToken(ctx, InsertAPITokenParams{
		ID: id, UserID: p.UserID, SessionVersion: p.SessionVersion, Name: p.Name,
		TokenHash: p.TokenHash, TokenPrefix: p.TokenPrefix, CreatedAt: p.CreatedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", storage.ErrLoginEnded
	}
	return id, err
}

// GetAPITokenByHash returns the token row with the given hash, or
// storage.ErrNotFound. The unique index on token_hash makes this the
// verification lookup.
func (s *Store) GetAPITokenByHash(ctx context.Context, tokenHash string) (storage.APIToken, error) {
	row, err := s.q.GetAPITokenByHash(ctx, tokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.APIToken{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.APIToken{}, err
	}
	return apiTokenFromRow(row), nil
}

// GetAPITokenAndUserByHash returns the token row with the given hash and its
// account, both read at the same moment, or storage.ErrNotFound.
func (s *Store) GetAPITokenAndUserByHash(ctx context.Context, tokenHash string) (storage.APIToken, storage.User, error) {
	row, err := s.q.GetAPITokenAndUserByHash(ctx, tokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.APIToken{}, storage.User{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.APIToken{}, storage.User{}, err
	}
	return apiTokenFromRow(row.ApiToken), userFromRow(row.ApiToken.UserID, row.Email, row.UserName,
		row.DisabledAt, row.SessionVersion, row.OidcIssuer, row.OidcSubject), nil
}

// ListAPITokensByUser returns a user's tokens, newest first (secrets included
// at this layer; the handler omits the hash). An empty result is not an error.
func (s *Store) ListAPITokensByUser(ctx context.Context, userID string) ([]storage.APIToken, error) {
	rows, err := s.q.ListAPITokensByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]storage.APIToken, 0, len(rows))
	for _, r := range rows {
		out = append(out, apiTokenFromRow(r))
	}
	return out, nil
}

// GetAPITokenByID returns one token row, or storage.ErrNotFound.
func (s *Store) GetAPITokenByID(ctx context.Context, id string) (storage.APIToken, error) {
	row, err := s.q.GetAPITokenByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.APIToken{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.APIToken{}, err
	}
	return apiTokenFromRow(row), nil
}

// apiTokenFromRow maps a generated ApiToken row to the storage DTO.
func apiTokenFromRow(r ApiToken) storage.APIToken {
	return storage.APIToken{
		ID: r.ID, UserID: r.UserID, Name: r.Name,
		TokenHash: r.TokenHash, TokenPrefix: r.TokenPrefix,
		CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, RevokedAt: r.RevokedAt,
	}
}

// TouchAPITokenLastUsed records a successful use of the token. Best-effort
// callers throttle and fire-and-forget; this is a plain update.
func (s *Store) TouchAPITokenLastUsed(ctx context.Context, id string, lastUsed time.Time) error {
	return s.q.TouchAPITokenLastUsed(ctx, TouchAPITokenLastUsedParams{ID: id, LastUsedAt: &lastUsed})
}

// RevokeAPIToken sets revoked_at, after which verification rejects the token.
// Idempotent for an existing row (a second call overwrites the timestamp);
// returns storage.ErrNotFound when no row has the id, so callers can
// distinguish a revoke from a typo.
func (s *Store) RevokeAPIToken(ctx context.Context, id string, revokedAt time.Time) error {
	rows, err := s.q.RevokeAPIToken(ctx, RevokeAPITokenParams{ID: id, RevokedAt: &revokedAt})
	if err != nil {
		return err
	}
	if rows == 0 {
		return storage.ErrNotFound
	}
	return nil
}

// SelectSeriesMembers returns the recent history membership tail of each
// fingerprint, grouped by fingerprint and ordered oldest commit first within
// each returned tail. Full history remains available through
// SelectHistoryForFingerprint.
func (s *Store) SelectSeriesMembers(ctx context.Context, p storage.SeriesMembersParams) ([]storage.HistoryRow, error) {
	params := SelectSeriesMembersParams{
		Fingerprints:        p.Fingerprints,
		ActiveSince:         p.ActiveSince,
		ActiveUntil:         p.ActiveUntil,
		PerFingerprintLimit: seriesMembersTailLimit,
	}
	if p.Through != nil {
		params.ThroughCommitTimestamp = &p.Through.CommitTimestamp
		params.ThroughResultID = &p.Through.ResultID
	}
	rows, err := s.q.SelectSeriesMembers(ctx, params)
	if err != nil {
		return nil, err
	}
	return seriesMembersRowsFromRows(rows), nil
}

// SelectSeriesPriorBoundaries implements storage.Store.
func (s *Store) SelectSeriesPriorBoundaries(ctx context.Context, bounds []storage.SeriesBoundaryQuery) ([]storage.SeriesBoundary, error) {
	if len(bounds) == 0 {
		return nil, nil
	}
	params := SelectSeriesPriorBoundariesParams{
		Fingerprints:     make([]string, len(bounds)),
		BeforeTimestamps: make([]time.Time, len(bounds)),
		BeforeIds:        make([]string, len(bounds)),
	}
	for i, b := range bounds {
		params.Fingerprints[i] = b.Fingerprint
		params.BeforeTimestamps[i] = b.Before.CommitTimestamp
		params.BeforeIds[i] = b.Before.ResultID
	}
	rows, err := s.q.SelectSeriesPriorBoundaries(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]storage.SeriesBoundary, 0, len(rows))
	for _, r := range rows {
		if r.CommitTimestamp == nil {
			continue // membership requires a commit timestamp
		}
		out = append(out, storage.SeriesBoundary{
			HistoryFingerprint: r.HistoryFingerprint, ResultID: r.ID,
			CommitTimestamp: *r.CommitTimestamp, Unit: r.Unit, ChangeAnnotations: r.ChangeAnnotations,
		})
	}
	return out, nil
}

// SelectCIReportRunsByCommits returns distinct runs for a normalized repository
// and commit SHAs, with commit metadata for baseline resolution.
func (s *Store) SelectCIReportRunsByCommits(ctx context.Context, repository string, shas []string) ([]storage.CIReportRunRow, error) {
	rows, err := s.q.SelectCIReportRunsByCommits(ctx, SelectCIReportRunsByCommitsParams{
		Repository: repository,
		Shas:       shas,
	})
	if err != nil {
		return nil, err
	}
	return ciReportRunRowsFromCommitRows(rows), nil
}

// SelectCIReportRunsByIDs returns distinct runs found for runIDs. Missing IDs
// simply contribute no rows; the service diagnoses them against the request.
func (s *Store) SelectCIReportRunsByIDs(ctx context.Context, runIDs []string) ([]storage.CIReportRunRow, error) {
	rows, err := s.q.SelectCIReportRunsByIDs(ctx, runIDs)
	if err != nil {
		return nil, err
	}
	return ciReportRunRowsFromIDRows(rows), nil
}

// GetCIReportCommit returns one commit's metadata, or storage.ErrNotFound.
func (s *Store) GetCIReportCommit(ctx context.Context, repository, sha string) (storage.CIReportCommitRow, error) {
	row, err := s.q.GetCIReportCommit(ctx, GetCIReportCommitParams{Repository: repository, Sha: sha})
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.CIReportCommitRow{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.CIReportCommitRow{}, err
	}
	return ciReportCommitFromGetRow(row), nil
}

// SelectLatestDefaultCommit returns the newest known default-branch commit for
// repository, using sha=fork_point_sha and timestamp/sha DESC ordering.
func (s *Store) SelectLatestDefaultCommit(ctx context.Context, repository string) (storage.CIReportCommitRow, error) {
	row, err := s.q.SelectLatestDefaultCommit(ctx, repository)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.CIReportCommitRow{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.CIReportCommitRow{}, err
	}
	return ciReportCommitFromLatestRow(row), nil
}

// SelectCIReportBaselineAncestry returns the starting commit and same-repository
// parents up to limit rows, in ancestry order.
func (s *Store) SelectCIReportBaselineAncestry(
	ctx context.Context,
	repository string,
	sha string,
	limit int32,
) ([]storage.CIReportCommitRow, error) {
	rows, err := s.q.SelectCIReportBaselineAncestry(ctx, SelectCIReportBaselineAncestryParams{
		Repository:    repository,
		Sha:           sha,
		AncestorLimit: limit,
	})
	if err != nil {
		return nil, err
	}
	return ciReportCommitRowsFromAncestryRows(rows), nil
}

// SelectCIReportDefaultBranchAncestryByTimestamp returns up to limit
// default-branch commits strictly ordered before (beforeTimestamp, beforeSHA).
func (s *Store) SelectCIReportDefaultBranchAncestryByTimestamp(
	ctx context.Context,
	repository string,
	beforeTimestamp time.Time,
	beforeSHA string,
	limit int32,
) ([]storage.CIReportCommitRow, error) {
	rows, err := s.q.SelectCIReportDefaultBranchAncestryByTimestamp(ctx, SelectCIReportDefaultBranchAncestryByTimestampParams{
		Repository:      repository,
		BeforeTimestamp: &beforeTimestamp,
		BeforeSha:       beforeSHA,
		AncestorLimit:   limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]storage.CIReportCommitRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, storage.CIReportCommitRow{
			CommitID:     row.CommitID,
			CommitSha:    row.CommitSha,
			Repository:   row.Repository,
			Parent:       row.Parent,
			ForkPointSha: row.ForkPointSha,
			Timestamp:    row.Timestamp,
			Message:      row.Message,
		})
	}
	return out, nil
}

// CountCIReportRows counts contender result rows before full report assembly.
func (s *Store) CountCIReportRows(ctx context.Context, runs []storage.CIReportRunKey) (int64, error) {
	runIDs, commitIDs := ciReportRunKeyArrays(runs)
	return s.q.CountCIReportRows(ctx, CountCIReportRowsParams{
		RunIds:    runIDs,
		CommitIds: commitIDs,
	})
}

// SelectCIReportCandidateRows loads only the facts needed to rank baseline runs.
func (s *Store) SelectCIReportCandidateRows(ctx context.Context, runs []storage.CIReportRunKey) ([]storage.CIReportCandidateRow, error) {
	runIDs, commitIDs := ciReportRunKeyArrays(runs)
	rows, err := s.q.SelectCIReportCandidateRows(ctx, SelectCIReportCandidateRowsParams{RunIds: runIDs, CommitIds: commitIDs})
	if err != nil {
		return nil, err
	}
	out := make([]storage.CIReportCandidateRow, len(rows))
	for i, row := range rows {
		var usable *time.Time
		if row.HasUsable {
			ts := row.UsableTimestamp
			usable = &ts
		}
		out[i] = storage.CIReportCandidateRow{
			RunID: row.RunID, CommitID: row.CommitID, HistoryFingerprint: row.HistoryFingerprint,
			ResultTimestamp: row.ResultTimestamp, UsableTimestamp: usable,
		}
	}
	return out, nil
}

// SelectCIReportRows returns all selected contender rows plus one deterministic
// baseline row per selected baseline run/commit/history fingerprint.
func (s *Store) SelectCIReportRows(ctx context.Context, runs []storage.CIReportRunKey, baselineRuns []storage.CIReportRunKey) ([]storage.CIReportResultRow, error) {
	runIDs, commitIDs := ciReportRunKeyArrays(runs)
	baselineRunIDs, baselineCommitIDs := ciReportRunKeyArrays(baselineRuns)
	rows, err := s.q.SelectCIReportRows(ctx, SelectCIReportRowsParams{
		ContenderRunIds:    runIDs,
		ContenderCommitIds: commitIDs,
		BaselineRunIds:     baselineRunIDs,
		BaselineCommitIds:  baselineCommitIDs,
	})
	if err != nil {
		return nil, err
	}
	return ciReportResultRowsFromRows(rows), nil
}

func ciReportRunKeyArrays(keys []storage.CIReportRunKey) ([]string, []string) {
	runIDs := make([]string, len(keys))
	commitIDs := make([]string, len(keys))
	for i, key := range keys {
		runIDs[i] = key.RunID
		commitIDs[i] = key.CommitID
	}
	return runIDs, commitIDs
}

func (s *Store) SelectTrackHistory(ctx context.Context, p storage.TrackQuery) ([]storage.TrackRow, error) {
	params := SelectTrackHistoryParams{
		BenchmarkID: p.BenchmarkID, Machine: p.Machine, Since: p.Since, Until: p.Until,
		Repository: p.Repository, SelectedUnit: p.Unit, Take: p.Take,
	}
	if p.Before.ResultID != "" {
		params.BeforeTime, params.BeforeID = &p.Before.CommitTimestamp, p.Before.ResultID
	}
	rows, err := s.q.SelectTrackHistory(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]storage.TrackRow, len(rows))
	for i, r := range rows {
		if p.Unit == "" {
			out[i].Unit = *r.Unit
			continue
		}
		out[i] = storage.TrackRow{
			ResultID: r.ID, CommitTimestamp: *r.CommitTime, Unit: *r.Unit, RunID: r.RunID,
			HardwareID: r.HardwareID, HistoryFingerprint: r.HistoryFingerprint, Data: r.Data, ContextTags: r.Tags,
		}
	}
	return out, nil
}
