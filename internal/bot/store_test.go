package bot

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

func init() { testguard.Enable() }

func TestStoreGlobalEphemeralUserAndGroups(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Global persistent
	require.NoError(t, st.SetGlobalVar("death_count", "int", "3", false))
	v, found := st.GetGlobalVar("death_count", false)
	require.True(t, found)
	require.Equal(t, "3", v.Value)

	next, err := st.IncrementGlobalVar("death_count", 2, false)
	require.NoError(t, err)
	require.InDelta(t, 5.0, next, 0.001)

	require.Len(t, st.ListGlobalVars(false), 1)
	require.NoError(t, st.DeleteGlobalVar("death_count", false))
	_, found = st.GetGlobalVar("death_count", false)
	require.False(t, found)

	// Ephemeral
	require.NoError(t, st.SetGlobalVar("round", "int", "1", true))
	nextEph, err := st.IncrementGlobalVar("round", 4, true)
	require.NoError(t, err)
	require.InDelta(t, 5.0, nextEph, 0.001)
	require.Len(t, st.ListGlobalVars(true), 1)
	require.NoError(t, st.DeleteGlobalVar("round", true))
	require.Empty(t, st.ListGlobalVars(true))

	// User vars
	require.NoError(t, st.SetUserVar("Twitch", "u123", "points", "int", "100"))
	uv, found := st.GetUserVar("twitch", "u123", "points")
	require.True(t, found)
	require.Equal(t, "100", uv.Value)

	nextUser, err := st.IncrementUserVar("twitch", "u123", "points", 25)
	require.NoError(t, err)
	require.InDelta(t, 125.0, nextUser, 0.001)
	require.Len(t, st.ListUserVars("twitch", "u123"), 1)
	require.NoError(t, st.DeleteUserVar("twitch", "u123", "points"))
	_, found = st.GetUserVar("twitch", "u123", "points")
	require.False(t, found)

	// Groups
	require.NoError(t, st.AddUserToGroup("Regulars", "twitch", "u123", "Alice"))
	require.True(t, st.IsUserInGroup("regulars", "twitch", "u123"))
	require.False(t, st.IsUserInGroup("vip", "twitch", "u123"))
	require.Equal(t, []string{"Regulars"}, st.UserGroups("twitch", "u123"))
	require.Equal(t, []string{"Regulars"}, st.ListGroups())
	require.Len(t, st.ListGroupMembers("Regulars"), 1)

	require.NoError(t, st.RemoveUserFromGroup("Regulars", "twitch", "u123"))
	require.False(t, st.IsUserInGroup("Regulars", "twitch", "u123"))
}

func TestStoreConcurrentIncrement(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, _ = st.IncrementGlobalVar("hits", 1, true)
		})
	}
	wg.Wait()
	v, ok := st.GetGlobalVar("hits", true)
	require.True(t, ok)
	require.Equal(t, "20", v.Value)
}

func TestStoreListMutationsAndConcurrency(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Global persistent list
	require.NoError(t, st.SetGlobalVar("vip_shoutouts", "list", "GZClayground, FriendTwo", false))
	v, ok := st.GetGlobalVar("vip_shoutouts", false)
	require.True(t, ok)
	require.Equal(t, "list", v.Kind)
	require.Equal(t, `["GZClayground","FriendTwo"]`, v.Value)

	// list_add_unique honors case-insensitive vs case-sensitive
	items, err := st.MutateGlobalListVar("vip_shoutouts", "list_add_unique", "gzclayground", true, false)
	require.NoError(t, err)
	require.Equal(t, []string{"GZClayground", "FriendTwo"}, items)

	items, err = st.MutateGlobalListVar("vip_shoutouts", "list_add_unique", "gzclayground", false, false)
	require.NoError(t, err)
	require.Equal(t, []string{"GZClayground", "FriendTwo", "gzclayground"}, items)

	// list_remove case-insensitive removes both GZClayground and gzclayground
	items, err = st.MutateGlobalListVar("vip_shoutouts", "list_remove", "GZCLAYGROUND", true, false)
	require.NoError(t, err)
	require.Equal(t, []string{"FriendTwo"}, items)

	// list_append allows duplicates; list_clear empties
	items, err = st.MutateGlobalListVar("vip_shoutouts", "list_append", "FriendTwo", true, false)
	require.NoError(t, err)
	require.Equal(t, []string{"FriendTwo", "FriendTwo"}, items)

	items, err = st.MutateGlobalListVar("vip_shoutouts", "list_clear", "", true, false)
	require.NoError(t, err)
	require.Empty(t, items)

	// User list mutations
	items, err = st.MutateUserListVar("twitch", "u42", "badges", "list_add_unique", "Founder", true)
	require.NoError(t, err)
	require.Equal(t, []string{"Founder"}, items)
	items, err = st.MutateUserListVar("twitch", "u42", "badges", "list_add_unique", "founder", true)
	require.NoError(t, err)
	require.Equal(t, []string{"Founder"}, items)

	// Concurrent atomic list_add_unique on ephemeral session list
	var wg sync.WaitGroup
	for i := range 25 {
		idx := i
		wg.Go(func() {
			_, mErr := st.MutateGlobalListVar("shouted_out", "list_add_unique", fmt.Sprintf("user_%d", idx%5), true, true)
			require.NoError(t, mErr)
		})
	}
	wg.Wait()
	sv, ok := st.GetGlobalVar("shouted_out", true)
	require.True(t, ok)
	require.Len(t, config.ParseBotList(sv.Value), 5)
}

func TestStoreOnChangeCallback(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var calls int
	var lastVal string
	st.SetOnChange(func() {
		// Verify callback runs outside Store.mu so reading the store does not deadlock.
		v, _ := st.GetGlobalVar("shouted_out", true)
		mu.Lock()
		calls++
		lastVal = v.Value
		mu.Unlock()
	})

	require.NoError(t, st.SetGlobalVar("vip", "string", "ok", false))
	_, err = st.MutateGlobalListVar("shouted_out", "list_add_unique", "alice", true, true)
	require.NoError(t, err)
	_, err = st.IncrementGlobalVar("counter", 1, true)
	require.NoError(t, err)
	require.NoError(t, st.SetUserVar("twitch", "u1", "notes", "string", "hi"))
	_, err = st.MutateUserListVar("twitch", "u1", "tags", "list_add_unique", "vip", true)
	require.NoError(t, err)
	st.ClearEphemeralVars()

	mu.Lock()
	require.Equal(t, 6, calls)
	require.Empty(t, lastVal)
	mu.Unlock()

	// After Close(), no further notifications are delivered.
	require.NoError(t, st.Close())
	st.ClearEphemeralVars()
	mu.Lock()
	require.Equal(t, 6, calls)
	mu.Unlock()
}

func TestStoreGroupLifecycleAndBulkUserVars(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Empty group lifecycle + case-insensitive matching
	require.False(t, st.GroupExists("VIPs"))
	require.NoError(t, st.AddGroup("VIPs"))
	require.True(t, st.GroupExists("vips"))
	require.Equal(t, []string{"VIPs"}, st.ListGroups())

	// Add users & query by ID or userName
	require.NoError(t, st.AddUserToGroup("VIPs", "twitch", "u1", "Alice"))
	require.NoError(t, st.AddUserToGroup("Mods", "twitch", "u2", "Bob"))
	require.True(t, st.IsUserInGroup("vips", "twitch", "u1"))
	require.True(t, st.IsUserInGroupByName("VIPs", "twitch", "alice"))
	require.Equal(t, []string{"Mods", "VIPs"}, st.ListGroups())

	// Remove by name and clear group without deleting group definition
	require.NoError(t, st.RemoveUserFromGroupByName("vips", "twitch", "ALICE"))
	require.False(t, st.IsUserInGroup("VIPs", "twitch", "u1"))
	require.True(t, st.GroupExists("VIPs"))

	require.NoError(t, st.AddUserToGroup("VIPs", "twitch", "u3", "Charlie"))
	require.NoError(t, st.ClearGroup("vips"))
	require.Empty(t, st.ListGroupMembers("VIPs"))
	require.True(t, st.GroupExists("VIPs"))

	require.NoError(t, st.DeleteGroup("vips"))
	require.False(t, st.GroupExists("VIPs"))
	require.Equal(t, []string{"Mods"}, st.ListGroups())

	// Bulk user variable listing and key-wide deletion
	require.NoError(t, st.SetUserVar("twitch", "u1", "points", "int", "10"))
	require.NoError(t, st.SetUserVar("twitch", "u2", "points", "int", "25"))
	require.NoError(t, st.SetUserVar("youtube", "y1", "points", "int", "5"))
	require.NoError(t, st.SetUserVar("twitch", "u1", "other", "string", "keep"))

	twPoints := st.ListUserVarsByKey("twitch", "points")
	require.Len(t, twPoints, 2)
	allPoints := st.ListUserVarsByKey("", "points")
	require.Len(t, allPoints, 3)

	require.NoError(t, st.DeleteAllUserVarsByKey("twitch", "points"))
	require.Empty(t, st.ListUserVarsByKey("twitch", "points"))
	require.Len(t, st.ListUserVarsByKey("youtube", "points"), 1)
	otherVal, ok := st.GetUserVar("twitch", "u1", "other")
	require.True(t, ok)
	require.Equal(t, "keep", otherVal.Value)
}

func TestStoreGlobalVarChangeCallback(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var changes []GlobalVarChange
	st.SetOnGlobalVarChange(func(ch GlobalVarChange) {
		// Verify callback runs outside Store.mu.
		_ = st.ListGlobalVars(ch.Ephemeral)
		mu.Lock()
		changes = append(changes, ch)
		mu.Unlock()
	})

	require.NoError(t, st.SetGlobalVar("score", "int", "10", false))
	_, err = st.IncrementGlobalVar("score", 5, false)
	require.NoError(t, err)
	require.NoError(t, st.DeleteGlobalVar("score", false))
	_, err = st.MutateGlobalListVar("vips", "list_add_unique", "Alice", true, true)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, changes, 4)

	require.Equal(t, "score", changes[0].Key)
	require.False(t, changes[0].HasOld)
	require.Equal(t, "10", changes[0].NewValue)

	require.True(t, changes[1].HasOld)
	require.Equal(t, "10", changes[1].OldValue)
	require.Equal(t, "15", changes[1].NewValue)

	require.True(t, changes[2].Deleted)
	require.Equal(t, "15", changes[2].OldValue)

	require.Equal(t, "vips", changes[3].Key)
	require.True(t, changes[3].Ephemeral)
	require.Equal(t, `["Alice"]`, changes[3].NewValue)
}

func TestStoreQuotesCountersAndBatchUserVarIncrements(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Quotes CRUD
	require.Equal(t, 0, st.QuoteCount())
	_, err = st.AddQuote("twitch", "u1", "Alice", "Chess", "   ")
	require.Error(t, err)

	q1, err := st.AddQuote("twitch", "u1", "Alice", "Chess", "First quote")
	require.NoError(t, err)
	q2, err := st.AddQuote("twitch", "u2", "Bob", "Valorant", "Second quote")
	require.NoError(t, err)
	require.Equal(t, 2, st.QuoteCount())

	got, ok := st.GetQuote(q1)
	require.True(t, ok)
	require.Equal(t, "First quote", got.Quote)
	require.Equal(t, "Alice", got.UserName)
	require.Equal(t, "Chess", got.GameName)

	rnd, ok := st.GetRandomQuote()
	require.True(t, ok)
	require.Contains(t, []int{q1, q2}, rnd.ID)

	deleted, err := st.DeleteQuote(q1)
	require.NoError(t, err)
	require.True(t, deleted)
	require.Equal(t, 1, st.QuoteCount())
	_, ok = st.GetQuote(q1)
	require.False(t, ok)

	// Reward user counters
	require.NoError(t, st.IncrementRewardUserCounter("rw-1", "u1", "alice", "Alice"))
	require.NoError(t, st.IncrementRewardUserCounter("rw-1", "u1", "alice", "Alice"))
	require.NoError(t, st.IncrementRewardUserCounter("rw-1", "u2", "bob", "Bob"))
	counters := st.GetRewardUserCounters("rw-1")
	require.Len(t, counters, 2)
	require.Equal(t, "u1", counters[0].UserID)
	require.Equal(t, 2, counters[0].Count)
	require.Equal(t, 1, counters[1].Count)

	// Batch user variable increments
	require.NoError(t, st.IncrementUsersVar("twitch", []string{"u1", "u2"}, "points", 5))
	require.NoError(t, st.IncrementAllUsersVar("twitch", "points", 2))
	u1v, ok := st.GetUserVar("twitch", "u1", "points")
	require.True(t, ok)
	require.Equal(t, "7", u1v.Value)
	u2v, ok := st.GetUserVar("twitch", "u2", "points")
	require.True(t, ok)
	require.Equal(t, "7", u2v.Value)
}

func TestStoreSessionVarsPersistAcrossReopen(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "bot_state.db")

	st, err := OpenStore(dbPath)
	require.NoError(t, err)

	// Seeding defaults via SetGlobalVarIfAbsent must not set SessionLastActive.
	require.NoError(t, st.SetGlobalVarIfAbsent("deaths", "int", "0", true))
	require.True(t, st.SessionLastActive().IsZero())

	// Explicit session mutations (string, int increment, list mutation, undeclared var) persist and touch SessionLastActive.
	require.NoError(t, st.SetGlobalVar("declared_str", "string", "boss1", true))
	_, err = st.IncrementGlobalVar("deaths", 3, true)
	require.NoError(t, err)
	_, err = st.MutateGlobalListVar("shouted_out", "list_add_unique", "Alice", true, true)
	require.NoError(t, err)
	require.NoError(t, st.SetGlobalVar("undeclared_flag", "bool", "true", true))
	require.False(t, st.SessionLastActive().IsZero())

	// Metadata persists across reopen.
	liveAt := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	startedAt := time.Date(2026, 12, 11, 19, 30, 0, 0, time.UTC)
	require.NoError(t, st.SetSessionID(42))
	require.NoError(t, st.SetSessionStartedAt(startedAt))
	require.NoError(t, st.SetStreamLastLive(liveAt))
	require.NoError(t, st.Close())

	reopened, err := OpenStore(dbPath)
	require.NoError(t, err)
	defer func() { _ = reopened.Close() }()

	require.Equal(t, int64(42), reopened.SessionID())
	require.Equal(t, startedAt, reopened.SessionStartedAt())
	require.Equal(t, liveAt, reopened.StreamLastLive())
	require.False(t, reopened.SessionLastActive().IsZero())

	vDeaths, ok := reopened.GetGlobalVar("deaths", true)
	require.True(t, ok)
	require.Equal(t, "3", vDeaths.Value)
	vStr, ok := reopened.GetGlobalVar("declared_str", true)
	require.True(t, ok)
	require.Equal(t, "boss1", vStr.Value)
	vList, ok := reopened.GetGlobalVar("shouted_out", true)
	require.True(t, ok)
	require.Equal(t, `["Alice"]`, vList.Value)
	vUndec, ok := reopened.GetGlobalVar("undeclared_flag", true)
	require.True(t, ok)
	require.Equal(t, "true", vUndec.Value)

	// ResetSessionState atomically clears session_vars, seeds defaults, and commits metadata.
	newStarted := time.Date(2026, 12, 11, 21, 0, 0, 0, time.UTC)
	newLive := time.Date(2026, 12, 11, 21, 5, 0, 0, time.UTC)
	require.NoError(t, reopened.ResetSessionState([]VarEntry{
		{Key: "deaths", Kind: "int", Value: "0"},
		{Key: "shouted_out", Kind: "list", Value: "[]"},
	}, &SessionMetaUpdate{
		UpdateSessionID:         true,
		SessionID:               99,
		UpdateSessionStartedAt:  true,
		SessionStartedAt:        newStarted,
		UpdateSessionLastActive: true,
		SessionLastActive:       time.Time{},
		UpdateStreamLastLive:    true,
		StreamLastLive:          newLive,
	}))
	require.Equal(t, int64(99), reopened.SessionID())
	require.Equal(t, newStarted, reopened.SessionStartedAt())
	require.Equal(t, newLive, reopened.StreamLastLive())
	require.True(t, reopened.SessionLastActive().IsZero())
	require.Len(t, reopened.ListGlobalVars(true), 2)
	_, ok = reopened.GetGlobalVar("undeclared_flag", true)
	require.False(t, ok)

	// ClearEphemeralVars clears persisted session_vars across reopen.
	reopened.ClearEphemeralVars()
	require.Empty(t, reopened.ListGlobalVars(true))
	require.NoError(t, reopened.Close())

	// Closed store returns errors from ResetSessionState and ClearEphemeralVarsWithError without notifying.
	var notified int
	reopened.SetOnChange(func() { notified++ })
	require.Error(t, reopened.ClearEphemeralVarsWithError())
	require.Error(t, reopened.ResetSessionState([]VarEntry{{Key: "deaths", Kind: "int", Value: "0"}}, nil))
	require.Equal(t, 0, notified)

	reopened2, err := OpenStore(dbPath)
	require.NoError(t, err)
	defer func() { _ = reopened2.Close() }()
	require.Empty(t, reopened2.ListGlobalVars(true))
}

func TestStoreStreamIdentityYouTubeCanonicalization(t *testing.T) {
	t.Parallel()

	const ucID = "UCAbCdEf1234567890abcd"
	const ucIDOtherCase = "UCabcdef1234567890abcd"
	wantHandle := "youtube:@alice"
	for _, raw := range []string{"@alice", "alice", "https://www.youtube.com/@alice", "https://m.youtube.com/@alice", "youtube.com/@alice", "https://youtube.com/@alice/live", "https://youtube.com/@alice/streams"} {
		require.Equal(t, wantHandle, NormalizeStreamIdentity("youtube", raw), "input=%q", raw)
	}
	require.Equal(t, "youtube:@m.alice", NormalizeStreamIdentity("youtube", "m.alice"))
	require.Equal(t, "youtube:@www.alice", NormalizeStreamIdentity("youtube", "www.alice"))
	require.False(t, StreamIdentityMatches("youtube:@alice", "youtube", "m.alice"))
	require.False(t, StreamIdentityMatches("youtube:@alice", "youtube", "www.alice"))

	// Exact case preservation for YouTube channel IDs (UC...) and video URLs.
	wantUC := "youtube:channel/" + ucID
	require.Equal(t, wantUC, NormalizeStreamIdentity("youtube", ucID))
	require.Equal(t, wantUC, NormalizeStreamIdentity("youtube", "https://www.youtube.com/channel/"+ucID))
	require.Equal(t, wantUC, NormalizeStreamIdentity("youtube", "https://www.youtube.com/channel/"+ucID+"/live"))
	require.False(t, StreamIdentityMatches(wantUC, "youtube", ucIDOtherCase))

	// Singleton identity token preserves UC channel ID case before canonicalization.
	require.True(t, StreamIdentityMatches("youtube:"+ucID, "youtube", ucID))
	require.False(t, StreamIdentityMatches("youtube:"+ucID, "youtube", ucIDOtherCase))

	// Video URLs canonicalize by exact case-sensitive video ID and stay distinct from channels/handles.
	const vid = "AbCdEf12345"
	wantVid := "youtube:video:" + vid
	for _, raw := range []string{
		"https://www.youtube.com/watch?v=" + vid,
		"https://www.youtube.com/live/" + vid,
		"https://youtu.be/" + vid,
		"https://www.youtube.com/shorts/" + vid,
	} {
		require.Equal(t, wantVid, NormalizeStreamIdentity("youtube", raw), "video input=%q", raw)
	}
	require.False(t, StreamIdentityMatches(wantVid, "youtube", "https://www.youtube.com/watch?v=abcdef12345"))
	require.False(t, StreamIdentityMatches(wantVid, "youtube", "@"+vid))
	require.False(t, StreamIdentityMatches(wantVid, "youtube", ucID))
	// Bare lowercase uc... is treated as a handle rather than an uppercase UC channel ID.
	lowerHandle := "uc1234567890abcdefghij"
	require.Equal(t, "youtube:@"+lowerHandle, NormalizeStreamIdentity("youtube", lowerHandle))
	require.Equal(t, "youtube:@"+lowerHandle, NormalizeStreamIdentity("youtube", "@"+lowerHandle))
	require.True(t, StreamIdentityMatches("youtube:@"+lowerHandle, "youtube", lowerHandle))

	merged := MergeStreamIdentities("", "twitch:Alice", "youtube:https://www.youtube.com/@alice/live", "youtube:@alice")
	require.Equal(t, `["twitch:alice","youtube:@alice"]`, merged)

	// Legacy raw stored tokens still match canonical inputs.
	require.True(t, StreamIdentityMatches("youtube:https://www.youtube.com/@alice", "youtube", "@alice"))
	require.True(t, StreamIdentityMatches("youtube:https://www.youtube.com/@alice", "youtube", "alice"))
	require.True(t, StreamIdentityMatches("youtube:channel/"+ucID, "youtube", ucID))
	require.False(t, StreamIdentityMatches("youtube:@alice", "youtube", "@bob"))

	require.True(t, StreamIdentityMatchesAny("youtube:https://www.youtube.com/@alice", "youtube:@alice"))
	require.False(t, StreamIdentityMatchesAny("youtube:@alice", "youtube:@bob"))

	// Custom channel URLs (/c/, /user/, custom path) remain idempotent across MergeStreamIdentities and StreamIdentityMatches.
	for _, tc := range []struct {
		url  string
		want string
	}{
		{url: "https://www.youtube.com/c/Alice", want: "youtube:c/alice"},
		{url: "https://www.youtube.com/c/Alice/live", want: "youtube:c/alice"},
		{url: "https://www.youtube.com/user/Alice", want: "youtube:user/alice"},
		{url: "https://www.youtube.com/CustomPath/live", want: "youtube:youtube.com/custompath"},
	} {
		tok := NormalizeStreamIdentity("youtube", tc.url)
		require.Equal(t, tc.want, tok, "url=%q", tc.url)
		require.Equal(t, tc.want, NormalizeStreamIdentity("youtube", strings.TrimPrefix(tok, "youtube:")), "idempotent=%q", tok)
		mergedCustom := MergeStreamIdentities("", tok)
		require.Equal(t, `["`+tc.want+`"]`, mergedCustom)
		require.True(t, StreamIdentityMatches(mergedCustom, "youtube", tc.url), "round-trip=%q", tc.url)
	}
}
