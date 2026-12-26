package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// BuildRetentionCard constructs the Log Retention & Display settings card for the Settings tab.
func (v *LogsView) BuildRetentionCard() *SectionCard {
	cfg := config.DefaultConfig()
	if v.session != nil {
		cfg = v.session.ConfigSnapshot()
	}

	v.enableLogCheck = widget.NewCheck("Enable Event Logging", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing || v.session == nil {
				return
			}
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.Enabled = checked
			})
			if v.session.EventLogger() != nil {
				v.session.EventLogger().SetEnabled(checked)
			}
			v.syncLoggingStateUI(checked)
			v.setStatus("Event logging setting saved.")
		})
	})
	v.enableLogCheck.SetChecked(cfg.Logging.Enabled)

	v.logSTTCheck = widget.NewCheck("Log STT Transcripts", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing || v.session == nil {
				return
			}
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.SetLogSTT(checked)
			})
			loggingEnabled := v.enableLogCheck == nil || v.enableLogCheck.Checked
			v.syncLogSTTWhenOfflineEnabled(loggingEnabled, checked)
			if checked {
				v.setStatus("STT transcript logging enabled.")
			} else {
				v.setStatus("STT transcript logging disabled.")
			}
		})
	})
	v.logSTTCheck.SetChecked(cfg.Logging.EffectiveLogSTT())

	v.logSTTWhenOfflineCheck = widget.NewCheck("Also Log STT Transcripts When Offline (Event Log & Plugins)", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing || v.session == nil {
				return
			}
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.LogSTTWhenOffline = checked
			})
			if checked {
				v.setStatus("Offline STT logging and plugin transcript dispatch enabled.")
			} else {
				v.setStatus("Offline STT logging and plugin transcript dispatch disabled (live streams only).")
			}
		})
	})
	v.logSTTWhenOfflineCheck.SetChecked(cfg.Logging.LogSTTWhenOffline)
	v.syncLogSTTWhenOfflineEnabled(cfg.Logging.Enabled, cfg.Logging.EffectiveLogSTT())

	chatRetOptions := []string{"7 Days", "14 Days", "30 Days", "90 Days", "Keep Forever"}
	v.chatRetSel = widget.NewSelect(chatRetOptions, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing || v.session == nil {
				return
			}
			days := parseRetentionDays(selected, 30)
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.ChatRetentionDays = days
			})
			if v.subTabs != nil {
				v.refreshQueryUI()
			}
			v.setStatus("Chat log retention updated.")
		})
	})
	v.chatRetSel.SetSelected(formatRetentionDays(cfg.Logging.ChatRetentionDays))

	eventRetOptions := []string{"30 Days", "90 Days", "180 Days", "365 Days", "Keep Forever"}
	v.eventRetSel = widget.NewSelect(eventRetOptions, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing || v.session == nil {
				return
			}
			days := parseRetentionDays(selected, 90)
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.EventRetentionDays = days
			})
			if v.subTabs != nil {
				v.refreshQueryUI()
			}
			v.setStatus("Alert/Paid log retention updated.")
		})
	})
	v.eventRetSel.SetSelected(formatRetentionDays(cfg.Logging.EventRetentionDays))

	v.pruneBtn = widget.NewButtonWithIcon("Prune Expired Now", theme.DeleteIcon(), func() {
		v.bus.RunUI(func() {
			if v.session == nil || v.session.EventLogger() == nil {
				return
			}
			logger := v.session.EventLogger()
			v.pruneBtn.Disable()
			v.tasks.RunLatest("logs.prune", func(ctx context.Context) UIEvent {
				deleted, err := logger.PruneNow(ctx)
				return uiPostEvent{fn: func() {
					if v.closed {
						return
					}
					if v.pruneBtn != nil && (v.enableLogCheck == nil || v.enableLogCheck.Checked) {
						v.pruneBtn.Enable()
					}
					if err != nil {
						v.setStatus("Log prune error: " + err.Error())
						return
					}
					if v.subTabs != nil {
						v.refreshQueryUI()
					}
					v.refreshMaintenanceWidgets(true)
					v.setStatus(fmt.Sprintf("Pruned %d expired log entries.", deleted))
				}}
			})
		})
	})
	v.pruneBtn.Importance = widget.MediumImportance

	v.coalesceSTTBtn = widget.NewButtonWithIcon("Coalesce STT Logs", theme.HistoryIcon(), func() {
		v.triggerHistoricalSTTCoalesce()
	})
	v.coalesceSTTBtn.Importance = widget.MediumImportance

	v.ensureChatDisplayControls(cfg)

	if !cfg.Logging.Enabled {
		v.logSTTCheck.Disable()
		v.logSTTWhenOfflineCheck.Disable()
		v.chatRetSel.Disable()
		v.eventRetSel.Disable()
		v.pruneBtn.Disable()
		v.coalesceSTTBtn.Disable()
	}

	retentionGroup := NewSubgroupBox(container.NewVBox(
		v.enableLogCheck,
		v.logSTTCheck,
		v.logSTTWhenOfflineCheck,
		NewFormRow(210, "Chat Message TTL:", wrapSelectMinWidth(v.chatRetSel, chatRetOptions...)),
		NewFormRow(210, "Alert & Paid Event TTL:", wrapSelectMinWidth(v.eventRetSel, eventRetOptions...)),
	))

	body := container.NewVBox(
		NewSubsectionHeader("Retention Policy"),
		retentionGroup,
	)
	return NewSectionCard("Log Retention Policy", "Configure automatic log expiration windows for chat and stream events", body)
}

func (v *LogsView) ensureChatDisplayControls(cfg *config.Config) {
	if v.chatScaleSel != nil && v.animateEmotesCheck != nil && v.chatScrollDirSel != nil &&
		v.summaryPosSel != nil && v.showChatInputCheck != nil && v.groupMessagesCheck != nil {
		return
	}

	defaultScalePct := NormalizeChatScale(cfg.Logging.ChatScale)
	v.chatScaleCustomEntry = widget.NewEntry()
	v.chatScaleCustomEntry.SetPlaceHolder("50-300")
	v.chatScaleCustomEntry.SetText(strconv.Itoa(defaultScalePct))

	applyCustomDefaultScale := func(raw string, clampText bool) {
		v.bus.RunUI(func() {
			if v.initializing || v.session == nil {
				return
			}
			clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
			val, err := strconv.Atoi(clean)
			if err != nil || val <= 0 {
				if clampText {
					fallback := v.defaultChatScalePct()
					v.initializing = true
					v.chatScaleCustomEntry.SetText(strconv.Itoa(fallback))
					v.initializing = false
				}
				return
			}
			if !clampText && (val < ChatScaleMin || val > ChatScaleMax) {
				return
			}
			pct := NormalizeChatScale(val)
			if clampText && strconv.Itoa(pct) != raw {
				v.initializing = true
				v.chatScaleCustomEntry.SetText(strconv.Itoa(pct))
				v.initializing = false
			}
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.ChatScale = pct
			})
			v.applyChatScaleUI()
			if v.onChatScaleChanged != nil {
				v.onChatScaleChanged(pct)
			}
			v.setStatus(fmt.Sprintf("Default chat panel scale updated to %d%%.", pct))
		})
	}

	v.chatScaleCustomEntry.OnChanged = func(s string) {
		applyCustomDefaultScale(s, false)
	}
	v.chatScaleCustomEntry.OnSubmitted = func(s string) {
		applyCustomDefaultScale(s, true)
	}

	v.chatScaleCustomBox = container.NewHBox(
		v.chatScaleCustomEntry,
		widget.NewLabel("% (50–300%)"),
	)

	v.chatScaleSel = widget.NewSelect(ChatScaleOptions(), func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			pct, isCustom, _ := ParseChatScaleLabel(selected)
			if isCustom {
				cur := v.defaultChatScalePct()
				v.initializing = true
				v.chatScaleCustomEntry.SetText(strconv.Itoa(cur))
				v.initializing = false
				if v.chatScaleCustomBox != nil {
					v.chatScaleCustomBox.Show()
				}
				return
			}
			if v.chatScaleCustomBox != nil {
				v.chatScaleCustomBox.Hide()
			}
			v.initializing = true
			v.chatScaleCustomEntry.SetText(strconv.Itoa(pct))
			v.initializing = false
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.Logging.ChatScale = pct
				})
			}
			v.applyChatScaleUI()
			if v.onChatScaleChanged != nil {
				v.onChatScaleChanged(pct)
			}
			v.setStatus(fmt.Sprintf("Default chat panel scale updated to %d%%.", pct))
		})
	})
	initScaleLabel := FormatChatScaleLabel(defaultScalePct)
	v.chatScaleSel.SetSelected(initScaleLabel)
	if initScaleLabel == ChatScaleLabelCustom {
		v.chatScaleCustomBox.Show()
	} else {
		v.chatScaleCustomBox.Hide()
	}

	if !cfg.Logging.Enabled {
		v.chatScaleSel.Disable()
		v.chatScaleCustomEntry.Disable()
	}

	v.animateEmotesCheck = widget.NewCheck("Animate Emotes in Logs & Activity Feed", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.Logging.AnimateEmotes = checked
				})
			}
			v.effectiveEmoteCache().SetAnimationEnabled(checked)
			if v.onAnimateEmotesChanged != nil {
				v.onAnimateEmotesChanged(checked)
			}
			if checked {
				v.setStatus("Animated emotes enabled.")
			} else {
				v.setStatus("Animated emotes disabled.")
			}
		})
	})
	v.animateEmotesCheck.SetChecked(cfg.Logging.AnimateEmotes)

	v.chatScrollDirSel = widget.NewSelect(logScrollDirOptions, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			dir := parseLogScrollDirOption(selected)
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.Logging.ChatScrollDirection = dir
				})
			}
			v.applyLogLayoutUI()
			if v.onLogLayoutChanged != nil {
				v.onLogLayoutChanged()
			}
			v.setStatus("Default log window scroll direction set to: " + selected)
		})
	})
	v.chatScrollDirSel.SetSelected(formatLogScrollDirOption(cfg.Logging.ChatScrollDirection))

	v.summaryPosSel = widget.NewSelect(logSummaryPosOptions, func(selected string) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			pos := parseLogSummaryPosOption(selected)
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.Logging.SummaryPosition = pos
				})
			}
			v.applyLogLayoutUI()
			if v.onLogLayoutChanged != nil {
				v.onLogLayoutChanged()
			}
			v.setStatus("Default alerts summary position set to: " + selected)
		})
	})
	v.summaryPosSel.SetSelected(formatLogSummaryPosOption(cfg.Logging.SummaryPosition))

	v.showChatInputCheck = widget.NewCheck("Show Send Chat Bar in Chat Log Windows", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.Logging.ShowChatInput = checked
				})
			}
			v.applyLogLayoutUI()
			if v.onLogLayoutChanged != nil {
				v.onLogLayoutChanged()
			}
			if checked {
				v.setStatus("Send Chat Bar enabled across chat log windows.")
			} else {
				v.setStatus("Send Chat Bar disabled (per-window presets still honored).")
			}
		})
	})
	v.showChatInputCheck.SetChecked(cfg.Logging.ShowChatInput)

	v.groupMessagesCheck = widget.NewCheck("Group Consecutive Messages from Same User", func(checked bool) {
		v.bus.RunUI(func() {
			if v.initializing {
				return
			}
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.Logging.GroupConsecutiveMessages = checked
				})
			}
			v.applyLogLayoutUI()
			if v.onLogLayoutChanged != nil {
				v.onLogLayoutChanged()
			}
			if checked {
				v.setStatus("Consecutive messages from the same user are now grouped in log views.")
			} else {
				v.setStatus("Consecutive message grouping disabled in log views.")
			}
		})
	})
	v.groupMessagesCheck.SetChecked(cfg.Logging.GroupConsecutiveMessages)
}

// BuildChatDisplayCard constructs the Chat Feed Display card (scale, scroll direction, summary position & animated emotes) for General -> Display & Appearance.
func (v *LogsView) BuildChatDisplayCard() *SectionCard {
	cfg := config.DefaultConfig()
	if v.session != nil {
		cfg = v.session.ConfigSnapshot()
	}
	v.ensureChatDisplayControls(cfg)
	displayGroup := NewSubgroupBox(container.NewVBox(
		NewFormRow(210, "Default Chat Panel Scale:", container.NewHBox(wrapSelectMinWidth(v.chatScaleSel, ChatScaleOptions()...), v.chatScaleCustomBox)),
		NewFormRow(210, "Default Chat Scroll Direction:", wrapSelectMinWidth(v.chatScrollDirSel, logScrollDirOptions...)),
		NewFormRow(210, "Default Alerts Summary Position:", wrapSelectMinWidth(v.summaryPosSel, logSummaryPosOptions...)),
		v.animateEmotesCheck,
		v.showChatInputCheck,
		v.groupMessagesCheck,
	))
	return NewSectionCard("Chat Feed Display", "Configure default chat font zoom, scroll direction, summary bar position, animated emotes, and chat send bar across Logs and Activity Feeds", displayGroup)
}

func formatStorageBytes(n int64) string {
	if n <= 0 {
		return "0 KB"
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	kb := float64(n) / 1024.0
	if kb < 1024.0 {
		return fmt.Sprintf("%.0f KB", kb)
	}
	mb := kb / 1024.0
	return fmt.Sprintf("%.1f MB", mb)
}

func (v *LogsView) fetchStorageStats(ctx context.Context) (eventCount, sessCount int, dbSize int64) {
	if v.session != nil && v.session.EventLogger() != nil {
		logger := v.session.EventLogger()
		if res, err := logger.Query(ctx, eventlog.QueryFilter{Limit: 1}); err == nil && res != nil {
			eventCount = res.TotalCount
		}
		if sessions, err := logger.ListSessions(ctx, 1000); err == nil {
			sessCount = len(sessions)
		}
		dbSize = logger.DBFileSize()
	}
	return eventCount, sessCount, dbSize
}

func (v *LogsView) shouldShowCoalesceSTTRow(ctx context.Context) bool {
	if v.session == nil {
		return false
	}
	if v.session.IsSTTLogsCompacted(ctx) {
		return false
	}
	preview, err := v.session.CompactHistoricalSTTLogs(ctx, true)
	return err == nil && preview.RowsRemoved > 0
}

func (v *LogsView) applyMaintenanceResultUI(e logsMaintenanceResultEvent) {
	if v.closed {
		return
	}
	if v.statEventsVal != nil {
		v.statEventsVal.Text = strconv.Itoa(e.eventCount)
		v.statEventsVal.Refresh()
	}
	if v.statSessionsVal != nil {
		v.statSessionsVal.Text = strconv.Itoa(e.sessCount)
		v.statSessionsVal.Refresh()
	}
	if v.statDBSizeVal != nil {
		v.statDBSizeVal.Text = formatStorageBytes(e.dbSize)
		v.statDBSizeVal.Refresh()
	}
	if v.coalesceSTTRow != nil {
		if e.showCoalesce {
			v.coalesceSTTRow.Show()
		} else {
			v.coalesceSTTRow.Hide()
		}
	}
}

func (v *LogsView) refreshMaintenanceWidgets(syncInTests bool) {
	if v == nil || v.closed || (v.storageStatsRow == nil && v.coalesceSTTRow == nil) {
		return
	}
	if syncInTests && testing.Testing() {
		ctx := context.Background()
		evCount, sessCount, dbSize := v.fetchStorageStats(ctx)
		showCoalesce := v.shouldShowCoalesceSTTRow(ctx)
		v.applyMaintenanceResultUI(logsMaintenanceResultEvent{
			view:         v,
			eventCount:   evCount,
			sessCount:    sessCount,
			dbSize:       dbSize,
			showCoalesce: showCoalesce,
		})
		return
	}
	if v.tasks == nil {
		return
	}
	v.tasks.RunLatest("logs.maintenance", func(ctx context.Context) UIEvent {
		evCount, sessCount, dbSize := v.fetchStorageStats(ctx)
		showCoalesce := v.shouldShowCoalesceSTTRow(ctx)
		return logsMaintenanceResultEvent{
			view:         v,
			eventCount:   evCount,
			sessCount:    sessCount,
			dbSize:       dbSize,
			showCoalesce: showCoalesce,
		}
	})
}

// BuildStorageMaintenanceCard constructs the SQLite storage summary and manual cleanup card for Settings -> Event Logs.
func (v *LogsView) BuildStorageMaintenanceCard() *SectionCard {
	if v.pruneBtn == nil || v.coalesceSTTBtn == nil {
		_ = v.BuildRetentionCard()
	}
	evTile, evVal := NewStatTileWithValueRef("Stored Events", "...", "Indexed SQLite records", colorSkyBlue)
	sessTile, sessVal := NewStatTileWithValueRef("Stream Sessions", "...", "Recorded broadcast runs", colorSuccessGreen)
	dbTile, dbVal := NewStatTileWithValueRef("Database Size", "...", "Local eventlog.db footprint", colorWarningAmber)
	v.statEventsVal = evVal
	v.statSessionsVal = sessVal
	v.statDBSizeVal = dbVal
	v.storageStatsRow = container.NewGridWithColumns(3, evTile, sessTile, dbTile)

	pruneDesc := widget.NewLabel("Delete chat and alert records older than your active retention windows and reclaim database space.")
	pruneDesc.Wrapping = fyne.TextWrapWord
	pruneRow := NewRowCard(container.NewBorder(nil, nil, nil, container.NewCenter(container.NewThemeOverride(v.pruneBtn, sharedDangerButtonTheme)), container.NewThemeOverride(pruneDesc, sharedSubtleTextTheme)))

	v.clearAvatarCacheBtn = widget.NewButtonWithIcon("Clear Avatar Cache", theme.DeleteIcon(), func() {
		removed := 0
		if v.session != nil && v.session.AvatarStore() != nil {
			removed = v.session.AvatarStore().Clear()
		}
		v.effectiveAvatarCache().Clear()
		if removed > 0 {
			v.setStatus(fmt.Sprintf("Cleared %d cached viewer avatar files.", removed))
		} else {
			v.setStatus("Viewer avatar cache cleared.")
		}
	})
	v.clearAvatarCacheBtn.Importance = widget.MediumImportance
	clearAvatarDesc := widget.NewLabel("Clear locally cached viewer avatars from disk and memory. Avatars will be re-downloaded automatically on next chat message or overlay load.")
	clearAvatarDesc.Wrapping = fyne.TextWrapWord
	clearAvatarRow := NewRowCard(container.NewBorder(nil, nil, nil, container.NewCenter(container.NewThemeOverride(v.clearAvatarCacheBtn, sharedDangerButtonTheme)), container.NewThemeOverride(clearAvatarDesc, sharedSubtleTextTheme)))

	coalesceDesc := widget.NewLabel("Merge fragmented historical voice (STT) rows across mid-sentence pauses (creates an automatic SQLite backup first).")
	coalesceDesc.Wrapping = fyne.TextWrapWord
	v.coalesceSTTRow = NewRowCard(container.NewBorder(nil, nil, nil, container.NewCenter(v.coalesceSTTBtn), container.NewThemeOverride(coalesceDesc, sharedSubtleTextTheme)))
	v.coalesceSTTRow.Hide()
	v.refreshMaintenanceWidgets(true)

	body := container.NewVBox(
		NewSubsectionHeader("Database Footprint"),
		v.storageStatsRow,
		NewSubsectionHeader("Manual Cleanup"),
		pruneRow,
		clearAvatarRow,
		v.coalesceSTTRow,
	)
	return NewSectionCard("Storage & Database Maintenance", "Monitor local event log storage and prune expired records on demand", body)
}

func (v *LogsView) syncLogSTTWhenOfflineEnabled(loggingEnabled, logSTTEnabled bool) {
	if v.logSTTWhenOfflineCheck == nil {
		return
	}
	if loggingEnabled && logSTTEnabled {
		v.logSTTWhenOfflineCheck.Enable()
	} else {
		v.logSTTWhenOfflineCheck.Disable()
	}
}

func (v *LogsView) setCoalescingSTTBusyUI(busy bool) bool {
	if busy {
		if v.coalescingSTT || v.closed {
			return false
		}
		v.coalescingSTT = true
	} else {
		v.coalescingSTT = false
	}
	if v.coalesceSTTBtn != nil {
		if busy {
			v.coalesceSTTBtn.Disable()
		} else if v.session != nil {
			if cfg := v.session.ConfigSnapshot(); cfg != nil && cfg.Logging.Enabled {
				v.coalesceSTTBtn.Enable()
			}
		}
	}
	return true
}

func (v *LogsView) triggerHistoricalSTTCoalesce() {
	v.bus.RunUI(func() {
		if v.session == nil || !v.setCoalescingSTTBusyUI(true) {
			return
		}
		if testing.Testing() {
			preview, err := v.session.CompactHistoricalSTTLogs(context.Background(), true)
			v.handleSTTCoalescePreviewUI(logsSTTCoalescePreviewEvent{view: v, preview: preview, err: err})
			return
		}
		if v.tasks == nil {
			v.setCoalescingSTTBusyUI(false)
			return
		}
		sess := v.session
		v.tasks.Run(func(ctx context.Context) UIEvent {
			preview, err := sess.CompactHistoricalSTTLogs(ctx, true)
			return logsSTTCoalescePreviewEvent{view: v, preview: preview, err: err}
		})
	})
}

func (v *LogsView) handleSTTCoalescePreviewUI(e logsSTTCoalescePreviewEvent) {
	if e.err != nil {
		v.setCoalescingSTTBusyUI(false)
		v.setStatus("STT log coalesce error: " + e.err.Error())
		if v.window != nil {
			dialog.ShowError(e.err, v.window)
		}
		return
	}
	if e.preview.RowsRemoved == 0 {
		v.setCoalescingSTTBusyUI(false)
		v.refreshMaintenanceWidgets(true)
		msg := "Historical STT logs are already clean — no fragmented rows found."
		v.setStatus(msg)
		if v.window != nil {
			dialog.ShowInformation("Coalesce STT Logs", msg, v.window)
		}
		return
	}
	if v.window == nil {
		v.startHistoricalSTTCoalesceUI(e.preview.MaxCreatedAtMs)
		return
	}
	confirmMsg := fmt.Sprintf(
		"Merge %d fragmented voice (STT) rows across %d thought groups?\n\nSTT rows: %d -> %d (-%d rows).\n\nA full SQLite backup will be created automatically alongside events.db before any rows are modified.",
		e.preview.RowsRemoved+e.preview.MergedGroups,
		e.preview.MergedGroups,
		e.preview.ScannedRows,
		e.preview.AfterRows,
		e.preview.RowsRemoved,
	)
	maxCreatedAtMs := e.preview.MaxCreatedAtMs
	dialog.ShowConfirm("Coalesce Historical STT Logs", confirmMsg, func(ok bool) {
		v.bus.RunUI(func() {
			if !ok {
				v.setCoalescingSTTBusyUI(false)
				return
			}
			v.startHistoricalSTTCoalesceUI(maxCreatedAtMs)
		})
	}, v.window)
}

func (v *LogsView) applyHistoricalSTTCoalesce() {
	v.bus.RunUI(func() {
		if v.session == nil || !v.setCoalescingSTTBusyUI(true) {
			return
		}
		v.startHistoricalSTTCoalesceUI(0)
	})
}

func (v *LogsView) startHistoricalSTTCoalesceUI(maxCreatedAtMs int64) {
	if v.session == nil {
		v.setCoalescingSTTBusyUI(false)
		return
	}
	if testing.Testing() {
		res, err := v.session.CompactHistoricalSTTLogsUpTo(context.Background(), false, maxCreatedAtMs)
		v.handleSTTCoalesceDoneUI(logsSTTCoalesceDoneEvent{view: v, res: res, err: err})
		return
	}
	if v.tasks == nil {
		v.setCoalescingSTTBusyUI(false)
		return
	}
	sess := v.session
	v.tasks.Run(func(ctx context.Context) UIEvent {
		res, err := sess.CompactHistoricalSTTLogsUpTo(ctx, false, maxCreatedAtMs)
		return logsSTTCoalesceDoneEvent{view: v, res: res, err: err}
	})
}

func (v *LogsView) handleSTTCoalesceDoneUI(e logsSTTCoalesceDoneEvent) {
	v.setCoalescingSTTBusyUI(false)
	if e.err != nil {
		v.setStatus("STT log coalesce error: " + e.err.Error())
		if v.window != nil {
			dialog.ShowError(e.err, v.window)
		}
		return
	}
	v.refreshMaintenanceWidgets(true)
	if e.res.RowsRemoved == 0 {
		v.setStatus("Historical STT logs are already clean — no fragmented rows found.")
		return
	}
	msg := fmt.Sprintf("Coalesced %d fragmented STT rows into %d entries (%d -> %d).", e.res.RowsRemoved+e.res.MergedGroups, e.res.MergedGroups, e.res.ScannedRows, e.res.AfterRows)
	if e.res.BackupPath != "" {
		msg += " Backup saved: " + filepath.Base(e.res.BackupPath)
	}
	v.setStatus(msg)
	if v.window != nil {
		dialog.ShowInformation("Coalesce STT Logs Complete", msg, v.window)
	}
}

// SyncFromConfig updates the retention and chat scale controls from the active session config.
func (v *LogsView) SyncFromConfig() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.invalidateCachedLogConfig()
		if v.session == nil {
			return
		}
		cfg := v.session.ConfigSnapshot()
		if cfg == nil {
			return
		}
		v.initializing = true
		defer func() { v.initializing = false }()

		if v.enableLogCheck != nil && v.enableLogCheck.Checked != cfg.Logging.Enabled {
			v.enableLogCheck.SetChecked(cfg.Logging.Enabled)
		}
		if v.logSTTCheck != nil && v.logSTTCheck.Checked != cfg.Logging.EffectiveLogSTT() {
			v.logSTTCheck.SetChecked(cfg.Logging.EffectiveLogSTT())
		}
		if v.logSTTWhenOfflineCheck != nil && v.logSTTWhenOfflineCheck.Checked != cfg.Logging.LogSTTWhenOffline {
			v.logSTTWhenOfflineCheck.SetChecked(cfg.Logging.LogSTTWhenOffline)
		}
		v.syncLogSTTWhenOfflineEnabled(cfg.Logging.Enabled, cfg.Logging.EffectiveLogSTT())
		pct := NormalizeChatScale(cfg.Logging.ChatScale)
		lbl := FormatChatScaleLabel(pct)
		if v.chatScaleSel != nil {
			v.chatScaleSel.SetSelected(lbl)
		}
		if v.chatScaleCustomEntry != nil {
			v.chatScaleCustomEntry.SetText(strconv.Itoa(pct))
		}
		if v.chatScaleCustomBox != nil {
			if lbl == ChatScaleLabelCustom {
				v.chatScaleCustomBox.Show()
			} else {
				v.chatScaleCustomBox.Hide()
			}
		}
		if v.animateEmotesCheck != nil && v.animateEmotesCheck.Checked != cfg.Logging.AnimateEmotes {
			v.animateEmotesCheck.SetChecked(cfg.Logging.AnimateEmotes)
		}
		if v.chatScrollDirSel != nil {
			v.chatScrollDirSel.SetSelected(formatLogScrollDirOption(cfg.Logging.ChatScrollDirection))
		}
		if v.summaryPosSel != nil {
			v.summaryPosSel.SetSelected(formatLogSummaryPosOption(cfg.Logging.SummaryPosition))
		}
		if v.showChatInputCheck != nil && v.showChatInputCheck.Checked != cfg.Logging.ShowChatInput {
			v.showChatInputCheck.SetChecked(cfg.Logging.ShowChatInput)
		}
		if v.groupMessagesCheck != nil && v.groupMessagesCheck.Checked != cfg.Logging.GroupConsecutiveMessages {
			v.groupMessagesCheck.SetChecked(cfg.Logging.GroupConsecutiveMessages)
		}
		v.syncChatInputVisibility()
		v.syncChatTargetPicker()
		if v.logStyleEd != nil {
			v.logStyleEd.RefreshFromConfig()
		}
		v.refreshLiveLogCards()
	})
}

// SyncLoggingState updates retention and live tail controls to reflect whether event logging is enabled.
func (v *LogsView) SyncLoggingState(enabled bool) {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.syncLoggingStateUI(enabled)
	})
}

func (v *LogsView) syncLoggingStateUI(enabled bool) {
	if v.enableLogCheck != nil && v.enableLogCheck.Checked != enabled {
		v.initializing = true
		v.enableLogCheck.SetChecked(enabled)
		v.initializing = false
	}
	if v.logSTTCheck != nil {
		if enabled {
			v.logSTTCheck.Enable()
		} else {
			v.logSTTCheck.Disable()
		}
	}
	v.syncLogSTTWhenOfflineEnabled(enabled, v.logSTTCheck != nil && v.logSTTCheck.Checked)
	if v.chatRetSel != nil {
		if enabled {
			v.chatRetSel.Enable()
		} else {
			v.chatRetSel.Disable()
		}
	}
	if v.eventRetSel != nil {
		if enabled {
			v.eventRetSel.Enable()
		} else {
			v.eventRetSel.Disable()
		}
	}
	if v.chatScaleSel != nil {
		if enabled {
			v.chatScaleSel.Enable()
		} else {
			v.chatScaleSel.Disable()
		}
	}
	if v.chatScaleCustomEntry != nil {
		if enabled {
			v.chatScaleCustomEntry.Enable()
		} else {
			v.chatScaleCustomEntry.Disable()
		}
	}
	if v.pruneBtn != nil {
		if enabled {
			v.pruneBtn.Enable()
		} else {
			v.pruneBtn.Disable()
		}
	}
	if v.coalesceSTTBtn != nil {
		if enabled {
			v.coalesceSTTBtn.Enable()
		} else {
			v.coalesceSTTBtn.Disable()
		}
	}
	if v.disabledBanner != nil {
		if enabled {
			v.disabledBanner.Hide()
		} else {
			v.disabledBanner.Show()
		}
	}
	if v.liveTailCheck != nil {
		if enabled {
			v.liveTailCheck.Enable()
		} else {
			v.liveTailCheck.Disable()
		}
	}
	if v.addLiveLogBtn != nil {
		if enabled {
			v.addLiveLogBtn.Enable()
		} else {
			v.addLiveLogBtn.Disable()
		}
	}
	v.refreshLiveLogCards()
}

func parseRetentionDays(label string, fallback int) int {
	switch label {
	case "7 Days":
		return 7
	case "14 Days":
		return 14
	case "30 Days":
		return 30
	case "90 Days":
		return 90
	case "180 Days":
		return 180
	case "365 Days":
		return 365
	case "Keep Forever":
		return 0
	default:
		return fallback
	}
}

func formatRetentionDays(days int) string {
	switch days {
	case 0:
		return "Keep Forever"
	case 7:
		return "7 Days"
	case 14:
		return "14 Days"
	case 30:
		return "30 Days"
	case 90:
		return "90 Days"
	case 180:
		return "180 Days"
	case 365:
		return "365 Days"
	default:
		return "30 Days"
	}
}
