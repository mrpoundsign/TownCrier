package twitch

import (
	"strings"
	"sync"
	"time"
)

const (
	defaultCommunityGiftBurstTTL = 30 * time.Second
	maxCommunityGiftBursts       = 256
)

type communityGiftBurst struct {
	channel   string
	originID  string
	gifterKey string
	remaining int
	expiresAt time.Time
}

// communityGiftTracker correlates Twitch multi-gift summary events (EventSub
// community_sub_gift and IRC submysterygift) with the individual sub_gift /
// subgift notifications that follow them so those individual notifications are
// emitted as EventKindGiftRedemption instead of duplicate EventKindGiftSub TTS.
type communityGiftTracker struct {
	mu     sync.Mutex
	ttl    time.Duration
	nowFn  func() time.Time
	bursts []communityGiftBurst
}

func newCommunityGiftTracker() *communityGiftTracker {
	return &communityGiftTracker{
		ttl:   defaultCommunityGiftBurstTTL,
		nowFn: time.Now,
	}
}

func giftTrackerKey(userID, userLogin string, isAnon bool) string {
	login := strings.ToLower(strings.TrimSpace(userLogin))
	if isAnon || login == "ananonymousgifter" || login == "anonymous" {
		return "anonymous"
	}
	if login != "" {
		return "login:" + login
	}
	if id := strings.TrimSpace(userID); id != "" {
		return "id:" + id
	}
	return ""
}

func (t *communityGiftTracker) now() time.Time {
	if t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
}

func (t *communityGiftTracker) ttlOrDefault() time.Duration {
	if t.ttl > 0 {
		return t.ttl
	}
	return defaultCommunityGiftBurstTTL
}

// Reset clears all tracked community gift bursts.
func (t *communityGiftTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.bursts = nil
	t.mu.Unlock()
}

func (t *communityGiftTracker) pruneLocked(now time.Time) {
	if len(t.bursts) == 0 {
		return
	}
	kept := t.bursts[:0]
	for _, b := range t.bursts {
		if b.remaining > 0 && now.Before(b.expiresAt) {
			kept = append(kept, b)
		}
	}
	t.bursts = kept
}

// Record registers a community gift summary burst of count subs.
func (t *communityGiftTracker) Record(channel, originID, gifterKey string, count int) {
	if t == nil || count <= 0 {
		return
	}
	ch := cleanChannelName(channel)
	orig := strings.TrimSpace(originID)
	gifter := strings.ToLower(strings.TrimSpace(gifterKey))
	if orig == "" && gifter == "" {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.now()
	t.pruneLocked(now)

	if orig != "" {
		for i := range t.bursts {
			if t.bursts[i].channel == ch && t.bursts[i].originID == orig {
				t.bursts[i].remaining = count
				t.bursts[i].expiresAt = now.Add(t.ttlOrDefault())
				if gifter != "" {
					t.bursts[i].gifterKey = gifter
				}
				return
			}
		}
	}

	if len(t.bursts) >= maxCommunityGiftBursts {
		t.bursts = t.bursts[1:]
	}
	t.bursts = append(t.bursts, communityGiftBurst{
		channel:   ch,
		originID:  orig,
		gifterKey: gifter,
		remaining: count,
		expiresAt: now.Add(t.ttlOrDefault()),
	})
}

// Consume checks whether an individual sub_gift / subgift matches an active
// community gift burst, decrementing its remaining count if matched.
//
// Matching rules:
//  1. If originID is non-empty, match an active burst with the exact (channel, originID).
//  2. Otherwise, or when a burst for (channel, gifterKey) was recorded without an originID,
//     match the oldest active burst for (channel, gifterKey).
//     When both the incoming gift and a tracked burst have distinct non-empty originIDs,
//     they do not match so standalone gifts sent right after a community gift are preserved.
func (t *communityGiftTracker) Consume(channel, originID, gifterKey string) bool {
	if t == nil {
		return false
	}
	ch := cleanChannelName(channel)
	orig := strings.TrimSpace(originID)
	gifter := strings.ToLower(strings.TrimSpace(gifterKey))

	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.now()
	t.pruneLocked(now)

	if orig != "" {
		for i := range t.bursts {
			if t.bursts[i].channel == ch && t.bursts[i].originID == orig && t.bursts[i].remaining > 0 {
				t.bursts[i].remaining--
				if t.bursts[i].remaining <= 0 {
					t.bursts = append(t.bursts[:i], t.bursts[i+1:]...)
				}
				return true
			}
		}
	}

	if gifter != "" {
		for i := range t.bursts {
			b := &t.bursts[i]
			if b.channel != ch || b.gifterKey != gifter || b.remaining <= 0 {
				continue
			}
			if orig != "" && b.originID != "" && b.originID != orig {
				continue
			}
			b.remaining--
			if b.remaining <= 0 {
				t.bursts = append(t.bursts[:i], t.bursts[i+1:]...)
			}
			return true
		}
	}

	return false
}
