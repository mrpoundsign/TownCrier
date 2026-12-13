package chat

import (
	"fmt"
	"math"
	"testing"
)

func TestAudienceSeatsAndPositionGeometry(t *testing.T) {
	seats := DefaultAudienceSeats()
	if len(seats) != 27 {
		t.Fatalf("expected 27 default audience seats, got %d", len(seats))
	}
	for i, s := range seats {
		if s.Index != i {
			t.Fatalf("seat %d has mismatched Index %d", i, s.Index)
		}
		az, el, dist := s.Position(70)
		if math.Abs(float64(az)) > 70.001 {
			t.Fatalf("seat %d azimuth %f exceeded stage width 70", i, az)
		}
		if el < -30 || el > 40 {
			t.Fatalf("seat %d elevation %f out of range", i, el)
		}
		if dist < 1.0 || dist > 5.5 {
			t.Fatalf("seat %d distance %f out of range", i, dist)
		}
	}

	// Position clamping and sector mapping.
	edge := AudienceSeat{AzimuthNorm: 1.0, ElevationDeg: 5, DistanceM: 1.5}
	azDefault, _, _ := edge.Position(0)
	if azDefault != 70 {
		t.Fatalf("expected default stageWidth=70, got %f", azDefault)
	}
	azMax, _, _ := edge.Position(150)
	if azMax != 90 {
		t.Fatalf("expected clamped max stageWidth=90, got %f", azMax)
	}
	azSector, _, _ := edge.PositionInSector(0.8, 50)
	if azSector != 90 {
		t.Fatalf("expected clamped sector azimuth 90, got %f", azSector)
	}

	// PositionAtDistance scales seat distance cleanly and clamps to [0.8, 8.0].
	mid := AudienceSeat{AzimuthNorm: 0.5, ElevationDeg: 4.0, DistanceM: 2.5}
	_, _, dClose := mid.PositionAtDistance(70, 1.0)
	_, _, dDefault := mid.PositionAtDistance(70, 0)
	_, _, dFar := mid.PositionAtDistance(70, 6.0)
	if dClose != 1.0 || dDefault != 2.5 || dFar != 6.0 {
		t.Fatalf("unexpected PositionAtDistance scaling: close=%f default=%f far=%f", dClose, dDefault, dFar)
	}
	back := AudienceSeat{AzimuthNorm: 0.5, ElevationDeg: 14.0, DistanceM: 3.6}
	_, _, dMax := back.PositionAtDistance(70, 10.0)
	if dMax != 8.0 {
		t.Fatalf("expected back-row max distance clamped to 8.0, got %f", dMax)
	}
}

func TestChatterSpatialTrackerDeterminismCollisionAndOverflow(t *testing.T) {
	tr1 := NewChatterSpatialTracker()
	tr2 := NewChatterSpatialTracker()

	s1 := tr1.Select(ChatterSpatialSelectOptions{Platform: "twitch", UserName: "@Alice", Commit: true})
	s2 := tr2.Select(ChatterSpatialSelectOptions{Platform: "twitch", UserName: "alice", Commit: true})
	if s1.Index != s2.Index {
		t.Fatalf("expected deterministic home seat across trackers, got %d vs %d", s1.Index, s2.Index)
	}

	// First 27 unique chatters must all receive distinct seats.
	tr := NewChatterSpatialTracker()
	seen := make(map[int]string, 27)
	for i := range 27 {
		user := fmt.Sprintf("chatter_%02d", i)
		seat := tr.Select(ChatterSpatialSelectOptions{Platform: "twitch", UserName: user, Commit: true})
		if prev, dup := seen[seat.Index]; dup {
			t.Fatalf("seat %d assigned to both %q and %q", seat.Index, prev, user)
		}
		seen[seat.Index] = user
	}

	// Pinned chatter keeps exact same seat after 26 more chatters join.
	firstUserSeat := seen[tr.Select(ChatterSpatialSelectOptions{Platform: "twitch", UserName: "chatter_00", Commit: true}).Index]
	if firstUserSeat != "chatter_00" {
		t.Fatalf("expected chatter_00 to retain pinned seat, got %q", firstUserSeat)
	}

	// Overflow beyond 27 chatters balances gracefully without panicking.
	for i := 27; i < 60; i++ {
		user := fmt.Sprintf("chatter_%02d", i)
		seat := tr.Select(ChatterSpatialSelectOptions{Platform: "twitch", UserName: user, Commit: true})
		if seat.Index < 0 || seat.Index >= 27 {
			t.Fatalf("invalid overflow seat index %d", seat.Index)
		}
	}

	// Reset clears assignments.
	tr.Reset()
	afterReset := tr.Select(ChatterSpatialSelectOptions{Platform: "twitch", UserName: "alice", Commit: true})
	if afterReset.Index != s1.Index {
		t.Fatalf("expected alice to return to home seat %d after Reset, got %d", s1.Index, afterReset.Index)
	}
}

func TestChatterSpatialTrackerBoundsAssignmentsLRU(t *testing.T) {
	tracker := NewChatterSpatialTracker()
	total := maxTrackedChatterSeats + 64
	for i := range total {
		tracker.Select(ChatterSpatialSelectOptions{
			Platform: "twitch",
			UserName: fmt.Sprintf("viewer_%04d", i),
			Commit:   true,
		})
	}
	tracker.mu.Lock()
	gotLen := len(tracker.assignments)
	_, hasOldest := tracker.assignments[makeChatterKey("twitch", "viewer_0000")]
	_, hasNewest := tracker.assignments[makeChatterKey("twitch", fmt.Sprintf("viewer_%04d", total-1))]
	tracker.mu.Unlock()

	if gotLen != maxTrackedChatterSeats {
		t.Fatalf("expected tracked assignments capped at %d, got %d", maxTrackedChatterSeats, gotLen)
	}
	if hasOldest {
		t.Fatalf("expected oldest assignment to be evicted under LRU cap")
	}
	if !hasNewest {
		t.Fatalf("expected most recent assignment to remain tracked")
	}
}
