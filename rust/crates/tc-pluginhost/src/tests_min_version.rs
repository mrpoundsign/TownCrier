//! Ported from Go `internal/pluginhost/min_version_test.go`.

use tc_proto::plugin::v1 as pb;

use crate::native_provider::NativeDescriptor;
use crate::version::{check_min_towncrier_version, check_version, HOST_API_MINOR};

#[test]
fn check_version_minor_6() {
    assert_eq!(HOST_API_MINOR, 6);
    assert!(check_version(1, 6).is_none());
    let err_newer = check_version(1, 7).expect("expected error for minor 7");
    assert_eq!(err_newer.code, pb::ErrorCode::UnsupportedApiVersion as i32);
}

#[test]
fn check_min_towncrier_version_cases() {
    assert!(check_min_towncrier_version("", "v0.4.0").is_none());
    assert!(check_min_towncrier_version("0.5.0", "").is_none());
    assert!(check_min_towncrier_version("0.5.0", "dev").is_none());
    assert!(check_min_towncrier_version("0.5.0", "v0.5.0").is_none());
    assert!(check_min_towncrier_version("v0.5.0-beta2", "0.5.0-beta2").is_none());
    assert!(check_min_towncrier_version("0.5.0-beta1", "v0.5.0-beta2").is_none());
    assert!(check_min_towncrier_version("0.5.0-beta2", "v0.5.0").is_none());
    assert!(check_min_towncrier_version("0.4.9", "v0.5.0-beta2").is_none());

    let err_older =
        check_min_towncrier_version("0.5.0-beta2", "v0.5.0-beta1").expect("expected error");
    assert_eq!(err_older.code, pb::ErrorCode::UnsupportedApiVersion as i32);

    let err_pre = check_min_towncrier_version("0.5.0", "v0.5.0-beta2").expect("expected error");
    assert_eq!(err_pre.code, pb::ErrorCode::UnsupportedApiVersion as i32);

    let err_bad =
        check_min_towncrier_version("not-a-semver", "v0.5.0-beta2").expect("expected error");
    assert_eq!(err_bad.code, pb::ErrorCode::InvalidArgument as i32);
}

#[test]
fn native_descriptor_effective_min_towncrier_version() {
    assert_eq!(
        NativeDescriptor::default().effective_min_towncrier_version(),
        ""
    );
    assert_eq!(
        NativeDescriptor {
            min_version: " 0.5.0 ".into(),
            ..Default::default()
        }
        .effective_min_towncrier_version(),
        "0.5.0"
    );
    assert_eq!(
        NativeDescriptor {
            min_towncrier_version: "0.5.0-beta2".into(),
            min_version: "0.4.0".into(),
            ..Default::default()
        }
        .effective_min_towncrier_version(),
        "0.5.0-beta2"
    );
}
