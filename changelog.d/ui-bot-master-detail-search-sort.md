### Changed
- **Bot Automation Compact Master-Detail Views**: Updated Chat Commands, Whisper Voice Commands, Event Triggers, Interval Timers, and Variables to use the same compact Actions-style master-detail layout (`30/70` split with collapsible category sidebar, search bar with Escape/Clear, sort selector, and smaller typography).
- **Dedicated Paged Sub-Views**: Split `Commands & Voice` into **Chat Commands**, **Whisper Voice**, and **Live Mic Monitor**; `Triggers & Timers` into **Event Triggers** and **Interval Timers**; and `Queues & Variables` into **Variables**, **Execution Queues**, and **Permission Groups**, with full-height split layouts.
- **Per-Section Sorting & Search**: Added configurable sort modes per section (Name A–Z / Z–A, Enabled First, plus Trigger, Phrase, Source & Event, Interval Short/Long, Scope, and Type). Multi-word search excludes sensitive variable values and defaults.

### Added
- **Category Groups Across Bot Items**: Added optional `Group` support with autocomplete dropdowns to Event Triggers, Interval Timers, Whisper Voice Commands, and Global/Session Variables (and exposed existing Chat Command groups). Assigning a group to a runtime variable promotes it to a Declared variable in that group.
