// Package storage defines the persistence port the service layer depends on: the
// Store interface, its data-transfer types, and the not-found sentinel. The
// service speaks these port types and never imports the concrete adapter or its
// driver, so the analysis core stays independent of the storage backend.
// internal/db is the Postgres/sqlc adapter that implements Store.
//
// The DTOs are deliberately persistence-shaped, not API-shaped: jsonb columns
// are raw []byte, related entities are flat columns, and absent values are
// nil pointers. The service assembles the API responses (decoding JSON,
// computing the single value summary, nesting hardware/commit) from these rows.
package storage

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned by the single-row lookups when the requested row does
// not exist. The adapter maps its driver's no-rows signal to this sentinel so
// the service never sees a backend-specific error; the service maps it in turn
// to its own not-found error for the API layer.
var ErrNotFound = errors.New("storage: entity not found")

// ErrConflict marks a unique submission-key race that the service resolves by lookup.
var ErrConflict = errors.New("storage: entity conflict")

// ErrValueTooLong marks a value that exceeds a column's or an index's limit.
var ErrValueTooLong = errors.New("storage: the value is too long to store")

// ErrRunFinalized rejects new measurements after a report seals the run.
var ErrRunFinalized = errors.New("benchmark run is finalized")

// ErrUserDisabled rejects sign-in for disabled accounts.
var ErrUserDisabled = errors.New("user account is disabled")

// ErrLoginEnded rejects token minting when the account was disabled or signed
// out after the login was checked.
var ErrLoginEnded = errors.New("user account is disabled or the login has ended")

// ErrEmailConflict rejects binding a new OIDC subject to an email already owned
// by another account.
var ErrEmailConflict = errors.New("email address is already associated with another account")

// RunReport preserves a completed evaluation independently of live measurements.
type RunReport struct {
	Evaluation  int
	ResultIDs   []string
	EvaluatedAt time.Time
	Report      []byte
	Summary     []byte
}

// Store is the persistence port: the get-or-create operations and reads the
// ingestion and read services need. Implementations own primary-key generation,
// so the insert-params types below carry no ID.
type Store interface {
	VerdictStore
	FinalizeRunReport(context.Context, string, []string, func(context.Context, Store) (RunReport, error)) (RunReport, error)
	ReevaluateRunReport(context.Context, string, func(context.Context, Store, RunReport, int) (RunReport, error)) (RunReport, error)
	GetRunReport(context.Context, string, int) (RunReport, error)
	RunReportSummaries(context.Context, []string, bool) (map[string][]byte, error)
	// SelectRunResultIDs reads logical measurements independently of report grouping.
	SelectRunResultIDs(context.Context, string) ([]string, error)
	ListResultArtifacts(ctx context.Context, resultID string) ([]ArtifactMetadata, error)
	GetOrCreateCase(ctx context.Context, name string, tags []byte) (string, error)
	GetOrCreateContext(ctx context.Context, tags []byte) (string, error)
	GetOrCreateInfo(ctx context.Context, tags []byte) (string, error)
	GetOrCreateHardware(ctx context.Context, p InsertHardwareParams) (string, error)
	GetOrCreateCommit(ctx context.Context, p InsertCommitParams) (string, error)
	// UpsertDefaultBranchCommit inserts a default-branch commit or promotes an
	// existing off-branch or unknown commit row to the default branch.
	UpsertDefaultBranchCommit(ctx context.Context, p InsertCommitParams) (string, error)
	// GetCommitID returns the id of the commit row with the given sha and
	// (normalized) repository URL. Missing row -> ErrNotFound. The ingester
	// uses it to short-circuit GitHub enrichment for known commits.
	GetCommitID(ctx context.Context, sha, repository string) (string, error)
	// GetCommitState returns the id, sha, timestamp, and fork point of the
	// commit row with the given sha and repository. Missing row -> ErrNotFound.
	GetCommitState(ctx context.Context, sha, repository string) (CommitState, error)
	// HasRunCommitResult reports whether runID already has an active result
	// attached to commitID.
	HasRunCommitResult(ctx context.Context, runID, commitID string) (bool, error)
	// FirstMissingAncestor follows default-branch parents from sha and returns
	// the first commit not stored as a default-branch commit, or "" when complete.
	FirstMissingAncestor(ctx context.Context, repository, sha string, limit int32) (string, error)
	// FullCommitSHA returns the full SHA of the repository's only stored commit
	// that starts with prefix, in lowercase. None or several ->
	// ErrNotFound.
	FullCommitSHA(ctx context.Context, prefix, repository string) (string, error)
	InsertBenchmarkResult(ctx context.Context, p InsertBenchmarkResultParams) (string, error)
	GetBenchmarkResultBySubmissionKey(ctx context.Context, key string) (SubmissionResult, error)
	// UpdateBenchmarkResultChangeAnnotations stores what update returns for the
	// result's current change_annotations. It reads and writes them under the
	// run lock, so overlapping updates apply one after the other. Missing row ->
	// ErrNotFound.
	UpdateBenchmarkResultChangeAnnotations(ctx context.Context, id string, update func(current []byte) ([]byte, error)) error
	// DeleteBenchmarkResult hard-deletes one result row. Missing row -> ErrNotFound.
	DeleteBenchmarkResult(ctx context.Context, id string) error
	GetBenchmarkResultByID(ctx context.Context, id string) (BenchmarkResult, error)
	GetBenchmarkResultDetail(ctx context.Context, id string) (ResultDetailRow, error)
	SelectTrackHistory(ctx context.Context, p TrackQuery) ([]TrackRow, error)
	SelectHistoryForFingerprint(ctx context.Context, fingerprint string) ([]HistoryRow, error)
	SelectHistoryForBenchmark(ctx context.Context, benchmarkID string) ([]BenchmarkHistoryRow, error)
	// SelectHistoryForFingerprintsAsOf returns the history of every requested
	// fingerprint up to asOf, ordered by fingerprint and then commit time. It
	// omits the tags and commit messages, which scoring does not use.
	SelectHistoryForFingerprintsAsOf(ctx context.Context, fingerprints []string, asOf time.Time) ([]HistoryRow, error)
	// SelectTrendSeries lists every series that can have a history member in
	// the time bounds. Some may have none, so callers check the rows.
	SelectTrendSeries(ctx context.Context, p TrendSeriesParams) ([]TrendSeriesRow, error)
	// SelectTrendRows returns the requested fingerprints' history members at
	// their newest commits, ordered by fingerprint and then commit time. Rows
	// carry only the measurements, their time, the commit, and the run tag.
	SelectTrendRows(ctx context.Context, p TrendRowsParams) (TrendRows, error)
	// CountCommitsBetween counts, for each range, the commits after its earlier
	// one, up to and including its later one. It leaves out a range whose
	// history is not stored completely or is longer than limit.
	CountCommitsBetween(ctx context.Context, repository string, ranges []CommitRange, limit int) (map[CommitRange]int, error)
	GetResultForCompare(ctx context.Context, id string) (CompareResultRow, error)
	SelectResultsForCompare(ctx context.Context, ids []string) ([]CompareResultRow, error)
	SelectBenchmarkResults(ctx context.Context, p ListResultsParams) ([]ResultListRow, error)
	SelectRecentRuns(ctx context.Context, p RecentRunsParams) ([]RecentRunRow, error)
	SelectRepositories(ctx context.Context) ([]RepositoryRow, error)
	// SelectBenchmarkMachines returns the machines with a stored benchmark
	// track, by name, within repository when it is not nil.
	SelectBenchmarkMachines(ctx context.Context, repository *string) ([]string, error)
	SelectSeriesPage(ctx context.Context, p SeriesListParams) ([]SeriesPageRow, error)
	SelectSeriesMembers(ctx context.Context, p SeriesMembersParams) ([]HistoryRow, error)
	// SelectSeriesPriorBoundaries returns, for each bound, the latest history
	// member of that fingerprint ordered strictly before the bound that marks a
	// distribution change or carries a selected baseline. Bounds with no such
	// member return no row.
	SelectSeriesPriorBoundaries(ctx context.Context, bounds []SeriesBoundaryQuery) ([]SeriesBoundary, error)
	// SelectBenchmarkList reads a benchmark page, its scope's status counts,
	// and whether statuses are pending, all from one database snapshot.
	SelectBenchmarkList(ctx context.Context, p BenchmarkListParams) (BenchmarkList, error)
	SelectCIReportRunsByCommits(ctx context.Context, repository string, shas []string) ([]CIReportRunRow, error)
	SelectCIReportRunsByIDs(ctx context.Context, runIDs []string) ([]CIReportRunRow, error)
	GetCIReportCommit(ctx context.Context, repository, sha string) (CIReportCommitRow, error)
	SelectLatestDefaultCommit(ctx context.Context, repository string) (CIReportCommitRow, error)
	SelectCIReportBaselineAncestry(ctx context.Context, repository, sha string, limit int32) ([]CIReportCommitRow, error)
	SelectCIReportDefaultBranchAncestryByTimestamp(ctx context.Context, repository string, beforeTimestamp time.Time, beforeSHA string, limit int32) ([]CIReportCommitRow, error)
	CountCIReportRows(ctx context.Context, runs []CIReportRunKey) (int64, error)
	SelectCIReportCandidateRows(ctx context.Context, runs []CIReportRunKey) ([]CIReportCandidateRow, error)
	SelectCIReportRows(ctx context.Context, runs []CIReportRunKey, baselineRuns []CIReportRunKey) ([]CIReportResultRow, error)
	CountBenchmarkResults(ctx context.Context) (int64, error)
}

// Dashboard is a stored dashboard. Definition is its JSON document.
type Dashboard struct {
	Name       string
	Definition []byte
	UpdatedAt  time.Time
}

// InsertHardwareParams is the natural-key and payload columns for get-or-create
// of a hardware row. The caller supplies the precomputed Hash; the adapter
// generates the primary key.
type InsertHardwareParams struct {
	Type              string
	Name              string
	Hash              string
	ArchitectureName  *string
	KernelName        *string
	OsName            *string
	OsVersion         *string
	CpuModelName      *string
	CpuL1dCacheBytes  *int32
	CpuL1iCacheBytes  *int32
	CpuL2CacheBytes   *int32
	CpuL3CacheBytes   *int32
	CpuCoreCount      *int32
	CpuThreadCount    *int32
	CpuFrequencyMaxHz *int64
	MemoryBytes       *int64
	GpuCount          *int32
	GpuProductNames   []string
	Info              []byte
	OptionalInfo      []byte
}

// CommitState is the stored classification of a commit row.
type CommitState struct {
	ID           string
	Sha          string
	Parent       *string
	Branch       *string
	Timestamp    *time.Time
	ForkPointSha *string
}

// InsertCommitParams is the columns for get-or-create of a commit row, keyed on
// (Sha, Repository). The adapter generates the primary key.
type InsertCommitParams struct {
	Sha          string
	Parent       *string
	Repository   string
	Message      string
	AuthorName   string
	AuthorLogin  *string
	AuthorAvatar *string
	Timestamp    *time.Time
	Branch       *string
	ForkPointSha *string
}

// UnknownCommitCandidateParams bounds the repair scan for commit rows that were
// first inserted without Git metadata. Repository and cursor values are already
// normalized by callers; the storage adapter matches stored values exactly.
type UnknownCommitCandidateParams struct {
	Repository      *string
	AfterRepository *string
	AfterSha        *string
	LimitPlusOne    int32
}

// UnknownCommitCandidate is the minimal key material needed by the repair
// worker to look up commit metadata externally.
type UnknownCommitCandidate struct {
	ID         string
	Sha        string
	Repository string
}

// UpdateUnknownCommitParams is the metadata payload for defensively filling an
// unknown commit row. The adapter only updates rows that are still unknown.
type UpdateUnknownCommitParams struct {
	ID           string
	Parent       *string
	Message      string
	AuthorName   string
	AuthorLogin  *string
	AuthorAvatar *string
	Timestamp    time.Time
	Branch       *string
	ForkPointSha *string
}

// InsertBenchmarkResultParams is the columns for a new benchmark_result row.
// The adapter generates the primary key, so callers leave it out.
type InsertBenchmarkResultParams struct {
	CaseID                  string
	ContextID               string
	InfoID                  string
	HardwareID              string
	RunID                   string
	RunTags                 []byte
	RunReason               *string
	CommitID                *string
	CommitRepoUrl           string
	HistoryFingerprint      string
	Timestamp               time.Time
	Unit                    *string
	TimeUnit                *string
	BatchID                 *string
	Iterations              *int32
	Error                   []byte
	Data                    []*float64
	Times                   []*float64
	Mean                    *float64
	Min                     *float64
	Max                     *float64
	Median                  *float64
	Q1                      *float64
	Q3                      *float64
	Stdev                   *float64
	Iqr                     *float64
	Validation              []byte
	OptionalBenchmarkInfo   []byte
	ChangeAnnotations       []byte
	SubmissionKey           *string
	SubmissionPayloadSHA256 *string
}

// SubmissionResult is the replay identity stored for an idempotency key.
type SubmissionResult struct {
	ID                 string
	RunID              string
	HistoryFingerprint string
	PayloadSHA256      string
}

// APIToken is a row of the api_token table: a user-attributed write-auth
// credential. Only the SHA-256 hash and the 8-char display prefix of the
// secret are stored; the plaintext exists only at mint time.
type APIToken struct {
	ID          string
	UserID      string
	Name        string
	TokenHash   string
	TokenPrefix string
	CreatedAt   time.Time
	LastUsedAt  *time.Time
	RevokedAt   *time.Time
}

// Login is proof that a person's access was checked: their account, and its
// session version at that moment. It stops being valid when the account is
// disabled or signed out, because both raise the version.
type Login struct {
	UserID         string
	SessionVersion int64
}

// InsertAPITokenParams is the columns for minting a token row, and the login
// that asks for it. The adapter generates the primary key; revoked_at and
// last_used_at start NULL.
type InsertAPITokenParams struct {
	Login
	Name        string
	TokenHash   string
	TokenPrefix string
	CreatedAt   time.Time
}

const (
	AlertRuleStateInactive = "inactive"
	AlertRuleStateOpen     = "open"

	AlertEventKindOpened   = "opened"
	AlertEventKindResolved = "resolved"

	AlertDeliveryStatusPending   = "pending"
	AlertDeliveryStatusDelivered = "delivered"
	AlertDeliveryStatusFailed    = "failed"
)

// AlertRule is a user-owned scheduled alert configuration. Evaluation reuses
// CI-report baseline and threshold semantics; delivery integrations are kept
// outside this first persisted state model.
type AlertRule struct {
	ID              string
	UserID          string
	Name            string
	Repository      string
	Baseline        string
	Threshold       float64
	ThresholdZ      float64
	RunReason       *string
	Enabled         bool
	State           string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LastEvaluatedAt *time.Time
	// ReportStartAt is the finalize time of the newest run when the rule
	// started scoring runs. It is nil before then and after a change to what
	// the rule evaluates.
	ReportStartAt *time.Time
	// ConfirmRuns is how many consecutive scored runs a benchmark must
	// regress in before the rule opens.
	ConfirmRuns int
	// RegressionStreaks maps each benchmark series that regressed in the
	// latest scored run to how many scored runs in a row it has regressed.
	RegressionStreaks map[string]int
}

// InsertAlertRuleParams is the column payload for creating an alert rule. The
// data layer generates ID; State starts inactive and LastEvaluatedAt starts nil.
type InsertAlertRuleParams struct {
	UserID      string
	Name        string
	Repository  string
	Baseline    string
	Threshold   float64
	ThresholdZ  float64
	RunReason   *string
	Enabled     bool
	CreatedAt   time.Time
	ConfirmRuns int
}

// UpdateAlertRuleParams replaces the editable fields of a user-owned rule.
// Missing or wrong-owner rows map to ErrNotFound.
type UpdateAlertRuleParams struct {
	ID          string
	UserID      string
	Name        string
	Repository  string
	Baseline    string
	Threshold   float64
	ThresholdZ  float64
	RunReason   *string
	Enabled     bool
	UpdatedAt   time.Time
	ConfirmRuns int
	// ResetEvaluation clears stale state when the selector or thresholds change.
	ResetEvaluation bool
}

// UpdateAlertRuleEvaluationParams records an evaluation timestamp and current
// state after the evaluator has decided whether an alert is open or inactive.
type UpdateAlertRuleEvaluationParams struct {
	ID          string
	State       string
	EvaluatedAt time.Time
}

// TouchAlertRuleEvaluationParams records an evaluation timestamp only when the
// evaluator's rule snapshot still matches the persisted enabled rule.
type TouchAlertRuleEvaluationParams struct {
	ID          string
	State       string
	Repository  string
	Baseline    string
	Threshold   float64
	ThresholdZ  float64
	RunReason   *string
	EvaluatedAt time.Time
	// ScoredRun, when set, records that run as scored with the touch.
	ScoredRun *ScoredAlertRun
	// LeaseToken, when set, makes the touch apply only for that lease's holder.
	LeaseToken *string
	// ConfirmRuns is part of the snapshot the touch requires.
	ConfirmRuns int
	// RegressionStreaks, when non-nil, replaces the rule's streaks.
	RegressionStreaks map[string]int
}

// ScoredAlertRun is a finalized run a rule has scored.
type ScoredAlertRun struct {
	RunID       string
	FinalizedAt time.Time
}

type AlertRuleTouch struct {
	Rule    AlertRule
	Touched bool
}

// AlertEvent records alert state transitions for audit/history and future
// notification delivery. It intentionally stores a compact summary rather than
// the full CI report payload.
type AlertEvent struct {
	ID           string
	RuleID       string
	Kind         string
	Status       string
	StatusReason string
	RunID        *string
	CommitSHA    *string
	Repository   string
	ReportURL    string
	Summary      []byte
	CreatedAt    time.Time
}

// InsertAlertEventParams is the column payload for an alert state-transition
// event. The adapter generates ID.
type InsertAlertEventParams struct {
	RuleID       string
	Kind         string
	Status       string
	StatusReason string
	RunID        *string
	CommitSHA    *string
	ReportURL    string
	Summary      []byte
	CreatedAt    time.Time
}

// TransitionAlertRuleParams atomically changes a rule state and records the
// state-transition event only if the rule is still in FromState.
type TransitionAlertRuleParams struct {
	ID           string
	FromState    string
	ToState      string
	Repository   string
	Baseline     string
	Threshold    float64
	ThresholdZ   float64
	RunReason    *string
	EventKind    string
	Status       string
	StatusReason string
	RunID        *string
	CommitSHA    *string
	ReportURL    string
	Summary      []byte
	EvaluatedAt  time.Time
	// ScoredRun, when set, records the run that caused the transition as
	// scored with it.
	ScoredRun *ScoredAlertRun
	// LeaseToken, when set, makes the transition apply only for that lease's
	// holder.
	LeaseToken *string
	// ConfirmRuns is part of the snapshot the transition requires.
	ConfirmRuns int
	// RegressionStreaks replaces the rule's streaks.
	RegressionStreaks map[string]int
}

type AlertRuleTransition struct {
	Rule         AlertRule
	Event        *AlertEvent
	Transitioned bool
}

type ListAlertEventsParams struct {
	RuleID string
	Limit  int32
}

// SelectAlertRunsParams selects the finalized runs a started rule has not
// scored, oldest first and at most Limit.
type SelectAlertRunsParams struct {
	RuleID string
	Limit  int32
}

// MarkAlertRunPendingParams marks a run as waiting on commit metadata. It
// applies only for the lease holder while the rule still has the given
// settings.
type MarkAlertRunPendingParams struct {
	RuleID      string
	RunID       string
	AttemptedAt time.Time
	LeaseToken  string
	Repository  string
	Baseline    string
	Threshold   float64
	ThresholdZ  float64
	RunReason   *string
	ConfirmRuns int
}

// AlertCandidateRun is a finalized run a rule scores. Late means a run
// finalized after it was already scored, so its outcome is out of date.
type AlertCandidateRun struct {
	RunID       string
	CommitSHA   string
	FinalizedAt time.Time
	Late        bool
}

// AlertDelivery is the durable delivery ledger row for one alert event and one
// delivery target. The joined Event payload lets channel workers send without a
// second lookup.
type AlertDelivery struct {
	ID            string
	EventID       string
	Event         AlertEvent
	Channel       string
	Target        string
	Status        string
	AttemptCount  int32
	LastAttemptAt *time.Time
	NextAttemptAt *time.Time
	DeliveredAt   *time.Time
	LastError     *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// EnqueueAlertDeliveriesParams creates missing delivery rows for stored alert
// events and a single channel/target pair. Existing rows are left untouched so
// retries and delivered state remain idempotent.
type EnqueueAlertDeliveriesParams struct {
	Channel   string
	Target    string
	Limit     int32
	CreatedAt time.Time
}

// ClaimPendingAlertDeliveriesParams selects due deliveries and leases them in a
// single atomic statement. LeaseUntil is the timestamp claimed rows are hidden
// until; a sender that crashes before recording an outcome leaves the row
// re-eligible once the lease passes.
type ClaimPendingAlertDeliveriesParams struct {
	Channel    string
	Target     string
	Now        time.Time
	LeaseUntil time.Time
	Limit      int32
}

type MarkAlertDeliveryDeliveredParams struct {
	ID          string
	AttemptedAt time.Time
}

type MarkAlertDeliveryFailedParams struct {
	ID            string
	Error         string
	AttemptedAt   time.Time
	NextAttemptAt time.Time
}

// User is the subset of a "user" row the auth layer reads: identity and
// lifecycle fields for sessions and tokens, never the password hash.
type User struct {
	ID         string
	Email      string
	Name       string
	DisabledAt *time.Time
	// SessionVersion is the only version whose session cookies are accepted.
	SessionVersion int64
	OIDCIssuer     *string
	OIDCSubject    *string
}

// Login returns a login for the account as it was when u was read. The caller
// must have checked that the account is enabled.
func (u User) Login() Login {
	return Login{UserID: u.ID, SessionVersion: u.SessionVersion}
}

// BenchmarkResult is a stored result row read by primary key, with its foreign
// keys but no joins. The read service uses its history fingerprint to resolve a
// result's series; the persistence round-trip is also verified against it.
type BenchmarkResult struct {
	ID                      string
	CaseID                  string
	ContextID               string
	InfoID                  string
	HardwareID              string
	RunID                   string
	RunTags                 []byte
	RunReason               *string
	CommitID                *string
	CommitRepoUrl           string
	HistoryFingerprint      string
	Timestamp               time.Time
	Unit                    *string
	TimeUnit                *string
	BatchID                 *string
	Iterations              *int32
	Error                   []byte
	Data                    []*float64
	Times                   []*float64
	Mean                    *float64
	Min                     *float64
	Max                     *float64
	Median                  *float64
	Q1                      *float64
	Q3                      *float64
	Stdev                   *float64
	Iqr                     *float64
	Validation              []byte
	OptionalBenchmarkInfo   []byte
	ChangeAnnotations       []byte
	SubmissionKey           *string
	SubmissionPayloadSHA256 *string
}

// ResultDetailRow is a stored result joined to its case, context, info,
// hardware, and (optional) commit, for the result-detail read endpoint.
// Case/context/info/hardware are NOT NULL foreign keys; the commit columns are
// nil for a result submitted without a commit.
type ResultDetailRow struct {
	ID                    string
	RunID                 string
	RunTags               []byte
	RunReason             *string
	BatchID               *string
	Timestamp             time.Time
	CommitRepoUrl         string
	HistoryFingerprint    string
	Unit                  *string
	TimeUnit              *string
	Iterations            *int32
	Error                 []byte
	Data                  []*float64
	Times                 []*float64
	Mean                  *float64
	Min                   *float64
	Max                   *float64
	Median                *float64
	Q1                    *float64
	Q3                    *float64
	Stdev                 *float64
	Iqr                   *float64
	Validation            []byte
	OptionalBenchmarkInfo []byte
	ChangeAnnotations     []byte
	CaseID                string
	CaseName              string
	CaseTags              []byte
	ContextTags           []byte
	InfoTags              []byte
	HardwareID            string
	HardwareType          string
	HardwareName          string
	HardwareHash          string
	CommitID              *string
	CommitSha             *string
	CommitRepository      *string
	CommitMessage         *string
	CommitTimestamp       *time.Time
	CommitIsDefaultBranch bool
}

// BenchmarkHistoryRow is one fingerprint-local history member with the
// logical benchmark and fleet identity needed to group it for presentation.
type BenchmarkHistoryRow struct {
	HistoryRow
	BenchmarkID  string
	CaseID       string
	CaseName     string
	CaseTags     []byte
	ContextTags  []byte
	HardwareID   string
	HardwareType string
	Repository   string
}

// HistoryRow is one member of a fingerprint's history series: a non-errored,
// default-branch, commit-joined result. The read service computes the plotted
// single value summary from Unit and Data. Data is dense ([]float64, not the
// nullable-element storage shape): membership excludes errored results, and only
// errored results can hold null elements.
type HistoryRow struct {
	ID                 string
	HistoryFingerprint string
	Timestamp          time.Time
	Unit               *string
	Mean               *float64
	Data               []float64
	RunTags            []byte
	InfoTags           []byte
	ChangeAnnotations  []byte
	// OptionalBenchmarkInfo is the result's optional_benchmark_info object,
	// which can carry the practical tolerance that status scoring honors.
	OptionalBenchmarkInfo []byte
	HardwareHash          string
	HardwareName          string
	CommitSha             string
	CommitRepository      string
	CommitMessage         string
	CommitTimestamp       *time.Time
	// RunTag is the value of the run tag that TrendRowsParams asks for.
	RunTag string
}

// CompareResultRow is the per-result input to the compare endpoint: SVS inputs,
// the history fingerprint, the run id, and the timestamps used as the baseline
// execution cutoff. CommitID/CommitTimestamp are nil for a result
// submitted without a commit.
type CompareResultRow struct {
	OptionalBenchmarkInfo []byte
	ID                    string
	Timestamp             time.Time
	RunID                 string
	HistoryFingerprint    string
	Unit                  *string
	Data                  []*float64
	Error                 []byte
	CommitID              *string
	CommitTimestamp       *time.Time
}

// ListResultsParams is the filter + pagination input for the list endpoint. Nil
// filters are unconstrained; Cursor bounds id < Cursor; PageSize caps the rows.
type ListResultsParams struct {
	RunID     *string
	BatchID   *string
	RunReason *string
	Earliest  *time.Time
	Latest    *time.Time
	Cursor    *string
	PageSize  int32
}

// ResultListRow is the minimal per-item row for the list endpoint. The service
// computes the single value summary and has_error from Unit/Data/Error; the
// commit columns are nil for a result without a commit.
type ResultListRow struct {
	ID                    string
	RunID                 string
	RunReason             *string
	RunTags               []byte
	BatchID               *string
	Timestamp             time.Time
	Unit                  *string
	Data                  []*float64
	Error                 []byte
	HistoryFingerprint    string
	CommitRepoUrl         string
	CaseName              string
	CaseTags              []byte
	CommitSha             *string
	CommitRepository      *string
	CommitMessage         *string
	CommitAuthorName      *string
	CommitAuthorLogin     *string
	CommitAuthorAvatar    *string
	CommitTimestamp       *time.Time
	CommitIsDefaultBranch bool
}

// RecentRunsParams selects a page of matching runs, newest first.
type RecentRunsParams struct {
	Search         string
	Offset         int32
	PageSize       int32
	Repository     *string
	NeedsAttention bool
}

// RepositoryRow is one repository with benchmark commits.
type RepositoryRow struct {
	Repository string
}

// RecentRunRow is one grouped run for the landing dashboard. Counts are exact
// for the returned run IDs; commit columns are nil when the latest result in the
// run was submitted without commit metadata.
type RecentRunRow struct {
	RunID              string
	FirstResultAt      time.Time
	LastResultAt       time.Time
	ResultCount        int64
	ErrorCount         int64
	SeriesCount        int64
	BatchCount         int64
	MachineNames       []string
	LatestResultID     string
	RunReason          *string
	RunTags            []byte
	LatestBatchID      *string
	Repository         string
	CommitSha          *string
	CommitRepository   *string
	CommitMessage      *string
	CommitAuthorName   *string
	CommitAuthorLogin  *string
	CommitAuthorAvatar *string
	CommitTimestamp    *time.Time
	// CommitIsDefaultBranch reports that the run's commit is on the default
	// branch.
	CommitIsDefaultBranch bool
}

// SeriesListParams filters and paginates the series list. Nil filters are
// unconstrained; the cursor bounds the (commit timestamp, fingerprint) pair
// under the list's (timestamp DESC, fingerprint DESC) total order.
type SeriesListParams struct {
	Q           *string
	Hardware    *string
	Repository  *string
	Fingerprint *string
	ActiveSince *time.Time
	ActiveUntil *time.Time
	CursorTs    *time.Time
	CursorFp    *string
	PageSize    int32
}

// SeriesMembersParams selects a bounded recent tail for each requested
// fingerprint. Active bounds apply before the per-fingerprint tail limit.
type SeriesMembersParams struct {
	Fingerprints []string
	ActiveSince  *time.Time
	ActiveUntil  *time.Time
	// Through keeps members ordered at or before this result, before the tail
	// limit applies, so an older page row is scored against its own history.
	Through *SeriesMemberBound
}

// TrendSeriesParams selects the series of one repository on one machine.
// TrendSeriesParams selects series of one repository. Without Machines, every
// machine counts.
type TrendSeriesParams struct {
	Repository string
	Machines   []string
	Since      *time.Time
	Until      *time.Time
}

// TrendSeriesRow names a series: its benchmark and the context it ran in.
type TrendSeriesRow struct {
	HistoryFingerprint string
	HardwareName       string
	HardwareHash       string
	CaseName           string
	CaseTags           []byte
	ContextTags        []byte
}

// TrendRowsParams selects history members on one shared commit axis: the newest
// Commits commits, within the time bounds, at which any fingerprint has a member.
// Of the fingerprints with a member there, only the first Series are read.
// With a RunTag, only results that have a text, number, or boolean under this run
// tag count, for the commits too.
type TrendRowsParams struct {
	Fingerprints []string
	RunTag       string
	Since        *time.Time
	Until        *time.Time
	Commits      int
	Series       int
}

// TrendRows is the answer to TrendRowsParams. OlderCommits reports that the time
// bounds hold more commits. Each row's CommitMessage is only the first line,
// because every series repeats it.
type TrendRows struct {
	Rows         []HistoryRow
	OlderCommits bool
}

// CommitRange names two commits of one repository by their hashes.
type CommitRange struct {
	Earlier string
	Later   string
}

// SeriesBoundaryQuery asks for the boundary in force just before Before in
// one fingerprint's history.
type SeriesBoundaryQuery struct {
	Fingerprint string
	Before      SeriesMemberBound
}

// SeriesBoundary is a history member that starts a segment, with the
// annotations that make it one.
type SeriesBoundary struct {
	HistoryFingerprint string
	ResultID           string
	CommitTimestamp    time.Time
	Unit               *string
	ChangeAnnotations  []byte
}

// SeriesMemberBound is a member's position in history order: commit time,
// then result ID.
type SeriesMemberBound struct {
	CommitTimestamp time.Time
	ResultID        string
}

// SeriesPageRow is one series in the list: identity plus the newest-commit
// member of its history. Membership is the same as HistoryRow (non-errored,
// default-branch, commit-joined with a non-null commit timestamp), so
// LatestCommitTimestamp is always present. CaseTags/ContextTags are raw jsonb.
// LatestData/LatestUnit feed the latest single value summary; PointCount counts
// the members. The service derives status and assembles the API shape.
// LatestData is dense ([]float64, not the nullable-element storage shape):
// membership excludes errored results, and only errored results can hold null
// elements.
type SeriesPageRow struct {
	HistoryFingerprint    string
	LatestResultID        string
	LatestResultTimestamp time.Time
	LatestCommitSha       string
	LatestCommitTimestamp time.Time
	CommitRepoUrl         string
	LatestUnit            *string
	LatestData            []float64
	PointCount            int64
	CaseName              string
	CaseTags              []byte
	ContextTags           []byte
	HardwareID            string
	HardwareName          string
	HardwareType          string
	HardwareHash          string
}

// BenchmarkListParams filters and paginates logical benchmarks from their
// stored machine tracks. Hardware keeps one machine's track; the active window
// keeps tracks whose latest commit falls inside it. BenchmarkID is the exact
// stable identity filter. Pages run in status order, regressions first, then
// by name and ID.
type BenchmarkListParams struct {
	Q           *string
	Hardware    *string
	Repository  *string
	BenchmarkID *string
	ActiveSince *time.Time
	ActiveUntil *time.Time
	Status      *string
	Cursor      *BenchmarkCursor
	PageSize    int32
}

// BenchmarkList is one benchmark page read from a single snapshot.
// StatusCounts counts every benchmark in the page's scope by status, ignoring
// the status filter, cursor and page size. Pending reports that a queued
// recompute can still change benchmarks in the repository filter. More
// reports that another page follows.
type BenchmarkList struct {
	Rows         []BenchmarkPageRow
	StatusCounts map[string]int64
	Pending      bool
	More         bool
}

// BenchmarkCursor is the last row of the previous benchmark page.
type BenchmarkCursor struct {
	Status string
	Name   string
	ID     string
}

// BenchmarkPageRow is one logical benchmark (case + repository) aggregated
// over its machine tracks in scope: the worst status, the shared unit (nil
// when the tracks do not share one), and the latest result across tracks.
// PointCount counts the tracks' history points inside the active window.
// PreviewTracks is the JSON array of each track's stored preview, by machine.
// ChangePercent and ChangeMachine come from the track that sets Status, and
// are nil when the tracks do not share a unit or that track has no change.
type BenchmarkPageRow struct {
	BenchmarkID           string
	Repository            string
	CaseName              string
	CaseTags              []byte
	Unit                  *string
	Status                string
	ChangePercent         *float64
	ChangeMachine         *string
	MachineNames          []string
	PointCount            int64
	PreviewTracks         []byte
	LatestResultID        string
	LatestResultTimestamp time.Time
	LatestCommitSha       string
	LatestCommitTimestamp time.Time
	LatestUnit            *string
	LatestData            []float64
}

// CIReportRunRow is one distinct benchmark run selected for PR/CI reporting,
// with the contender commit metadata needed to resolve baseline candidates.
type CIReportRunRow struct {
	RunID              string
	RunTags            []byte
	RunReason          *string
	CommitRepoURL      string
	CommitID           *string
	CommitSha          *string
	CommitRepository   *string
	CommitParent       *string
	CommitForkPointSha *string
	CommitTimestamp    *time.Time
	CommitMessage      *string
}

// CIReportRunKey identifies the selected result rows for a run on one exact
// commit. run_id alone is not unique across commits in existing BenchDB data.
type CIReportRunKey struct {
	RunID    string
	CommitID string
}

// CIReportCommitRow is commit metadata used while resolving CI report baseline
// candidates. Timestamp stays nullable because unknown commits are persisted.
type CIReportCommitRow struct {
	CommitID     string
	CommitSha    string
	Repository   string
	Parent       *string
	ForkPointSha *string
	Timestamp    *time.Time
	Message      string
}

// CIReportCandidateRow summarizes one fingerprint in a baseline candidate run.
// Ranking needs its latest result time (including failed measurements) and its
// latest non-errored result time, without sample payloads or display dimensions.
type CIReportCandidateRow struct {
	RunID              string
	CommitID           string
	HistoryFingerprint string
	ResultTimestamp    time.Time
	UsableTimestamp    *time.Time
}

// CIReportResultRow is a report result joined to display identity, hardware,
// and optional commit metadata. The service compares rows by run_id and
// history_fingerprint, decodes JSON, and computes single value summaries.
type CIReportResultRow struct {
	OptionalBenchmarkInfo []byte
	ResultID              string
	RunID                 string
	ResultTimestamp       time.Time
	HistoryFingerprint    string
	CaseName              string
	CaseTags              []byte
	ContextTags           []byte
	InfoTags              []byte
	HardwareID            string
	HardwareType          string
	HardwareName          string
	HardwareHash          string
	CommitID              *string
	CommitSha             *string
	CommitRepository      *string
	CommitParent          *string
	CommitForkPointSha    *string
	CommitTimestamp       *time.Time
	Unit                  *string
	Data                  []*float64
	Error                 []byte
	ChangeAnnotations     []byte
}

type TrackQuery struct {
	BenchmarkID  string
	Machine      string // An empty name selects only the unnamed machine.
	Repository   *string
	Since, Until time.Time
	Unit         string
	Before       SeriesMemberBound
	Take         int32
}

// TrackRow contains only Unit during unit discovery.
type TrackRow struct {
	SeriesMemberBound
	Unit, RunID, HardwareID, HistoryFingerprint string
	Data                                        []float64
	ContextTags                                 []byte
}
