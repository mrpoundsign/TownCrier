### Added
- **Opt-In Bot Action Deck Export (`pkg/config`, `internal/ui`, `internal/app`)**: Added `expose_to_deck` on Bot Actions (defaulting to hidden so internal/library helper actions stay out of PoundControl and Stream Deck pickers), a quick-toggle **Deck** checkbox and emerald badge pill on action cards, and an **Export to Deck (PoundControl / Stream Deck)** toggle in the Bot Action editor dialog.
- **Automatic Visual Migration (`pkg/config`)**: Added a one-time `deck_export_migrated` migration on config load and backup restore that automatically exports existing actions configured with a custom `DeckVisual` or targeted by any `deck_visual` sub-action, while preserving subsequent manual unchecks.

### Changed
- **External Actions Catalog (`internal/ws`, `internal/app`)**: `GET /api/actions` (`ListExternalActions`) now returns only Bot Actions marked `expose_to_deck` and includes `group` metadata for grouped deck pickers, while `RunExternalBotAction` continues to execute any enabled action by ID or name.
