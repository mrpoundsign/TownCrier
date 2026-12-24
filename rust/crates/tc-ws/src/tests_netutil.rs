use crate::netutil::*;

#[test]
fn host_predicates_and_join_host_port() {
    assert_eq!(normalize_host(" [::1] "), "::1");
    assert_eq!(normalize_host(" 192.168.1.42 "), "192.168.1.42");

    assert!(is_loopback_host(""));
    assert!(is_loopback_host("localhost"));
    assert!(is_loopback_host("LOCALHOST"));
    assert!(is_loopback_host("127.0.0.1"));
    assert!(is_loopback_host("127.0.1.1"));
    assert!(is_loopback_host("::1"));
    assert!(is_loopback_host("[::1]"));
    assert!(!is_loopback_host("192.168.1.42"));
    assert!(!is_loopback_host("0.0.0.0"));

    assert!(is_wildcard_host("0.0.0.0"));
    assert!(is_wildcard_host("::"));
    assert!(is_wildcard_host("[::]"));
    assert!(is_wildcard_host("*"));
    assert!(!is_wildcard_host("127.0.0.1"));
    assert!(!is_wildcard_host("192.168.1.42"));

    assert_eq!(join_host_port("127.0.0.1", 8765), "127.0.0.1:8765");
    assert_eq!(join_host_port("::1", 8765), "[::1]:8765");
    assert_eq!(join_host_port("[::1]", 8765), "[::1]:8765");

    assert!(is_loopback_remote_addr("127.0.0.1:54321"));
    assert!(is_loopback_remote_addr("[::1]:54321"));
    assert!(!is_loopback_remote_addr("192.168.1.99:54321"));
    assert!(!is_loopback_remote_addr(""));
}

#[test]
fn sort_network_interfaces_order() {
    let mut ifaces = vec![
        NetworkInterface {
            name: "vEthernet (WSL)".to_string(),
            ip: "172.24.16.1".to_string(),
            is_virtual: true,
            is_primary: false,
        },
        NetworkInterface {
            name: "Tailscale".to_string(),
            ip: "100.80.10.5".to_string(),
            is_virtual: false,
            is_primary: false,
        },
        NetworkInterface {
            name: "Wi-Fi".to_string(),
            ip: "192.168.1.88".to_string(),
            is_virtual: false,
            is_primary: false,
        },
        NetworkInterface {
            name: "Public".to_string(),
            ip: "203.0.113.10".to_string(),
            is_virtual: false,
            is_primary: false,
        },
        NetworkInterface {
            name: "Ethernet".to_string(),
            ip: "192.168.1.42".to_string(),
            is_virtual: false,
            is_primary: true,
        },
    ];
    sort_network_interfaces(&mut ifaces);
    let got: Vec<&str> = ifaces.iter().map(|i| i.name.as_str()).collect();
    assert_eq!(
        got,
        vec![
            "Ethernet",
            "Wi-Fi",
            "Tailscale",
            "Public",
            "vEthernet (WSL)"
        ]
    );
}

#[test]
fn reachable_and_resolve_overlay_hosts() {
    let ifaces = vec![
        NetworkInterface {
            name: "Ethernet".to_string(),
            ip: "192.168.1.42".to_string(),
            is_virtual: false,
            is_primary: true,
        },
        NetworkInterface {
            name: "Wi-Fi".to_string(),
            ip: "192.168.1.88".to_string(),
            is_virtual: false,
            is_primary: false,
        },
    ];

    let opts = reachable_overlay_hosts("127.0.0.1", true, &ifaces);
    assert_eq!(opts.len(), 1);
    assert_eq!(opts[0].host, "127.0.0.1");
    assert!(opts[0].is_loopback);
    assert_eq!(
        resolve_overlay_host("127.0.0.1", "192.168.1.42", true, &ifaces).host,
        "127.0.0.1"
    );

    let opts = reachable_overlay_hosts("192.168.1.88", true, &ifaces);
    assert_eq!(opts.len(), 2);
    assert_eq!(opts[0].host, "192.168.1.88");
    assert_eq!(opts[0].label, "Wi-Fi");
    assert_eq!(opts[1].host, "127.0.0.1");
    assert!(opts[1].is_loopback);

    let opts_no_loop = reachable_overlay_hosts("192.168.1.88", false, &ifaces);
    assert_eq!(opts_no_loop.len(), 1);
    assert_eq!(
        resolve_overlay_host("192.168.1.88", "127.0.0.1", false, &ifaces).host,
        "192.168.1.88"
    );

    assert_eq!(
        resolve_overlay_host("192.168.1.88", "192.168.1.42", true, &ifaces).host,
        "192.168.1.88"
    );
    let custom = resolve_overlay_host("192.168.1.88", "gaming-pc.local", true, &ifaces);
    assert_eq!(custom.host, "gaming-pc.local");
    assert!(custom.is_custom);

    for wild in ["0.0.0.0", "::"] {
        let opts_wild = reachable_overlay_hosts(wild, true, &ifaces);
        assert_eq!(opts_wild.len(), 3);
        assert_eq!(opts_wild[0].host, "192.168.1.42");
        assert_eq!(opts_wild[1].host, "192.168.1.88");
        assert_eq!(opts_wild[2].host, "127.0.0.1");

        assert_eq!(
            resolve_overlay_host(wild, "", true, &ifaces).host,
            "192.168.1.42"
        );
        assert_eq!(
            resolve_overlay_host(wild, "192.168.1.88", true, &ifaces).host,
            "192.168.1.88"
        );
        assert_eq!(
            resolve_overlay_host(wild, "127.0.0.1", true, &ifaces).host,
            "127.0.0.1"
        );
        let custom = resolve_overlay_host(wild, "gaming-pc.local", true, &ifaces);
        assert_eq!(custom.host, "gaming-pc.local");
        assert!(custom.is_custom);
    }

    let opts_offline = reachable_overlay_hosts("0.0.0.0", true, &[]);
    assert_eq!(opts_offline.len(), 1);
    assert_eq!(opts_offline[0].host, "127.0.0.1");
    assert!(opts_offline[0].is_primary);
}

#[test]
fn format_option_label_and_masked_url() {
    let lan_opt = OverlayHostOption {
        host: "192.168.1.42".to_string(),
        label: "Ethernet".to_string(),
        ..Default::default()
    };
    let loop_opt = OverlayHostOption {
        host: "127.0.0.1".to_string(),
        label: "Localhost".to_string(),
        is_loopback: true,
        ..Default::default()
    };
    let custom_opt = OverlayHostOption {
        host: "gaming-pc.local".to_string(),
        label: "Custom LAN".to_string(),
        is_custom: true,
        ..Default::default()
    };

    assert_eq!(format_option_label(&lan_opt, false), "Ethernet (LAN)");
    assert_eq!(
        format_option_label(&lan_opt, true),
        "Ethernet (192.168.1.42)"
    );
    assert_eq!(
        format_option_label(&loop_opt, false),
        "Localhost (127.0.0.1)"
    );
    assert_eq!(format_option_label(&custom_opt, false), "Custom LAN");
    assert_eq!(
        format_option_label(&custom_opt, true),
        "Custom LAN (gaming-pc.local)"
    );

    let raw_lan = "http://192.168.1.42:8765/overlay/chat?preset=all&token=supersecret";
    let masked = format_masked_url(raw_lan, "Ethernet", false);
    assert_eq!(
        masked,
        "http://[Ethernet LAN]:8765/overlay/chat?preset=all&token=••••"
    );
    assert!(!masked.contains("192.168.1.42"));
    assert!(!masked.contains("supersecret"));

    let revealed = format_masked_url(raw_lan, "Ethernet", true);
    assert_eq!(
        revealed,
        "http://192.168.1.42:8765/overlay/chat?preset=all&token=••••"
    );
    assert!(!revealed.contains("supersecret"));

    assert_eq!(
        format_masked_url("http://192.168.1.42:8765/overlay", "", false),
        "http://[LAN IP hidden]:8765/overlay"
    );
    assert_eq!(
        format_masked_url(
            "http://127.0.0.1:8765/overlay?token=abc123",
            "Localhost",
            false
        ),
        "http://127.0.0.1:8765/overlay?token=••••"
    );
    assert_eq!(
        format_masked_url("http://[fe80::1]:8765/overlay", "Ethernet", false),
        "http://[Ethernet LAN]:8765/overlay"
    );
    assert_eq!(
        format_masked_url("http://[fe80::1]:8765/overlay", "Ethernet", true),
        "http://[fe80::1]:8765/overlay"
    );
    assert!(
        !format_masked_url("http://192.168.1.42:8765/overlay", "Custom LAN", false)
            .contains("LAN LAN")
    );
}

#[test]
fn generate_auth_token_properties() {
    let tok1 = generate_auth_token(None).expect("gen token 1");
    assert_eq!(tok1.len(), DEFAULT_AUTH_TOKEN_LENGTH);
    assert!(tok1.bytes().all(|b| b.is_ascii_alphanumeric()));

    let tok2 = generate_auth_token(None).expect("gen token 2");
    assert_ne!(tok1, tok2);

    let short = generate_auth_token(Some(16)).expect("gen short token");
    assert_eq!(short.len(), 16);
}
