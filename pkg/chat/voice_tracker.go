package chat

import (
	"strings"
	"sync"
)

// ChatterVoiceSelectOptions configures session-aware chatter voice selection.
type ChatterVoiceSelectOptions struct {
	Platform        string
	UserName        string
	DisplayName     string
	AvailableVoices []string
	DefaultVoice    string
	SmartGender     bool
	UnknownPolicy   string
	Pronouns        *PronounCache
	ReservedVoices  []string
	Commit          bool
}

type chatterVoiceAssignment struct {
	voiceID  string
	lastUsed uint64
}

// ChatterVoiceTracker tracks active chatter-to-voice assignments within a streaming/listening
// session to avoid assigning colliding voices to different active chatters while using each
// chatter's deterministic hash as their preferred home slot.
type ChatterVoiceTracker struct {
	mu          sync.Mutex
	seq         uint64
	assignments map[string]chatterVoiceAssignment
}

// NewChatterVoiceTracker creates a new session chatter voice tracker.
func NewChatterVoiceTracker() *ChatterVoiceTracker {
	return &ChatterVoiceTracker{
		assignments: make(map[string]chatterVoiceAssignment),
	}
}

// Reset clears all active session chatter voice assignments (e.g. on new stream session or engine reload).
func (t *ChatterVoiceTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	clear(t.assignments)
	t.seq = 0
	t.mu.Unlock()
}

// Commit pins handle on platform to voiceID for the active session.
func (t *ChatterVoiceTracker) Commit(platform, handle, voiceID string) {
	if t == nil {
		return
	}
	normHandle := normalizeChatterHandle(handle, "")
	voice := strings.TrimSpace(voiceID)
	if normHandle == "" || voice == "" {
		return
	}
	key := makeChatterKey(platform, normHandle)
	if key == "" {
		return
	}

	t.mu.Lock()
	if t.assignments == nil {
		t.assignments = make(map[string]chatterVoiceAssignment)
	}
	t.seq++
	t.assignments[key] = chatterVoiceAssignment{
		voiceID:  voice,
		lastUsed: t.seq,
	}
	t.mu.Unlock()
}

// Select resolves a chatter's voice using their deterministic FNV-1a hash as their preferred home
// slot, probing forward in the same gender pool when another active chatter in the session has
// already claimed that voice (or when soft-reserving default/override voices). If the entire
// pool is saturated, it chooses the least-used / least-recently-used voice.
func (t *ChatterVoiceTracker) Select(opts ChatterVoiceSelectOptions) string {
	chatterKey, pool, startIdx, fallbackVoice := resolveTargetChatterPool(
		opts.Platform,
		opts.UserName,
		opts.DisplayName,
		opts.AvailableVoices,
		opts.DefaultVoice,
		opts.SmartGender,
		opts.UnknownPolicy,
		opts.Pronouns,
	)
	if len(pool) == 0 {
		return fallbackVoice
	}
	if t == nil || chatterKey == "" {
		return pool[startIdx]
	}

	poolByCanon := make(map[string]string, len(pool))
	for _, v := range pool {
		if ck := CanonicalVoicePoolKey(v); ck != "" {
			poolByCanon[ck] = v
		}
	}

	reservedSet := make(map[string]bool, len(opts.ReservedVoices))
	for _, rv := range opts.ReservedVoices {
		if ck := CanonicalVoicePoolKey(rv); ck != "" {
			reservedSet[ck] = true
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.assignments == nil {
		t.assignments = make(map[string]chatterVoiceAssignment)
	}

	// Keep existing pinned assignment for this chatter if it is still valid for their current target pool.
	if existing, ok := t.assignments[chatterKey]; ok {
		if matched, inPool := poolByCanon[CanonicalVoicePoolKey(existing.voiceID)]; inPool {
			if opts.Commit {
				t.seq++
				t.assignments[chatterKey] = chatterVoiceAssignment{
					voiceID:  matched,
					lastUsed: t.seq,
				}
			}
			return matched
		}
	}

	activeCounts := make(map[string]int, len(t.assignments))
	activeLastUsed := make(map[string]uint64, len(t.assignments))
	for k, a := range t.assignments {
		if k == chatterKey {
			continue
		}
		ck := CanonicalVoicePoolKey(a.voiceID)
		if ck == "" {
			continue
		}
		activeCounts[ck]++
		if a.lastUsed > activeLastUsed[ck] {
			activeLastUsed[ck] = a.lastUsed
		}
	}

	n := len(pool)
	chosen := ""

	// Pass 1: unclaimed and not soft-reserved.
	for step := range n {
		cand := pool[(startIdx+step)%n]
		ck := CanonicalVoicePoolKey(cand)
		if activeCounts[ck] == 0 && !reservedSet[ck] {
			chosen = cand
			break
		}
	}

	// Pass 2: unclaimed (even if soft-reserved).
	if chosen == "" {
		for step := range n {
			cand := pool[(startIdx+step)%n]
			ck := CanonicalVoicePoolKey(cand)
			if activeCounts[ck] == 0 {
				chosen = cand
				break
			}
		}
	}

	// Pass 3: pool saturated — pick least-used, preferring non-reserved, then least-recently-used.
	if chosen == "" {
		bestIdx := startIdx
		bestCount := activeCounts[CanonicalVoicePoolKey(pool[startIdx])]
		bestReserved := reservedSet[CanonicalVoicePoolKey(pool[startIdx])]
		bestLastUsed := activeLastUsed[CanonicalVoicePoolKey(pool[startIdx])]

		for step := 1; step < n; step++ {
			idx := (startIdx + step) % n
			ck := CanonicalVoicePoolKey(pool[idx])
			cnt := activeCounts[ck]
			res := reservedSet[ck]
			lu := activeLastUsed[ck]

			better := false
			switch {
			case cnt != bestCount:
				better = cnt < bestCount
			case res != bestReserved:
				better = !res
			case lu != bestLastUsed:
				better = lu < bestLastUsed
			}
			if better {
				bestIdx = idx
				bestCount = cnt
				bestReserved = res
				bestLastUsed = lu
			}
		}
		chosen = pool[bestIdx]
	}

	if opts.Commit {
		t.seq++
		t.assignments[chatterKey] = chatterVoiceAssignment{
			voiceID:  chosen,
			lastUsed: t.seq,
		}
	}
	return chosen
}
