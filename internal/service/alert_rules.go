package service

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

// AlertRuleSpec is a requested alert rule. Omitted fields take their
// defaults: baseline fork_point, threshold 5, threshold_z 2, confirm_runs 2,
// enabled.
type AlertRuleSpec struct {
	Name        string   `json:"name"`
	Repository  string   `json:"repository"`
	Baseline    string   `json:"baseline,omitempty"`
	Threshold   *float64 `json:"threshold,omitempty"`
	ThresholdZ  *float64 `json:"threshold_z,omitempty"`
	ConfirmRuns *int     `json:"confirm_runs,omitempty"`
	RunReason   *string  `json:"run_reason,omitempty"`
	Enabled     *bool    `json:"enabled,omitempty"`
}

// AlertConfirmRunsDefault is how many consecutive scored runs a benchmark must
// regress in before a rule opens, unless the rule says otherwise. One run
// would alert on every blip; two matches the Benchmarks page's rule.
const AlertConfirmRunsDefault = 2

// alertConfirmRunsMax bounds confirm_runs; a longer wait defeats an alert.
const alertConfirmRunsMax = 10

// AlertRuleConfig is a validated alert rule with its defaults synced.
type AlertRuleConfig struct {
	Name        string
	Repository  string
	Baseline    string
	Threshold   float64
	ThresholdZ  float64
	ConfirmRuns int
	RunReason   *string
	Enabled     bool
}

// NormalizeAlertRule validates a rule and applies its defaults. Invalid
// fields return a *ValidationError.
func NormalizeAlertRule(in AlertRuleSpec) (AlertRuleConfig, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return AlertRuleConfig{}, &ValidationError{Message: "name is required"}
	}
	repository := strings.TrimSpace(commit.NormalizeRepoURL(strings.TrimSpace(in.Repository)))
	if !validAlertRuleRepository(repository) {
		return AlertRuleConfig{}, &ValidationError{Message: "repository is required"}
	}
	baseline := in.Baseline
	if baseline == "" {
		baseline = string(CIReportBaselineForkPoint)
	}
	if !validAlertBaseline(baseline) {
		return AlertRuleConfig{}, &ValidationError{Message: "invalid baseline"}
	}
	threshold, err := positiveOrDefault(in.Threshold, stats.PairwisePercentThresholdDefault, "threshold")
	if err != nil {
		return AlertRuleConfig{}, err
	}
	thresholdZ, err := positiveOrDefault(in.ThresholdZ, stats.ZScoreThresholdDefault, "threshold_z")
	if err != nil {
		return AlertRuleConfig{}, err
	}
	confirmRuns := AlertConfirmRunsDefault
	if in.ConfirmRuns != nil {
		confirmRuns = *in.ConfirmRuns
	}
	if confirmRuns < 1 || confirmRuns > alertConfirmRunsMax {
		return AlertRuleConfig{}, &ValidationError{
			Message: fmt.Sprintf("confirm_runs must be between 1 and %d", alertConfirmRunsMax),
		}
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var runReason *string
	if in.RunReason != nil {
		if trimmed := strings.TrimSpace(*in.RunReason); trimmed != "" {
			runReason = &trimmed
		}
	}
	return AlertRuleConfig{
		Name: name, Repository: repository, Baseline: baseline,
		Threshold: threshold, ThresholdZ: thresholdZ, ConfirmRuns: confirmRuns, RunReason: runReason,
		Enabled: enabled,
	}, nil
}

func positiveOrDefault(value *float64, fallback float64, field string) (float64, error) {
	v := fallback
	if value != nil {
		v = *value
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, &ValidationError{Message: field + " must be greater than zero"}
	}
	return v, nil
}

func validAlertRuleRepository(repo string) bool {
	if strings.Trim(repo, "/ \t\r\n") == "" {
		return false
	}
	// Credentials stripping on "https://user:pass@/" leaves "https:" after
	// trailing slashes are trimmed; reject scheme-only strings.
	if strings.HasSuffix(repo, ":") {
		return false
	}
	if scheme, rest, ok := strings.Cut(repo, "://"); ok {
		if strings.TrimSpace(scheme) == "" || strings.Trim(rest, "/ \t\r\n") == "" {
			return false
		}
	}
	return true
}

func validAlertBaseline(v string) bool {
	return v == string(CIReportBaselineForkPoint) ||
		v == string(CIReportBaselineParent) ||
		v == string(CIReportBaselineLatestDefault)
}

// AlertRuleEvaluationChanged reports whether cfg changes what a rule
// evaluates, so its state must reset. A new name or enabled flag does not.
func AlertRuleEvaluationChanged(rule storage.AlertRule, cfg AlertRuleConfig) bool {
	return rule.Repository != cfg.Repository ||
		rule.Baseline != cfg.Baseline ||
		rule.Threshold != cfg.Threshold ||
		rule.ThresholdZ != cfg.ThresholdZ ||
		rule.ConfirmRuns != cfg.ConfirmRuns ||
		!sameStringPtr(rule.RunReason, cfg.RunReason)
}

// AlertRuleSyncStore is the storage SyncAlertRules needs.
type AlertRuleSyncStore interface {
	ListAlertRulesByUser(ctx context.Context, userID string) ([]storage.AlertRule, error)
	CreateAlertRule(ctx context.Context, p storage.InsertAlertRuleParams) (storage.AlertRule, error)
	UpdateAlertRule(ctx context.Context, p storage.UpdateAlertRuleParams) (storage.AlertRule, error)
	DeleteAlertRule(ctx context.Context, id, userID string) error
}

// AlertRulesSynced counts what SyncAlertRules changed.
type AlertRulesSynced struct {
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Deleted   int `json:"deleted"`
	Unchanged int `json:"unchanged"`
}

// SyncAlertRules makes one owner's alert rules match specs exactly, matching
// rules by name. It creates missing rules, updates changed ones, and deletes
// the owner's rules that specs do not name, so the owner should be an account
// whose rules come only from this list. When the owner has several rules with
// one name, it keeps the oldest and deletes the rest. Every spec is validated,
// and names must be unique, before anything changes. Run it under
// db.Store.WithAlertRuleLock so overlapping syncs cannot create duplicates.
func SyncAlertRules(
	ctx context.Context, store AlertRuleSyncStore, ownerID string, specs []AlertRuleSpec, now time.Time,
) (AlertRulesSynced, error) {
	var synced AlertRulesSynced
	wanted := make([]AlertRuleConfig, 0, len(specs))
	names := make(map[string]bool, len(specs))
	for i, spec := range specs {
		cfg, err := NormalizeAlertRule(spec)
		if err != nil {
			return synced, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if names[cfg.Name] {
			return synced, &ValidationError{Message: fmt.Sprintf("rule %d: duplicate name %q", i+1, cfg.Name)}
		}
		names[cfg.Name] = true
		wanted = append(wanted, cfg)
	}
	existing, err := store.ListAlertRulesByUser(ctx, ownerID)
	if err != nil {
		return synced, fmt.Errorf("list alert rules: %w", err)
	}
	byName := make(map[string]storage.AlertRule, len(existing))
	// Oldest first, so the oldest of several same-named rules is kept.
	slices.SortFunc(existing, func(a, b storage.AlertRule) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	for _, rule := range existing {
		_, duplicate := byName[rule.Name]
		if !names[rule.Name] || duplicate {
			if err := store.DeleteAlertRule(ctx, rule.ID, ownerID); err != nil {
				return synced, fmt.Errorf("delete alert rule %q: %w", rule.Name, err)
			}
			synced.Deleted++
			continue
		}
		byName[rule.Name] = rule
	}
	for _, cfg := range wanted {
		rule, ok := byName[cfg.Name]
		if !ok {
			if _, err := store.CreateAlertRule(ctx, storage.InsertAlertRuleParams{
				UserID: ownerID, Name: cfg.Name, Repository: cfg.Repository, Baseline: cfg.Baseline,
				Threshold: cfg.Threshold, ThresholdZ: cfg.ThresholdZ, RunReason: cfg.RunReason,
				Enabled: cfg.Enabled, CreatedAt: now, ConfirmRuns: cfg.ConfirmRuns,
			}); err != nil {
				return synced, fmt.Errorf("create alert rule %q: %w", cfg.Name, err)
			}
			synced.Created++
			continue
		}
		reset := AlertRuleEvaluationChanged(rule, cfg)
		if !reset && rule.Enabled == cfg.Enabled {
			synced.Unchanged++
			continue
		}
		if _, err := store.UpdateAlertRule(ctx, storage.UpdateAlertRuleParams{
			ID: rule.ID, UserID: ownerID, Name: cfg.Name, Repository: cfg.Repository, Baseline: cfg.Baseline,
			Threshold: cfg.Threshold, ThresholdZ: cfg.ThresholdZ, RunReason: cfg.RunReason,
			Enabled: cfg.Enabled, UpdatedAt: now, ConfirmRuns: cfg.ConfirmRuns, ResetEvaluation: reset,
		}); err != nil {
			return synced, fmt.Errorf("update alert rule %q: %w", cfg.Name, err)
		}
		synced.Updated++
	}
	return synced, nil
}
