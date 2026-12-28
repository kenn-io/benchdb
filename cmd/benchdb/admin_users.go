package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/runtimeconfig"
	"go.kenn.io/benchdb/internal/storage"
)

type adminUserToggleConfig struct {
	DatabaseURL string
	Email       string
	Format      string
}

type adminUserDisableOutput struct {
	UserID        string    `json:"user_id"`
	Email         string    `json:"email"`
	DisabledAt    time.Time `json:"disabled_at"`
	RevokedTokens int64     `json:"revoked_tokens"`
}

type adminUserEnableOutput struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
}

var (
	runAdminUserDisable = runAdminUserDisableReal
	runAdminUserEnable  = runAdminUserEnableReal
)

func adminUsersCommand(stdout, stderr io.Writer) *cobra.Command {
	users := groupCommand("users", "Manage user accounts and access.")
	users.AddCommand(
		newAdminUsersDisableCommand(stdout, stderr, runAdminUserDisableConfig),
		newAdminUsersEnableCommand(stdout, stderr, runAdminUserEnableConfig),
	)
	return users
}

func newAdminUsersDisableCommand(
	stdout, stderr io.Writer,
	run func(context.Context, adminUserToggleConfig, io.Writer, io.Writer) error,
) *cobra.Command {
	cfg := adminUserToggleConfig{Format: "text"}
	cmd := configureCommand(&cobra.Command{
		Use:   "disable",
		Short: "Disable a user account, invalidate its sessions, and revoke its API tokens.",
		Args: func(cmd *cobra.Command, args []string) error {
			return parseAdminUserToggleArgs(cmd, args, &cfg)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), cfg, stdout, stderr)
		},
	})
	cmd.Flags().StringVar(&cfg.Email, "email", "", "email address of the user to disable")
	cmd.Flags().StringVar(&cfg.Format, "format", cfg.Format, "output format: text or json")
	return cmd
}

func newAdminUsersEnableCommand(
	stdout, stderr io.Writer,
	run func(context.Context, adminUserToggleConfig, io.Writer, io.Writer) error,
) *cobra.Command {
	cfg := adminUserToggleConfig{Format: "text"}
	cmd := configureCommand(&cobra.Command{
		Use:   "enable",
		Short: "Re-enable a previously disabled user account.",
		Args: func(cmd *cobra.Command, args []string) error {
			return parseAdminUserToggleArgs(cmd, args, &cfg)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), cfg, stdout, stderr)
		},
	})
	cmd.Flags().StringVar(&cfg.Email, "email", "", "email address of the user to enable")
	cmd.Flags().StringVar(&cfg.Format, "format", cfg.Format, "output format: text or json")
	return cmd
}

func parseAdminUserToggleArgs(cmd *cobra.Command, args []string, cfg *adminUserToggleConfig) error {
	if len(args) > 0 {
		return commandUsageError(cmd, "unexpected argument %q", args[0])
	}
	email, err := normalizeAdminTokenEmail(cfg.Email)
	if err != nil {
		return commandUsageError(cmd, "%s", err)
	}
	if cfg.Format != "text" && cfg.Format != "json" {
		return commandUsageError(cmd, "--format must be text or json")
	}
	databaseURL, dbErr := runtimeconfig.DatabaseURL(false)
	if dbErr != nil {
		return dbErr
	}
	cfg.Email = email
	cfg.DatabaseURL = databaseURL
	return nil
}

func runAdminUserDisableConfig(ctx context.Context, cfg adminUserToggleConfig, stdout, stderr io.Writer) error {
	out, err := runAdminUserDisable(ctx, cfg, stdout, stderr)
	if err != nil {
		return err
	}
	if cfg.Format == "json" {
		return writeJSONLine(stdout, out)
	}
	_, err = fmt.Fprintf(stdout, "disabled user %s (%s); revoked %d API token(s) and invalidated active sessions\n",
		out.Email, out.UserID, out.RevokedTokens)
	return err
}

func runAdminUserEnableConfig(ctx context.Context, cfg adminUserToggleConfig, stdout, stderr io.Writer) error {
	out, err := runAdminUserEnable(ctx, cfg, stdout, stderr)
	if err != nil {
		return err
	}
	if cfg.Format == "json" {
		return writeJSONLine(stdout, out)
	}
	_, err = fmt.Fprintf(stdout, "enabled user %s (%s)\n", out.Email, out.UserID)
	return err
}

func runAdminUserDisableReal(
	ctx context.Context,
	cfg adminUserToggleConfig,
	_ io.Writer,
	_ io.Writer,
) (adminUserDisableOutput, error) {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return adminUserDisableOutput{}, errors.New("connect database failed")
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return adminUserDisableOutput{}, errors.New("connect database failed")
	}
	store := db.NewStore(pool)
	user, revoked, err := store.DisableUserByEmail(ctx, cfg.Email, time.Now().UTC())
	if errors.Is(err, storage.ErrNotFound) {
		return adminUserDisableOutput{}, fmt.Errorf("user %q not found", cfg.Email)
	}
	if err != nil {
		return adminUserDisableOutput{}, fmt.Errorf("disable user: %w", err)
	}
	disabledAt := time.Now().UTC()
	if user.DisabledAt != nil {
		disabledAt = *user.DisabledAt
	}
	return adminUserDisableOutput{
		UserID:        user.ID,
		Email:         user.Email,
		DisabledAt:    disabledAt,
		RevokedTokens: revoked,
	}, nil
}

func runAdminUserEnableReal(
	ctx context.Context,
	cfg adminUserToggleConfig,
	_ io.Writer,
	_ io.Writer,
) (adminUserEnableOutput, error) {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return adminUserEnableOutput{}, errors.New("connect database failed")
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return adminUserEnableOutput{}, errors.New("connect database failed")
	}
	store := db.NewStore(pool)
	user, err := store.EnableUserByEmail(ctx, cfg.Email)
	if errors.Is(err, storage.ErrNotFound) {
		return adminUserEnableOutput{}, fmt.Errorf("user %q not found", cfg.Email)
	}
	if err != nil {
		return adminUserEnableOutput{}, fmt.Errorf("enable user: %w", err)
	}
	return adminUserEnableOutput{
		UserID: user.ID,
		Email:  user.Email,
	}, nil
}
