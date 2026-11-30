package bot

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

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
