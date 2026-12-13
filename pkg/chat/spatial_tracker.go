package chat

import (
	"hash/fnv"
	"strings"
	"sync"
)

// AudienceSeat represents a virtual front-hemisphere audience seat for a chatter.
type AudienceSeat struct {
	Index        int
	Row          int     // 0 = front, 1 = middle, 2 = back
	AzimuthNorm  float32 // -1.0 (stage left) .. 0.0 (center) .. +1.0 (stage right)
	ElevationDeg float32
	DistanceM    float32
}

// Position converts the normalized seat into concrete front-audience 3D coordinates
// scaled by stageWidthDeg (clamped to [30, 90], defaulting to 70 when <= 0).
func (s AudienceSeat) Position(stageWidthDeg float32) (azimuthDeg, elevationDeg, distanceM float32) {
	switch {
	case stageWidthDeg <= 0:
		stageWidthDeg = 70
	case stageWidthDeg < 30:
		stageWidthDeg = 30
	case stageWidthDeg > 90:
		stageWidthDeg = 90
	}
	return s.AzimuthNorm * stageWidthDeg, s.ElevationDeg, s.DistanceM
}

// PositionAtDistance converts the normalized seat into 3D coordinates scaled by stageWidthDeg
// and baseDistanceM (clamped to [1.0, 6.0], defaulting to 2.5 when <= 0).
func (s AudienceSeat) PositionAtDistance(stageWidthDeg, baseDistanceM float32) (azimuthDeg, elevationDeg, distanceM float32) {
	az, el, d := s.Position(stageWidthDeg)
	switch {
	case baseDistanceM <= 0:
		baseDistanceM = 2.5
	case baseDistanceM < 1.0:
		baseDistanceM = 1.0
	case baseDistanceM > 6.0:
		baseDistanceM = 6.0
	}
	scaledDist := d * (baseDistanceM / 2.5)
	switch {
	case scaledDist < 0.8:
		scaledDist = 0.8
	case scaledDist > 8.0:
		scaledDist = 8.0
	}
	return az, el, scaledDist
}

// PositionInSector maps the normalized seat into an audience sub-sector centered around centerPan (-1..+1)
// with the specified sectorHalfWidthDeg (useful for multi-stream spatial layouts).
func (s AudienceSeat) PositionInSector(centerPan, sectorHalfWidthDeg float32) (azimuthDeg, elevationDeg, distanceM float32) {
	if centerPan < -1 {
		centerPan = -1
	} else if centerPan > 1 {
		centerPan = 1
	}
	if sectorHalfWidthDeg <= 0 {
		sectorHalfWidthDeg = 35
	} else if sectorHalfWidthDeg > 90 {
		sectorHalfWidthDeg = 90
	}
	az := centerPan*60.0 + s.AzimuthNorm*sectorHalfWidthDeg
	if az < -90 {
		az = -90
	} else if az > 90 {
		az = 90
	}
	return az, s.ElevationDeg, s.DistanceM
}

// DefaultAudienceSeats returns 27 staggered front-facing seats across 3 audience rows.
func DefaultAudienceSeats() []AudienceSeat {
	type rowSpec struct {
		count   int
		maxNorm float32
		elevDeg float32
		distM   float32
	}
	rows := []rowSpec{
		{count: 7, maxNorm: 0.85, elevDeg: -6.0, distM: 1.60},
		{count: 9, maxNorm: 0.95, elevDeg: 4.0, distM: 2.50},
		{count: 11, maxNorm: 1.00, elevDeg: 14.0, distM: 3.60},
	}

	total := 0
	for _, r := range rows {
		total += r.count
	}
	seats := make([]AudienceSeat, 0, total)
	idx := 0
	for rowIdx, r := range rows {
		for col := range r.count {
			var norm float32
			if r.count > 1 {
				t := float32(col)/float32(r.count-1)*2.0 - 1.0
				norm = t * r.maxNorm
			}
			seats = append(seats, AudienceSeat{
				Index:        idx,
				Row:          rowIdx,
				AzimuthNorm:  norm,
				ElevationDeg: r.elevDeg,
				DistanceM:    r.distM,
			})
			idx++
		}
	}
	return seats
}

// ChatterSpatialSelectOptions configures session-aware chatter audience seat selection.
type ChatterSpatialSelectOptions struct {
	Platform    string
	UserName    string
	DisplayName string
	Commit      bool
}

type chatterSeatAssignment struct {
	seatIndex int
	lastUsed  uint64
}

const maxTrackedChatterSeats = 2048

// ChatterSpatialTracker assigns each chatter a deterministic home seat in the front audience
// while probing away from collisions among active session chatters.
type ChatterSpatialTracker struct {
	mu          sync.Mutex
	seats       []AudienceSeat
	seq         uint64
	assignments map[string]chatterSeatAssignment
}

// NewChatterSpatialTracker creates a new session chatter spatial seat tracker.
func NewChatterSpatialTracker() *ChatterSpatialTracker {
	return &ChatterSpatialTracker{
		seats:       DefaultAudienceSeats(),
		assignments: make(map[string]chatterSeatAssignment),
	}
}

// Reset clears all active session chatter seat assignments (e.g. on new stream session).
func (t *ChatterSpatialTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	clear(t.assignments)
	t.seq = 0
	t.mu.Unlock()
}

// Commit pins handle on platform to seatIndex for the active session.
func (t *ChatterSpatialTracker) Commit(platform, handle string, seatIndex int) {
	if t == nil {
		return
	}
	normHandle := normalizeChatterHandle(handle, "")
	key := makeChatterKey(platform, normHandle)
	if key == "" {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.seats) == 0 {
		t.seats = DefaultAudienceSeats()
	}
	if seatIndex < 0 || seatIndex >= len(t.seats) {
		return
	}
	if t.assignments == nil {
		t.assignments = make(map[string]chatterSeatAssignment)
	}
	t.setAssignmentLocked(key, seatIndex)
}

func (t *ChatterSpatialTracker) setAssignmentLocked(key string, seatIndex int) {
	if _, exists := t.assignments[key]; !exists {
		for len(t.assignments) >= maxTrackedChatterSeats {
			t.evictOldestLocked()
		}
	}
	t.seq++
	t.assignments[key] = chatterSeatAssignment{
		seatIndex: seatIndex,
		lastUsed:  t.seq,
	}
}

func (t *ChatterSpatialTracker) evictOldestLocked() {
	oldestKey := ""
	var oldestSeq uint64
	first := true
	for k, a := range t.assignments {
		if first || a.lastUsed < oldestSeq {
			oldestKey = k
			oldestSeq = a.lastUsed
			first = false
		}
	}
	if !first {
		delete(t.assignments, oldestKey)
	}
}

// Select resolves a chatter's audience seat using a salted FNV-1a hash as their preferred home
// seat, probing forward for an unclaimed seat when occupied by another active chatter, or
// choosing the least-used / least-recently-used seat once all seats are occupied.
func (t *ChatterSpatialTracker) Select(opts ChatterSpatialSelectOptions) AudienceSeat {
	if t == nil {
		seats := DefaultAudienceSeats()
		return seats[0]
	}

	normHandle := normalizeChatterHandle(opts.UserName, opts.DisplayName)
	chatterKey := makeChatterKey(opts.Platform, normHandle)

	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.seats) == 0 {
		t.seats = DefaultAudienceSeats()
	}
	if t.assignments == nil {
		t.assignments = make(map[string]chatterSeatAssignment)
	}
	n := len(t.seats)
	if chatterKey == "" {
		return t.seats[0]
	}

	// Keep existing pinned seat for this chatter throughout the session.
	if existing, ok := t.assignments[chatterKey]; ok && existing.seatIndex >= 0 && existing.seatIndex < n {
		if opts.Commit {
			t.setAssignmentLocked(chatterKey, existing.seatIndex)
		}
		return t.seats[existing.seatIndex]
	}

	startIdx := int(hashSpatialKey(chatterKey) % uint32(n))

	activeCounts := make([]int, n)
	activeLastUsed := make([]uint64, n)
	for k, a := range t.assignments {
		if k == chatterKey || a.seatIndex < 0 || a.seatIndex >= n {
			continue
		}
		activeCounts[a.seatIndex]++
		if a.lastUsed > activeLastUsed[a.seatIndex] {
			activeLastUsed[a.seatIndex] = a.lastUsed
		}
	}

	chosenIdx := -1
	for step := range n {
		cand := (startIdx + step) % n
		if activeCounts[cand] == 0 {
			chosenIdx = cand
			break
		}
	}

	if chosenIdx < 0 {
		chosenIdx = startIdx
		bestCount := activeCounts[startIdx]
		bestLastUsed := activeLastUsed[startIdx]
		for step := 1; step < n; step++ {
			cand := (startIdx + step) % n
			cnt := activeCounts[cand]
			lu := activeLastUsed[cand]
			if cnt < bestCount || (cnt == bestCount && lu < bestLastUsed) {
				chosenIdx = cand
				bestCount = cnt
				bestLastUsed = lu
			}
		}
	}

	if opts.Commit {
		t.setAssignmentLocked(chatterKey, chosenIdx)
	}
	return t.seats[chosenIdx]
}

func hashSpatialKey(chatterKey string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte("spatial:"))
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(chatterKey))))
	return h.Sum32()
}
