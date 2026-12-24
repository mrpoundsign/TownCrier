//! Declarative UI node builders and patch batch constructors mirroring `pkg/pluginsdk/ui`.

pub mod builders;
pub mod patch;

pub use builders::*;
pub use patch::*;

#[cfg(test)]
mod tests {
    use prost::Message;
    use tc_proto::plugin::v1 as pb;

    use super::*;

    // Mirrors Go: TestBuildersAndPatchRoundTrip
    #[test]
    fn builders_and_patch_round_trip() {
        let root = border(
            "root",
            Some(hbox(
                "header",
                vec![
                    badge("live-badge", "LIVE", pb::SemanticTone::ToneSuccess),
                    spacer("hdr-sp"),
                    button_with(
                        "play-btn",
                        "Play",
                        ButtonOptions::default()
                            .icon("play")
                            .importance(pb::ButtonImportance::High)
                            .tooltip("Play track"),
                    ),
                ],
            )),
            Some(padded(
                "footer",
                Some(vbox(
                    "transport",
                    vec![
                        progress("prog", 0.42),
                        slider("seek", 0.0, 100.0, 1.0, 42.0),
                    ],
                )),
            )),
            None,
            None,
            Some(tabs(
                "main-tabs",
                "queue",
                vec![
                    tab(
                        "queue",
                        "Queue",
                        "list",
                        Some(vbox(
                            "queue-box",
                            vec![
                                text_input_with(
                                    "search",
                                    TextInputOptions::default()
                                        .placeholder("Filter...")
                                        .debounce_ms(150),
                                ),
                                select("mode", ["Free", "Points"], "Free"),
                                checkbox("approve", "Approve first", true),
                                virtual_list_with(
                                    "rows",
                                    vec![list_row(
                                        "r1",
                                        Some(hbox(
                                            "row-1",
                                            vec![
                                                image_url(
                                                    "thumb-1",
                                                    "https://example.com/a.png",
                                                    48.0,
                                                    36.0,
                                                ),
                                                text_with(
                                                    "title-1",
                                                    "Track 1",
                                                    TextOptions::default()
                                                        .bold()
                                                        .tone(pb::SemanticTone::ToneAccent),
                                                ),
                                            ],
                                        )),
                                    )],
                                    VirtualListOptions::default().min_height(240.0),
                                ),
                            ],
                        )),
                    ),
                    tab(
                        "empty",
                        "About",
                        "info",
                        Some(card(
                            "card-1",
                            "CrowdDJ",
                            "Plugin",
                            Some(empty_state(
                                "empty-1",
                                "Nothing queued",
                                "Use !sr",
                                "music",
                                "add-btn",
                                "Add",
                            )),
                        )),
                    ),
                ],
            )),
        );

        let snap = snapshot("player", 1, Some(root));
        let raw = snap.encode_to_vec();
        let decoded = pb::UiSnapshot::decode(raw.as_slice()).expect("decode UISnapshot");
        assert_eq!(decoded.view_id, "player");
        assert_eq!(decoded.revision, 1);

        let center = decoded
            .root
            .and_then(|r| r.kind)
            .and_then(|k| match k {
                pb::ui_node::Kind::Border(b) => b.center,
                _ => None,
            })
            .and_then(|c| c.kind);
        assert!(matches!(center, Some(pb::ui_node::Kind::Tabs(_))));

        let batch = patch_batch(
            "player",
            1,
            2,
            vec![
                set_text("title-1", "Track 1 (Playing)"),
                set_slider("seek", 55.5),
                set_progress("prog", 0.555),
                set_checked("approve", false),
                set_disabled("play-btn", true),
                toast("Skipped!", pb::SemanticTone::ToneAccent),
            ],
        );
        let raw_batch = batch.encode_to_vec();
        let decoded_batch =
            pb::UiPatchBatch::decode(raw_batch.as_slice()).expect("decode UIPatchBatch");
        assert_eq!(decoded_batch.view_id, "player");
        assert_eq!(decoded_batch.base_revision, 1);
        assert_eq!(decoded_batch.revision, 2);
        assert_eq!(decoded_batch.ops.len(), 6);
    }

    #[test]
    fn grid_clamps_non_positive_columns_to_one() {
        let g = grid("g", 0, vec![spacer("s1")]);
        match g.kind {
            Some(pb::ui_node::Kind::Grid(gn)) => assert_eq!(gn.columns, 1),
            other => panic!("expected Grid, got {other:?}"),
        }
    }

    #[test]
    fn set_props_force_value_and_options_flags() {
        let op = set_props(
            "inp",
            Props::default()
                .force_value("forced")
                .options(["a", "b"])
                .hidden(false)
                .tone(pb::SemanticTone::ToneWarning),
        );
        match op.op {
            Some(pb::ui_patch_op::Op::SetProps(sp)) => {
                assert_eq!(sp.target_id, "inp");
                assert_eq!(sp.value.as_deref(), Some("forced"));
                assert!(sp.force_value);
                assert_eq!(sp.options, vec!["a", "b"]);
                assert!(sp.replace_options);
                assert_eq!(sp.hidden, Some(false));
                assert_eq!(sp.tone, Some(pb::SemanticTone::ToneWarning as i32));
            }
            other => panic!("expected SetProps, got {other:?}"),
        }
    }
}
