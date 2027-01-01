package service

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIngesterCoalesceRetriesFollowerWhenLeaderCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ing := &Ingester{inflight: make(map[string]*inflightLookup)}
		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()

		var attempts atomic.Int32
		releaseRetry := make(chan struct{})

		leaderErr := make(chan error, 1)
		go func() {
			leaderErr <- ing.coalesce(leaderCtx, "same-run", func(retrying bool) error {
				assert.False(t, retrying, "initial leader must not be marked retrying")
				attempts.Add(1)
				<-leaderCtx.Done()
				return leaderCtx.Err()
			})
		}()
		synctest.Wait()
		require.Equal(t, int32(1), attempts.Load())

		followerErrs := make([]chan error, 2)
		for idx := range followerErrs {
			ch := make(chan error, 1)
			followerErrs[idx] = ch
			go func() {
				ch <- ing.coalesce(t.Context(), "same-run", func(retrying bool) error {
					assert.True(t, retrying, "promoted follower must be marked retrying so it bypasses HasRunCommitResult")
					attempts.Add(1)
					<-releaseRetry
					return nil
				})
			}()
		}
		synctest.Wait()
		require.Equal(t, int32(1), attempts.Load(), "followers must coalesce behind the active leader")

		cancelLeader()
		synctest.Wait()

		require.ErrorIs(t, <-leaderErr, context.Canceled)
		assert.Equal(t, int32(2), attempts.Load(), "one healthy follower must retry while the other coalesces behind it")
		assert.Empty(t, followerErrs[0])
		assert.Empty(t, followerErrs[1])

		close(releaseRetry)
		synctest.Wait()

		assert.NoError(t, <-followerErrs[0])
		assert.NoError(t, <-followerErrs[1])
		assert.Equal(t, int32(2), attempts.Load())
	})
}

func TestIngesterCoalesceRetriesFollowerWhenLeaderSwallowsCancelError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ing := &Ingester{inflight: make(map[string]*inflightLookup)}
		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()

		var attempts atomic.Int32
		leaderDone := make(chan error, 1)
		go func() {
			leaderDone <- ing.coalesce(leaderCtx, "swallowed-cancel", func(retrying bool) error {
				assert.False(t, retrying)
				attempts.Add(1)
				<-leaderCtx.Done()
				return nil
			})
		}()
		synctest.Wait()

		followerDone := make(chan error, 1)
		go func() {
			followerDone <- ing.coalesce(t.Context(), "swallowed-cancel", func(retrying bool) error {
				assert.True(t, retrying)
				attempts.Add(1)
				return nil
			})
		}()
		synctest.Wait()

		cancelLeader()
		synctest.Wait()

		assert.NoError(t, <-leaderDone)
		assert.NoError(t, <-followerDone)
		assert.Equal(t, int32(2), attempts.Load(), "healthy follower must retry when leader context ended")
	})
}
