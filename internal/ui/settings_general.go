package ui

import (
	"context"
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

var settingsReloadTTSEngineOnBackupApply = true

func (v *SettingsView) buildFeaturesCard() *SectionCard {
	cfg := v.currentConfig()

	v.enableTTSCheck = widget.NewCheck("Enable Text-to-Speech (TTS)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Enabled = checked
		})
		v.ttsEnabled = checked
		if !checked {
			if v.session != nil {
				eng := v.session.Engine()
				v.engine = nil
				v.session.SetEngine(nil)
				if eng != nil {
					v.ensureTasks().Run(func(context.Context) UIEvent {
						_ = eng.Close()
						tts.ReclaimOSMemory()
						return nil
					})
				}
			}
			v.setStatus("Text-to-Speech disabled.")
		} else {
			v.setStatus("Enabling Text-to-Speech...")
			if v.session == nil || v.session.Engine() == nil {
				v.reloadTTSEngine(v.refreshPackLabels)
			} else {
				v.setStatus("Text-to-Speech enabled.")
			}
		}
		if v.ttsOutputModeCard != nil {
			if checked {
				v.ttsOutputModeCard.Show()
			} else {
				v.ttsOutputModeCard.Hide()
			}
		}
		if v.globalVoiceCard != nil {
			if checked {
				v.globalVoiceCard.Show()
			} else {
				v.globalVoiceCard.Hide()
			}
		}
		if v.micGateCard != nil {
			if checked {
				v.micGateCard.Show()
			} else {
				v.micGateCard.Hide()
			}
		}
		if v.generalBox != nil {
			v.generalBox.Refresh()
		}
		if v.ttsBox != nil {
			v.ttsBox.Refresh()
		}
		if v.ttsPanel != nil {
			v.ttsPanel.SyncVisibility()
		}
		v.SyncPlatformTabVisibility()
		if v.onTTSChanged != nil {
			v.onTTSChanged(checked)
		}
		v.applyTTSStateUI(checked)
	})
	v.enableTTSCheck.SetChecked(cfg.TTS.Enabled)

	v.enableLogCheck = widget.NewCheck("Enable Event Logging", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Logging.Enabled = checked
		})
		v.loggingEnabled = checked
		if v.session != nil && v.session.EventLogger() != nil {
			v.session.EventLogger().SetEnabled(checked)
		}
		if v.logsView != nil {
			v.logsView.SyncLoggingState(checked)
		}
		v.SyncPlatformTabVisibility()
		if v.onLoggingChanged != nil {
			v.onLoggingChanged(checked)
		}
		if checked {
			v.setStatus("Event logging enabled.")
		} else {
			v.setStatus("Event logging disabled.")
		}
	})
	v.enableLogCheck.SetChecked(cfg.Logging.Enabled)

	v.enableBotCheck = widget.NewCheck("Enable Bot Automation Engine", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Bot.Enabled = checked
		})
		v.botEnabled = checked
		if v.onBotChanged != nil {
			v.onBotChanged(checked)
		}
		if checked {
			v.setStatus("Bot Automation Engine enabled. Open the Bot tab in the top navigation bar.")
		} else {
			v.setStatus("Bot Automation Engine disabled.")
		}
	})
	v.enableBotCheck.SetChecked(cfg.Bot.Enabled)
	v.botEnabled = cfg.Bot.Enabled

	v.enableTranslationCheck = widget.NewCheck("Enable Chat Translation (Auto-Detect)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Translation.Enabled = checked
		})
		v.translationEnabled = checked
		v.SyncPlatformTabVisibility()
		v.refreshPlatformOverrides()
		if checked {
			v.setStatus("Chat Translation enabled. Configure target language and provider in the Translation tab.")
		} else {
			v.setStatus("Chat Translation disabled.")
		}
	})
	v.enableTranslationCheck.SetChecked(cfg.Translation.Enabled)

	v.enableVoiceDetectionCheck = widget.NewCheck("Enable Speech Recognition (Whisper STT)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.SetVoiceDetectionEnabled(checked)
		})
		v.applyVoiceDetectionUIState()
		if v.onVoiceDetectionChanged != nil {
			v.onVoiceDetectionChanged(checked)
		}
		if checked {
			v.setStatus("Voice Detection enabled. Configure microphone and Whisper model below.")
		} else {
			v.setStatus("Voice Detection disabled (Whisper unloaded; Voice Subtitles & Bot Voice Commands paused).")
		}
	})
	v.enableVoiceDetectionCheck.SetChecked(cfg.EffectiveVoiceDetectionEnabled())

	v.enableVoiceSubtitlesCheck = widget.NewCheck("Enable Voice Subtitles (OBS Overlay)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.Enabled = checked
			if checked {
				c.SetVoiceDetectionEnabled(true)
				if !c.WebSocket.SubtitlesOverlayEnabled {
					c.WebSocket.SubtitlesOverlayEnabled = true
				}
			}
		})
		v.applyVoiceDetectionUIState()
		if checked && v.onVoiceDetectionChanged != nil {
			v.onVoiceDetectionChanged(true)
		}
		if checked {
			v.setStatus("Voice Subtitles enabled. Configure languages and layout in the Voice Subtitles tab.")
		} else {
			v.setStatus("Voice Subtitles disabled.")
		}
	})
	v.enableVoiceSubtitlesCheck.SetChecked(cfg.VoiceSubtitles.Enabled)

	v.checkUpdatesCheck = widget.NewCheck("Automatically check for updates on startup", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Update.CheckOnStartup = checked
		})
	})
	v.checkUpdatesCheck.SetChecked(cfg.Update.CheckOnStartup)

	checkNowBtn := widget.NewButtonWithIcon("Check for Updates Now", theme.ViewRefreshIcon(), func() {
		TriggerManualUpdateCheck(v.window, v.session, v.setStatus)
	})
	checkNowBtn.Importance = widget.HighImportance

	updateRow := container.NewBorder(nil, nil, nil, checkNowBtn, v.checkUpdatesCheck)

	cardContent := container.NewVBox(
		NewSubsectionHeader("Core Subsystems"),
		NewSubgroupBox(container.NewGridWithColumns(
			2,
			v.enableTTSCheck,
			v.enableLogCheck,
			v.enableBotCheck,
			v.enableTranslationCheck,
			v.enableVoiceDetectionCheck,
			v.enableVoiceSubtitlesCheck,
		)),
		NewSubsectionHeader("Updates"),
		NewSubgroupBox(updateRow),
	)

	return NewSectionCard("Application Features", "Enable or disable core system features", cardContent)
}

func (v *SettingsView) buildGeneralSummaryCard() *SectionCard {
	subTile, subVal := NewStatTileWithValueRef("Core Subsystems", "", "", colorSkyBlue)
	platTile, platVal := NewStatTileWithValueRef("Streaming Platforms", "", "", colorSuccessGreen)
	v.generalSummarySubVal = subVal
	v.generalSummaryPlatVal = platVal
	v.RefreshGeneralSummary()

	return NewSectionCard(
		"System Overview",
		"",
		container.NewGridWithColumns(
			3,
			subTile,
			platTile,
			NewStatTile("Config Persistence", "Auto-Saved", "", colorWarningAmber),
		),
	)
}

// RefreshGeneralSummary updates the System Overview stat tiles in Settings -> General to match the active configuration.
func (v *SettingsView) RefreshGeneralSummary() {
	if v == nil {
		return
	}
	cfg := v.currentConfig()
	activeSub := 0
	activePlat := 0
	if cfg != nil {
		for _, on := range []bool{
			cfg.TTS.Enabled,
			cfg.Logging.Enabled,
			cfg.Bot.Enabled,
			cfg.Translation.Enabled,
			cfg.EffectiveVoiceDetectionEnabled(),
			cfg.VoiceSubtitles.Enabled,
		} {
			if on {
				activeSub++
			}
		}
		for _, id := range []string{"twitch", "youtube", "tiktok", "kick"} {
			if p, ok := cfg.Platforms[id]; !ok || p.EverEnabled || p.Enabled {
				activePlat++
			}
		}
	}
	if v.generalSummarySubVal != nil {
		v.generalSummarySubVal.Text = fmt.Sprintf("%d / 6 Active", activeSub)
		v.generalSummarySubVal.Refresh()
	}
	if v.generalSummaryPlatVal != nil {
		v.generalSummaryPlatVal.Text = fmt.Sprintf("%d / 4 Enabled", activePlat)
		v.generalSummaryPlatVal.Refresh()
	}
}

func (v *SettingsView) applyVoiceDetectionUIState() {
	cfg := v.currentConfig()
	vdOn := false
	vsOn := false
	vsRawOn := false
	if cfg != nil {
		vdOn = cfg.EffectiveVoiceDetectionEnabled()
		vsOn = cfg.EffectiveVoiceSubtitlesEnabled()
		vsRawOn = cfg.VoiceSubtitles.Enabled
	}
	v.voiceDetectionEnabled = vdOn
	v.voiceSubtitlesEnabled = vsOn

	prevInit := v.initializing
	v.initializing = true
	if v.enableVoiceDetectionCheck != nil {
		v.enableVoiceDetectionCheck.SetChecked(vdOn)
	}
	if v.enableVoiceSubtitlesCheck != nil {
		v.enableVoiceSubtitlesCheck.SetChecked(vsRawOn)
	}
	if v.wsSubtitlesOverlayCheck != nil && cfg != nil {
		v.wsSubtitlesOverlayCheck.SetChecked(cfg.WebSocket.SubtitlesOverlayEnabled)
	}
	v.initializing = prevInit

	v.syncVoiceSubtitlesPageVisibility()
	if v.generalBox != nil {
		v.generalBox.Refresh()
	}
	if v.generalPanel != nil {
		v.generalPanel.SyncVisibility()
	}
	v.refreshWSStatusLabel()
	v.SyncPlatformTabVisibility()
	v.refreshVoiceSubtitleModelStatus()
	v.refreshVoiceDetectionSummary()
	v.SyncSTTStatus(false, false, "")
	v.RefreshGeneralSummary()
}


func (v *SettingsView) buildTrayCard() *SectionCard {
	cfg := v.currentConfig()

	restoreTrayChecks := func() {
		latest := v.currentConfig()
		prevInit := v.initializing
		v.initializing = true
		if v.keepInTrayCheck != nil {
			v.keepInTrayCheck.SetChecked(latest.Tray.EffectiveKeepInTrayOnClose())
		}
		if v.startMinimizedCheck != nil {
			v.startMinimizedCheck.SetChecked(latest.Tray.StartMinimizedToTray)
		}
		v.initializing = prevInit
	}

	saveTray := func(keepInTray, startMinimized bool) error {
		if v.session != nil {
			err := v.session.SaveTrayConfig(keepInTray, startMinimized)
			v.cfg = v.session.Config()
			return err
		}
		if v.cfg != nil {
			v.cfg.Tray.SetKeepInTrayOnClose(keepInTray)
			v.cfg.Tray.StartMinimizedToTray = startMinimized
		}
		return nil
	}

	v.keepInTrayCheck = widget.NewCheck("Keep in system tray on close", func(checked bool) {
		if v.initializing {
			return
		}
		cur := v.currentConfig()
		if err := saveTray(checked, cur.Tray.StartMinimizedToTray); err != nil {
			restoreTrayChecks()
			v.setStatus("Failed to save tray settings: " + err.Error())
			return
		}
		if checked {
			v.setStatus("Closing the window will keep TownCrier running in the system tray.")
		} else {
			v.setStatus("Closing the window will quit TownCrier.")
		}
	})
	v.keepInTrayCheck.SetChecked(cfg.Tray.EffectiveKeepInTrayOnClose())

	v.startMinimizedCheck = widget.NewCheck("Start minimized to system tray", func(checked bool) {
		if v.initializing {
			return
		}
		cur := v.currentConfig()
		if err := saveTray(cur.Tray.EffectiveKeepInTrayOnClose(), checked); err != nil {
			restoreTrayChecks()
			v.setStatus("Failed to save tray settings: " + err.Error())
			return
		}
		if checked {
			v.setStatus("TownCrier will start minimized to the system tray on next launch.")
		} else {
			v.setStatus("TownCrier will open normally on launch.")
		}
	})
	v.startMinimizedCheck.SetChecked(cfg.Tray.StartMinimizedToTray)

	return NewSectionCard(
		"System Tray & Startup",
		"Closing the window keeps TTS, chat connectors, bot automation, overlays, and plugins running in the background. Use the tray icon menu to quit. You can also pass --minimized on launch to start hidden in the tray.",
		container.NewVBox(v.keepInTrayCheck, v.startMinimizedCheck),
	)
}

func (v *SettingsView) buildServicesCard() *SectionCard {
	twitchCfg, hasTwitch := v.cfg.Platforms["twitch"]
	twitchVisible := !hasTwitch || twitchCfg.EverEnabled || twitchCfg.Enabled

	v.twitchCheck = widget.NewCheck("Twitch", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["twitch"]
			if !ok {
				p = config.DefaultConfig().Platforms["twitch"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["twitch"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.twitchCheck.SetChecked(twitchVisible)

	ytCfg, hasYT := v.cfg.Platforms["youtube"]
	ytVisible := !hasYT || ytCfg.EverEnabled || ytCfg.Enabled

	v.youtubeCheck = widget.NewCheck("YouTube Live", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["youtube"]
			if !ok {
				p = config.DefaultConfig().Platforms["youtube"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["youtube"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.youtubeCheck.SetChecked(ytVisible)

	ttCfg, hasTT := v.cfg.Platforms["tiktok"]
	ttVisible := !hasTT || ttCfg.EverEnabled || ttCfg.Enabled

	v.tiktokCheck = widget.NewCheck("TikTok Live", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["tiktok"]
			if !ok {
				p = config.DefaultConfig().Platforms["tiktok"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["tiktok"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.tiktokCheck.SetChecked(ttVisible)

	kickCfg, hasKick := v.cfg.Platforms["kick"]
	kickVisible := !hasKick || kickCfg.EverEnabled || kickCfg.Enabled

	v.kickCheck = widget.NewCheck("Kick", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["kick"]
			if !ok {
				p = config.DefaultConfig().Platforms["kick"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["kick"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.kickCheck.SetChecked(kickVisible)

	servicesGrid := container.NewGridWithColumns(
		2,
		v.twitchCheck,
		v.youtubeCheck,
		v.tiktokCheck,
		v.kickCheck,
	)

	cardContent := container.NewVBox(
		servicesGrid,
		NewCalloutBanner("Unchecking a streaming service hides its sidebar tab and unloads its chat connector until re-enabled.", badgeSky),
	)

	return NewSectionCard("Streaming Services", "Show/hide platform tabs and load or unload their connectors", cardContent)
}


func (v *SettingsView) buildDisplayCard() *SectionCard {
	v.uiScaleSelect = widget.NewSelect(UIScaleOptions(), func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseUIScaleLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.UIScale = mode
		})
		ApplyUIScale(fyne.CurrentApp(), mode)
		v.setStatus("UI Scale updated to " + selected)
	})
	v.uiScaleSelect.SetSelected(FormatUIScaleLabel(v.cfg.UIScale))

	scaleRow := container.NewHBox(widget.NewLabel("UI Scale:"), wrapSelectMinWidth(v.uiScaleSelect, UIScaleOptions()...))
	cardContent := container.NewVBox(
		scaleRow,
	)

	return NewSectionCard("Display & Scaling", "Lock DPI scaling or customize interface zoom", cardContent)
}

func (v *SettingsView) buildBackupCards() (*SectionCard, *SectionCard) {
	descLbl := widget.NewLabel(
		"Export portable .zip backups (config, viewer voices & logs — credentials excluded) or restore schema snapshots.",
	)
	descLbl.Wrapping = fyne.TextWrapWord

	applyImportedOrRestored := func(newCfg *config.Config, modelsChanged bool, dbRestored bool) {
		if newCfg != nil {
			v.cfg = newCfg.Clone()
		}
		v.SyncFromConfig()
		v.SyncTTSState(v.cfg.TTS.Enabled)
		v.SyncLoggingState(v.cfg.Logging.Enabled)
		v.SyncPlatformTabVisibility()
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
		if v.onModelsChanged != nil {
			v.onModelsChanged()
		}
		if v.onBackupApplied != nil {
			v.onBackupApplied(v.cfg, dbRestored)
		}
		if modelsChanged && settingsReloadTTSEngineOnBackupApply {
			v.reloadTTSEngine(nil)
		}
	}

	v.exportBackupBtn = widget.NewButtonWithIcon("Export Backup", theme.DownloadIcon(), func() {
		dlg := NewSupportBackupDialog(v.window, v.session, v.setStatus)
		dlg.Show()
	})
	v.exportBackupBtn.Importance = widget.HighImportance

	v.importBackupBtn = widget.NewButtonWithIcon("Import Backup", theme.UploadIcon(), func() {
		ShowBackupImportFilePicker(v.window, v.session, func(newCfg *config.Config, modelsChanged bool) {
			applyImportedOrRestored(newCfg, modelsChanged, true)
		}, v.setStatus)
	})
	v.importBackupBtn.Importance = widget.MediumImportance

	btnRow := newPaddingBox(0, 8, 0, 8, container.NewHBox(
		v.exportBackupBtn,
		v.importBackupBtn,
	))

	bundleStrip := container.NewGridWithColumns(
		3,
		NewStatTile("Settings", "config.json", "Rules, voices, hotkeys & routing", colorSkyBlue),
		NewStatTile("Viewers", "Profiles DB", "Custom chatter voices & blocks", colorSuccessGreen),
		NewStatTile("History", "Event Logs", "SQLite logs (no OAuth tokens)", colorWarningAmber),
	)

	cardContent := container.NewVBox(
		newPaddingBox(0, 0, 0, 6, container.NewThemeOverride(descLbl, sharedSubtleTextTheme)),
		bundleStrip,
		widget.NewSeparator(),
		btnRow,
	)

	snapDescLbl := widget.NewLabel("Automatic pre-migration snapshots capture config.json and databases before schema upgrades.")
	snapDescLbl.Wrapping = fyne.TextWrapWord

	configInfoLbl := widget.NewLabel("Stored locally in AppData; backups preserve settings, chatter voice rules, and searchable logs.")
	configInfoLbl.Wrapping = fyne.TextWrapWord
	oauthInfoLbl := widget.NewLabel("Protected in Windows Credential Manager and intentionally excluded from exported .zip backups.")
	oauthInfoLbl.Wrapping = fyne.TextWrapWord

	inspectSnapBtn := widget.NewButtonWithIcon("Inspect & Roll Back Snapshots", theme.HistoryIcon(), func() {
		ShowSchemaSnapshotsDialog(v.window, v.session, func(newCfg *config.Config, dbRestored bool) {
			applyImportedOrRestored(newCfg, false, dbRestored)
		}, v.setStatus)
	})
	inspectSnapBtn.Importance = widget.MediumImportance
	v.schemaSnapshotsBtn = inspectSnapBtn

	safetyContent := container.NewVBox(
		NewSubsectionHeader("Automatic Schema Snapshots"),
		NewSubgroupBox(container.NewBorder(nil, nil, NewBadgePill("Active", badgeEmerald), inspectSnapBtn, container.NewThemeOverride(snapDescLbl, sharedMutedTextTheme))),
		NewSubsectionHeader("Local Storage & Credential Isolation"),
		NewSubgroupBox(container.NewVBox(
			NewFormRow(175, "Local Profiles & DB:", container.NewThemeOverride(configInfoLbl, sharedMutedTextTheme)),
			NewFormRow(175, "OAuth & API Keys:", container.NewThemeOverride(oauthInfoLbl, sharedMutedTextTheme)),
		)),
		NewCalloutBanner("Export a portable .zip backup before migrating to a new streaming PC to carry over all custom voices, viewer overrides, and Event Logs.", badgeSky),
	)

	backupCard := NewSectionCard("Backup, Restore & Migration", "Export or import .zip backups across PCs or roll back schema snapshots", cardContent)
	dataSafetyCard := NewSectionCard("Local Storage & Automatic Protection", "How credentials, database snapshots, and migration safety work on this PC", safetyContent)
	return backupCard, dataSafetyCard
}

