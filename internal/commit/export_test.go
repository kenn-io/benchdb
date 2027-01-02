package commit

import "time"

// SetPageSize lets tests page through a short history.
func (b *Backfiller) SetPageSize(n int) { b.pageSize = n }

// SetClock lets tests let time pass for the release list.
func (p *GitHubProvider) SetClock(now func() time.Time) { p.now = now }
