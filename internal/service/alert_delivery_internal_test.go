package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmailAlertDeliveryDeadlineUsesSingleBudget(t *testing.T) {
	now := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)

	t.Run("timeout without parent deadline", func(t *testing.T) {
		deadline, ok := emailAlertDeliveryDeadline(t.Context(), 3*time.Second, now)

		require.True(t, ok)
		assert.Equal(t, now.Add(3*time.Second), deadline)
	})

	t.Run("parent deadline earlier than timeout", func(t *testing.T) {
		parentDeadline := now.Add(2 * time.Second)
		ctx, cancel := context.WithDeadline(t.Context(), parentDeadline)
		defer cancel()

		deadline, ok := emailAlertDeliveryDeadline(ctx, 5*time.Second, now)

		require.True(t, ok)
		assert.Equal(t, parentDeadline, deadline)
	})

	t.Run("timeout earlier than parent deadline", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), now.Add(10*time.Second))
		defer cancel()

		deadline, ok := emailAlertDeliveryDeadline(ctx, 5*time.Second, now)

		require.True(t, ok)
		assert.Equal(t, now.Add(5*time.Second), deadline)
	})

	t.Run("no deadline when timeout disabled and parent lacks deadline", func(t *testing.T) {
		deadline, ok := emailAlertDeliveryDeadline(t.Context(), 0, now)

		require.False(t, ok)
		assert.True(t, deadline.IsZero())
	})

	t.Run("parent deadline when timeout disabled", func(t *testing.T) {
		parentDeadline := now.Add(2 * time.Second)
		ctx, cancel := context.WithDeadline(t.Context(), parentDeadline)
		defer cancel()

		deadline, ok := emailAlertDeliveryDeadline(ctx, 0, now)

		require.True(t, ok)
		assert.Equal(t, parentDeadline, deadline)
	})
}

func TestGithubRepositorySpec(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "https web url", raw: "https://github.com/org/repo", want: "org/repo"},
		{name: "https with trailing slash", raw: "https://github.com/org/repo/", want: "org/repo"},
		{name: "https clone url with .git", raw: "https://github.com/org/repo.git", want: "org/repo"},
		{name: "ssh clone url", raw: "git@github.com:org/repo", want: "org/repo"},
		{name: "ssh clone url with .git", raw: "git@github.com:org/repo.git", want: "org/repo"},
		{name: "non-github host", raw: "https://gitlab.com/org/repo", wantErr: true},
		{name: "missing repo segment", raw: "https://github.com/org", wantErr: true},
		{name: "bare .git repo name", raw: "https://github.com/org/.git", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := githubRepositorySpec(tt.raw)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFormatAlertValueUsesReadableScales(t *testing.T) {
	tests := []struct {
		value float64
		unit  string
		want  string
	}{
		{2.5, "s", "2.5 s"},
		{0.0021, "s", "2.1 ms"},
		{0.000047499, "s", "47.5 µs"},
		{3.2e-7, "s", "320 ns"},
		{1.53e9, "B/s", "1.53 GB/s"},
		{2.5e7, "B/s", "25 MB/s"},
		{512, "B/s", "512 B/s"},
		{12345.678, "items/s", "12,346 items/s"},
		{42, "", "42"},
		{1.018e6, "ns", "1.02 ms"},
		{1.299e9, "ns", "1.3 s"},
		{87.5, "ns", "87.5 ns"},
		{7.34e7, "B", "73.4 MB"},
		{2.5e6, "i/s", "2,500,000 i/s"},
		{-123456, "i/s", "-123,456 i/s"},
		{1234.5, "s", "1,234 s"},
		{0.99999, "s", "1 s"},
		{0.0000125, "x", "0.0000125 x"},
		{0, "s", "0 s"},
		{1e300, "x", "1e+300 x"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, formatAlertValue(tt.value, tt.unit), "%g %s", tt.value, tt.unit)
	}
}
