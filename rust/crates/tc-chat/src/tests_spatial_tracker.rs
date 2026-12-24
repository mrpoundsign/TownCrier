use std::collections::HashMap;

use crate::gender::make_chatter_key;
use crate::spatial_tracker::{
    default_audience_seats, AudienceSeat, ChatterSpatialSelectOptions, ChatterSpatialTracker,
    MAX_TRACKED_CHATTER_SEATS,
};

#[test]
fn audience_seats_and_position_geometry() {
    let seats = default_audience_seats();
    assert_eq!(seats.len(), 27);
    for (i, s) in seats.iter().enumerate() {
        assert_eq!(s.index, i);
        let (az, el, dist) = s.position(70.0);
        assert!(az.abs() <= 70.001, "seat {i} azimuth {az}");
        assert!((-30.0..=40.0).contains(&el), "seat {i} elevation {el}");
        assert!((1.0..=5.5).contains(&dist), "seat {i} distance {dist}");
    }

    let edge = AudienceSeat {
        azimuth_norm: 1.0,
        elevation_deg: 5.0,
        distance_m: 1.5,
        ..Default::default()
    };
    assert_eq!(edge.position(0.0).0, 70.0);
    assert_eq!(edge.position(150.0).0, 90.0);
    assert_eq!(edge.position_in_sector(0.8, 50.0).0, 90.0);

    let mid = AudienceSeat {
        azimuth_norm: 0.5,
        elevation_deg: 4.0,
        distance_m: 2.5,
        ..Default::default()
    };
    assert_eq!(mid.position_at_distance(70.0, 1.0).2, 1.0);
    assert_eq!(mid.position_at_distance(70.0, 0.0).2, 2.5);
    assert_eq!(mid.position_at_distance(70.0, 6.0).2, 6.0);

    let back = AudienceSeat {
        azimuth_norm: 0.5,
        elevation_deg: 14.0,
        distance_m: 3.6,
        ..Default::default()
    };
    assert_eq!(back.position_at_distance(70.0, 10.0).2, 8.0);
}

#[test]
fn chatter_spatial_tracker_determinism_collision_and_overflow() {
    let tr1 = ChatterSpatialTracker::new();
    let tr2 = ChatterSpatialTracker::new();

    let s1 = tr1.select(&ChatterSpatialSelectOptions {
        platform: "twitch",
        user_name: "@Alice",
        display_name: "",
        commit: true,
    });
    let s2 = tr2.select(&ChatterSpatialSelectOptions {
        platform: "twitch",
        user_name: "alice",
        display_name: "",
        commit: true,
    });
    assert_eq!(s1.index, s2.index);

    let tr = ChatterSpatialTracker::new();
    let mut seen: HashMap<usize, String> = HashMap::with_capacity(27);
    for i in 0..27 {
        let user = format!("chatter_{i:02}");
        let seat = tr.select(&ChatterSpatialSelectOptions {
            platform: "twitch",
            user_name: &user,
            display_name: "",
            commit: true,
        });
        assert!(
            seen.insert(seat.index, user.clone()).is_none(),
            "seat {} assigned twice for {user}",
            seat.index
        );
    }

    let pinned = tr.select(&ChatterSpatialSelectOptions {
        platform: "twitch",
        user_name: "chatter_00",
        display_name: "",
        commit: true,
    });
    assert_eq!(
        seen.get(&pinned.index).map(String::as_str),
        Some("chatter_00")
    );

    for i in 27..60 {
        let user = format!("chatter_{i:02}");
        let seat = tr.select(&ChatterSpatialSelectOptions {
            platform: "twitch",
            user_name: &user,
            display_name: "",
            commit: true,
        });
        assert!(seat.index < 27);
    }

    tr.reset();
    let after_reset = tr.select(&ChatterSpatialSelectOptions {
        platform: "twitch",
        user_name: "alice",
        display_name: "",
        commit: true,
    });
    assert_eq!(after_reset.index, s1.index);
}

#[test]
fn chatter_spatial_tracker_bounds_assignments_lru() {
    let tracker = ChatterSpatialTracker::new();
    let total = MAX_TRACKED_CHATTER_SEATS + 64;
    for i in 0..total {
        tracker.select(&ChatterSpatialSelectOptions {
            platform: "twitch",
            user_name: &format!("viewer_{i:04}"),
            display_name: "",
            commit: true,
        });
    }

    let (got_len, has_oldest, has_newest) = tracker.debug_state(
        &make_chatter_key("twitch", "viewer_0000"),
        &make_chatter_key("twitch", &format!("viewer_{:04}", total - 1)),
    );
    assert_eq!(got_len, MAX_TRACKED_CHATTER_SEATS);
    assert!(!has_oldest);
    assert!(has_newest);
}
