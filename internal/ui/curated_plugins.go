package ui

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	_ "golang.org/x/image/webp"

	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	curatedIconCacheMaxEntries = 64
	curatedIconCacheMaxBytes   = 16 * 1024 * 1024
	curatedIconMaxBytes        = 1 * 1024 * 1024
	curatedIconFetchTimeout    = 8 * time.Second
)

var (
	curatedFallbackWASMIcon = fyne.NewStaticResource("curated_wasm_fallback.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 44 44" width="44" height="44">`+
			`<polygon points="22,6 36,14 36,30 22,38 8,30 8,14" fill="none" stroke="#38BDF8" stroke-width="2.4" stroke-linejoin="round"/>`+
			`<path d="M8,14 L22,22 L36,14 M22,22 L22,38" fill="none" stroke="#38BDF8" stroke-width="2" stroke-linejoin="round"/>`+
			`<circle cx="22" cy="14" r="2.2" fill="#7DD3FC"/>`+
			`</svg>`))

	curatedFallbackNativeIcon = fyne.NewStaticResource("curated_native_fallback.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 44 44" width="44" height="44">`+
			`<rect x="7" y="9" width="30" height="26" rx="4" fill="none" stroke="#F59E0B" stroke-width="2.4"/>`+
			`<line x1="7" y1="16" x2="37" y2="16" stroke="#F59E0B" stroke-width="2"/>`+
			`<path d="M13,22 L18,26 L13,30" fill="none" stroke="#F59E0B" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/>`+
			`<line x1="21" y1="30" x2="30" y2="30" stroke="#FCD34D" stroke-width="2.4" stroke-linecap="round"/>`+
			`</svg>`))

	defaultCuratedIconCache = newCuratedIconCache(nil)
)

type curatedIconResult struct {
	resource fyne.Resource
	img      image.Image
	size     int
}

type cachedCuratedIcon struct {
	key string
	res curatedIconResult
}

type curatedIconCache struct {
	mu         sync.Mutex
	client     *http.Client
	isDefault  bool
	allowHTTP  bool // reserved for loopback httptest verification
	items      map[string]*list.Element
	lru        *list.List
	totalBytes int
	inflight   map[string][]func(curatedIconResult, error)
}

func newCuratedIconCache(client *http.Client) *curatedIconCache {
	isDefault := false
	if client == nil {
		client = &http.Client{Timeout: curatedIconFetchTimeout}
		isDefault = true
	}
	return &curatedIconCache{
		client:    client,
		isDefault: isDefault,
		items:     make(map[string]*list.Element),
		lru:       list.New(),
		inflight:  make(map[string][]func(curatedIconResult, error)),
	}
}

func (c *curatedIconCache) Fetch(rawURL string, cb func(curatedIconResult, error)) {
	cleanURL := strings.TrimSpace(rawURL)
	if cleanURL == "" {
		if cb != nil {
			cb(curatedIconResult{}, errors.New("empty icon URL"))
		}
		return
	}
	u, err := url.Parse(cleanURL)
	if err != nil || u == nil || u.Host == "" {
		if cb != nil {
			cb(curatedIconResult{}, errors.New("invalid icon URL"))
		}
		return
	}
	scheme := strings.ToLower(u.Scheme)
	allowedLocalHTTP := c.allowHTTP && scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")
	if scheme != "https" && !allowedLocalHTTP {
		if cb != nil {
			cb(curatedIconResult{}, errors.New("icon URLs must use https://"))
		}
		return
	}
	if u.User != nil {
		if cb != nil {
			cb(curatedIconResult{}, errors.New("embedded credentials in icon URLs are disallowed"))
		}
		return
	}
	if c.isDefault && testguard.Active() {
		if cb != nil {
			cb(curatedIconResult{}, errors.New("external icon fetch skipped during unit tests"))
		}
		return
	}

	c.mu.Lock()
	if el, ok := c.items[cleanURL]; ok {
		c.lru.MoveToFront(el)
		res := el.Value.(*cachedCuratedIcon).res
		c.mu.Unlock()
		if cb != nil {
			cb(res, nil)
		}
		return
	}
	if _, pending := c.inflight[cleanURL]; pending {
		if cb != nil {
			c.inflight[cleanURL] = append(c.inflight[cleanURL], cb)
		}
		c.mu.Unlock()
		return
	}
	var cbs []func(curatedIconResult, error)
	if cb != nil {
		cbs = []func(curatedIconResult, error){cb}
	}
	c.inflight[cleanURL] = cbs
	c.mu.Unlock()

	go func() {
		res, fetchErr := c.downloadAndDecode(cleanURL, u)

		c.mu.Lock()
		waiters := c.inflight[cleanURL]
		delete(c.inflight, cleanURL)
		if fetchErr == nil {
			c.insertLocked(cleanURL, res)
		}
		c.mu.Unlock()

		for _, w := range waiters {
			if w != nil {
				w(res, fetchErr)
			}
		}
	}()
}

func (c *curatedIconCache) downloadAndDecode(rawURL string, parsed *url.URL) (curatedIconResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), curatedIconFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return curatedIconResult{}, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return curatedIconResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return curatedIconResult{}, errors.New("icon HTTP error: " + resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, curatedIconMaxBytes+1))
	if err != nil {
		return curatedIconResult{}, err
	}
	if len(data) > curatedIconMaxBytes {
		return curatedIconResult{}, errors.New("icon exceeds 1 MiB limit")
	}

	if looksLikeSVGIcon(parsed, resp.Header.Get("Content-Type"), data) {
		sum := sha256.Sum256(data)
		return curatedIconResult{
			resource: fyne.NewStaticResource(fmt.Sprintf("curated_icon_%x.svg", sum[:8]), data),
			size:     len(data),
		}, nil
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return curatedIconResult{}, err
	}
	bounds := img.Bounds()
	approxBytes := max(bounds.Dx()*bounds.Dy()*4, len(data))
	return curatedIconResult{
		img:  img,
		size: approxBytes,
	}, nil
}

func looksLikeSVGIcon(u *url.URL, contentType string, data []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "image/svg+xml") {
		return true
	}
	if u != nil && strings.EqualFold(path.Ext(u.Path), ".svg") {
		return true
	}
	trimmed := strings.TrimSpace(string(data))
	if len(trimmed) > 256 {
		trimmed = trimmed[:256]
	}
	lower := strings.ToLower(trimmed)
	return strings.Contains(lower, "<svg")
}

func (c *curatedIconCache) insertLocked(key string, res curatedIconResult) {
	if existing, ok := c.items[key]; ok {
		c.lru.Remove(existing)
		c.totalBytes -= existing.Value.(*cachedCuratedIcon).res.size
		delete(c.items, key)
	}
	el := c.lru.PushFront(&cachedCuratedIcon{key: key, res: res})
	c.items[key] = el
	c.totalBytes += res.size

	for len(c.items) > curatedIconCacheMaxEntries || c.totalBytes > curatedIconCacheMaxBytes {
		back := c.lru.Back()
		if back == nil {
			break
		}
		evicted := c.lru.Remove(back).(*cachedCuratedIcon)
		delete(c.items, evicted.key)
		c.totalBytes -= evicted.res.size
	}
}

func (v *PluginsTabView) curatedIconResolver() *curatedIconCache {
	if v != nil && v.curatedIcons != nil {
		return v.curatedIcons
	}
	return defaultCuratedIconCache
}

func curatedActionState(e pluginhost.CuratedRelease, installed []pluginhost.PluginStatus, cfg *config.Config) (actionTitle, statusPillText string, statusPillTone badgeTone, highImportance bool) {
	if e.IsWASM() {
		for _, st := range installed {
			if st.UUID == e.UUID && st.Runtime == pluginv1.RuntimeKind_RUNTIME_KIND_WASM {
				if st.Version != e.Version {
					return "Update", "Update Available", badgeSky, true
				}
				return "Reinstall", "Installed", badgeEmerald, false
			}
		}
		return "Install", "", badgeSlate, true
	}

	if cfg != nil {
		if pin := cfg.Plugins.TrustedNative[e.UUID]; pin.PackageSHA256 != "" {
			for _, st := range installed {
				if st.UUID == e.UUID && st.Version != e.Version {
					return "Update", "Update Available", badgeSky, true
				}
			}
			return "Reinstall", "Installed", badgeEmerald, false
		}
	}
	return "Install", "", badgeSlate, true
}

func buildCuratedIconTile(e pluginhost.CuratedRelease, cache *curatedIconCache, bus *UIBus, closed *atomic.Bool) fyne.CanvasObject {
	bg := canvas.NewRectangle(colorObsidianSlate)
	bg.CornerRadius = 8
	bg.StrokeColor = colorSlateBorder
	bg.StrokeWidth = 1
	bg.SetMinSize(fyne.NewSize(48, 48))

	fallbackRes := curatedFallbackNativeIcon
	if e.IsWASM() {
		fallbackRes = curatedFallbackWASMIcon
	}
	img := canvas.NewImageFromResource(fallbackRes)
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(fyne.NewSize(34, 34))

	if iconURL := strings.TrimSpace(e.IconURL); iconURL != "" && cache != nil {
		cache.Fetch(iconURL, func(res curatedIconResult, err error) {
			if err != nil || closed.Load() || bus == nil {
				return
			}
			bus.Post(func() {
				if closed.Load() {
					return
				}
				if res.resource != nil {
					img.Image = nil
					img.Resource = res.resource
					img.Refresh()
				} else if res.img != nil {
					img.Resource = nil
					img.Image = res.img
					img.Refresh()
				}
			})
		})
	}

	return container.NewCenter(container.NewStack(bg, container.NewCenter(container.NewGridWrap(fyne.NewSize(34, 34), img))))
}

func (v *PluginsTabView) browseCurated() {
	v.browseCuratedWithFetcher(pluginhost.CuratedCatalog)
}

type curatedInstallRecoverEvent struct {
	dialogID uint64
}

func (curatedInstallRecoverEvent) uiEvent() {}

func (e curatedInstallRecoverEvent) CoalesceKey() string {
	return fmt.Sprintf("curated.install_recover.%d", e.dialogID)
}

var curatedDialogSeq atomic.Uint64

func (v *PluginsTabView) browseCuratedWithFetcher(fetchCatalog func(context.Context) ([]pluginhost.CuratedRelease, error)) <-chan struct{} {
	if v.window == nil || v.session == nil || v.session.PluginManager() == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	mgr := v.session.PluginManager()
	iconCache := v.curatedIconResolver()

	dialogBus := v.ensureBus()
	dialogTasks := NewTaskRunner(context.Background(), dialogBus)
	dialogID := curatedDialogSeq.Add(1)

	var dialogClosed atomic.Bool
	var loading atomic.Bool

	statusPillBox := container.NewHBox()
	stateBox := container.NewVBox(NewRowCard(container.NewCenter(widget.NewLabel("Loading catalog…"))))

	var (
		catalogEntries   []pluginhost.CuratedRelease
		catalogInstalled []pluginhost.PluginStatus
		catalogCfg       *config.Config
		installingUUIDs  = make(map[string]bool)
		dropMu           sync.Mutex
		droppedUUIDs     = make(map[string]struct{})
		activeDoneClose  func()
		catalogList      *VirtualList
	)

	var pane dialog.Dialog
	var refreshBtn *widget.Button
	var loadCatalog func() <-chan struct{}

	// Recover installingUUIDs on the UI thread if an install or manual-check completion
	// is evicted under shared-bus discrete overflow (coalescing event is immune to eviction).
	unsubRecover := Subscribe(dialogBus, func(ev curatedInstallRecoverEvent) {
		if ev.dialogID != dialogID || dialogClosed.Load() {
			return
		}
		dropMu.Lock()
		recovered := make([]string, 0, len(droppedUUIDs))
		for uuid := range droppedUUIDs {
			recovered = append(recovered, uuid)
		}
		clear(droppedUUIDs)
		dropMu.Unlock()
		if len(recovered) == 0 {
			return
		}
		for _, uuid := range recovered {
			delete(installingUUIDs, uuid)
		}
		catalogInstalled = mgr.Plugins()
		catalogCfg = v.currentConfig()
		if !v.closed.Load() {
			v.Refresh()
		}
		if catalogList != nil {
			catalogList.RefreshData()
		}
	})
	queueDropRecovery := func(uuid string) {
		if dialogClosed.Load() {
			return
		}
		dropMu.Lock()
		droppedUUIDs[uuid] = struct{}{}
		dropMu.Unlock()
		dialogBus.Emit(curatedInstallRecoverEvent{dialogID: dialogID})
	}

	buildCard := func(e pluginhost.CuratedRelease, installed []pluginhost.PluginStatus, cfg *config.Config) fyne.CanvasObject {
		actionTitle, statusPillText, statusPillTone, highImportance := curatedActionState(e, installed, cfg)

		actionIcon := theme.DownloadIcon()
		if actionTitle != "Install" {
			actionIcon = theme.ViewRefreshIcon()
		}
		isInstalling := installingUUIDs[e.UUID]
		btnLabel := actionTitle
		if isInstalling {
			btnLabel = "Installing…"
		}
		button := widget.NewButtonWithIcon(btnLabel, actionIcon, nil)
		if highImportance {
			button.Importance = widget.HighImportance
		} else {
			button.Importance = widget.MediumImportance
		}
		if isInstalling {
			button.Disable()
		}

		install := func(manual string) {
			installingUUIDs[e.UUID] = true
			if catalogList != nil {
				catalogList.RefreshData()
			}
			dialogTasks.Run(func(parentCtx context.Context) UIEvent {
				ctx, cancel := context.WithTimeout(parentCtx, 5*time.Minute)
				defer cancel()
				err := mgr.InstallCurated(ctx, e, manual)
				return uiPostEvent{
					fn: func() {
						delete(installingUUIDs, e.UUID)
						if dialogClosed.Load() {
							return
						}
						if err != nil {
							if catalogList != nil {
								catalogList.RefreshData()
							}
							dialog.ShowError(err, v.window)
							return
						}
						catalogInstalled = mgr.Plugins()
						catalogCfg = v.currentConfig()
						if !v.closed.Load() {
							v.Refresh()
							v.reportStatus(e.Name + " " + e.Version + " installed")
						}
						if len(installingUUIDs) > 0 {
							// Keep the dialog open while sibling installs remain in flight so
							// pane.Hide()'s SetOnClosed callback does not cancel unrelated installs.
							if catalogList != nil {
								catalogList.RefreshData()
							}
							return
						}
						pane.Hide()
					},
					onDrop: func() { queueDropRecovery(e.UUID) },
				}
			})
		}

		button.OnTapped = func() {
			if installingUUIDs[e.UUID] {
				return
			}
			installingUUIDs[e.UUID] = true
			if catalogList != nil {
				catalogList.RefreshData()
			}
			dialogTasks.Run(func(context.Context) UIEvent {
				manual, err := mgr.ManualCuratedInstall(e.UUID)
				return uiPostEvent{
					fn: func() {
						if dialogClosed.Load() {
							delete(installingUUIDs, e.UUID)
							return
						}
						if err != nil {
							delete(installingUUIDs, e.UUID)
							if catalogList != nil {
								catalogList.RefreshData()
							}
							dialog.ShowError(err, v.window)
							return
						}
						if manual == "" {
							install("")
							return
						}
						itemKind := "folder"
						if e.IsWASM() {
							itemKind = "file"
						}
						message := fmt.Sprintf("Replace the installation at\n%s\nwith %s %s?\n\nTownCrier will verify the download, stop plugins, and reload them after installation. Your original %s will be kept under\n%s.", manual, e.Name, e.Version, itemKind, filepath.Join(mgr.BaseDir(), "manual-backups"))
						confirm := dialog.NewConfirm("Stop and reinstall", message, func(ok bool) {
							if ok {
								install(manual)
							} else {
								delete(installingUUIDs, e.UUID)
								if catalogList != nil {
									catalogList.RefreshData()
								}
							}
						}, v.window)
						confirm.SetConfirmText("Stop and reinstall")
						confirm.Show()
					},
					onDrop: func() { queueDropRecovery(e.UUID) },
				}
			})
		}

		titleRow := container.NewHBox(
			widget.NewLabelWithStyle(e.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			container.NewThemeOverride(widget.NewLabel("v"+e.Version), sharedSubtleTextTheme),
		)
		if author := strings.TrimSpace(e.Author); author != "" {
			titleRow.Add(container.NewThemeOverride(widget.NewLabel("by "+author), sharedMutedTextTheme))
		}

		runtimeLabel := "Native • Unsandboxed"
		runtimeTone := badgeAmber
		if e.IsWASM() {
			runtimeLabel = "WASM • Sandboxed"
			runtimeTone = badgeSky
		}
		badgesRow := container.NewHBox(NewBadgePill(runtimeLabel, runtimeTone))
		if statusPillText != "" {
			badgesRow.Add(NewBadgePill(statusPillText, statusPillTone))
		}

		infoCol := container.NewVBox(titleRow, badgesRow)
		if desc := strings.TrimSpace(e.Description); desc != "" {
			descLbl := widget.NewLabel(desc)
			descLbl.Wrapping = fyne.TextWrapWord
			infoCol.Add(descLbl)
		}

		var footerItems []fyne.CanvasObject
		if !e.IsWASM() {
			secLbl := widget.NewLabel("Runs unsandboxed with your user permissions.")
			secLbl.Wrapping = fyne.TextWrapWord
			footerItems = append(footerItems, container.NewThemeOverride(secLbl, sharedSubtleTextTheme))
		}
		if homeRaw := strings.TrimSpace(e.Homepage); homeRaw != "" {
			if parsed, parseErr := url.Parse(homeRaw); parseErr == nil && strings.EqualFold(parsed.Scheme, "https") && parsed.Host != "" && parsed.User == nil {
				footerItems = append(footerItems, widget.NewHyperlink("Project Page ↗", parsed))
			}
		}
		if len(footerItems) == 1 {
			infoCol.Add(footerItems[0])
		} else if len(footerItems) > 1 {
			infoCol.Add(container.NewBorder(nil, nil, nil, footerItems[1], footerItems[0]))
		}

		iconTile := buildCuratedIconTile(e, iconCache, dialogBus, &dialogClosed)
		rowContent := container.NewBorder(
			nil, nil,
			newPaddingBox(0, 0, 10, 0, iconTile),
			newPaddingBox(10, 0, 0, 0, container.NewCenter(button)),
			infoCol,
		)
		return NewRowCard(rowContent)
	}

	catalogList = NewVirtualList(
		func() int { return len(catalogEntries) },
		func() fyne.CanvasObject { return container.NewStack() },
		func(id int, obj fyne.CanvasObject) {
			slot, ok := obj.(*fyne.Container)
			if !ok || id < 0 || id >= len(catalogEntries) {
				return
			}
			slot.Objects = []fyne.CanvasObject{buildCard(catalogEntries[id], catalogInstalled, catalogCfg)}
			slot.Refresh()
		},
	)
	catalogList.FallbackViewportH = 480
	catalogList.Overscan = 2
	catalogList.ItemMetrics = func(_ int, _ float32) (float32, bool) {
		return 140, false
	}
	catalogList.Hide()

	stateScroll := newPanelVScroll(stateBox)

	subtitleLbl := widget.NewLabel("Signed, SHA-256 verified plugins from the TownCrier catalog")
	subtitleLbl.Wrapping = fyne.TextWrapWord
	headerLeft := container.NewVBox(
		container.NewThemeOverride(subtitleLbl, sharedMutedTextTheme),
		statusPillBox,
	)

	refreshBtn = widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		if loadCatalog != nil && !loading.Load() {
			loadCatalog()
		}
	})
	refreshBtn.Importance = widget.MediumImportance

	headerBar := container.NewBorder(nil, nil, nil, container.NewCenter(refreshBtn), headerLeft)
	root := container.NewBorder(
		newPaddingBox(0, 0, 0, 8, headerBar),
		nil, nil, nil,
		container.NewStack(catalogList, stateScroll),
	)

	pane = dialog.NewCustom("Browse Plugins", "Close", root, v.window)
	pane.SetOnClosed(func() {
		dialogClosed.Store(true)
		unsubRecover()
		dialogTasks.Close()
		if activeDoneClose != nil {
			activeDoneClose()
		}
		catalogList.DrainPool()
	})
	pane.Resize(fitBotDialogSize(v.window, 660, 480))
	pane.Show()

	loadCatalog = func() <-chan struct{} {
		done := make(chan struct{})
		var doneOnce sync.Once
		completeDone := func() {
			doneOnce.Do(func() {
				loading.Store(false)
				close(done)
			})
		}
		if dialogClosed.Load() || !loading.CompareAndSwap(false, true) {
			doneOnce.Do(func() { close(done) })
			return done
		}
		activeDoneClose = completeDone
		refreshBtn.Disable()
		refreshBtn.SetText("Refreshing…")

		dialogTasks.RunLatest("catalog_fetch", func(parentCtx context.Context) UIEvent {
			if dialogClosed.Load() {
				completeDone()
				return nil
			}
			ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
			entries, err := fetchCatalog(ctx)
			cancel()

			if err != nil {
				log.Printf("[BrowsePlugins] catalog load failed: %v", err)
			}

			finish := func() {
				defer completeDone()
				defer func() {
					if v.onCuratedLoaded != nil {
						v.onCuratedLoaded()
					}
				}()
				if dialogClosed.Load() {
					return
				}
				defer func() {
					refreshBtn.SetText("Refresh")
					refreshBtn.Enable()
					statusPillBox.Refresh()
					stateBox.Refresh()
					pane.Refresh()
				}()

				stateBox.RemoveAll()
				statusPillBox.Objects = nil
				if err != nil {
					catalogEntries = nil
					catalogList.RecycleAll()
					catalogList.Hide()
					stateScroll.Show()
					statusPillBox.Add(NewBadgePill("Catalog Error", badgeRose))
					stateBox.Add(NewCalloutBanner(err.Error(), badgeRose))
					return
				}

				catalogInstalled = mgr.Plugins()
				catalogCfg = v.currentConfig()

				filtered := make([]pluginhost.CuratedRelease, 0, len(entries))
				for _, e := range entries {
					if !e.IsWASM() && e.Platform != runtime.GOOS+"/"+runtime.GOARCH {
						continue
					}
					filtered = append(filtered, e)
				}
				catalogEntries = filtered

				statusPillBox.Add(NewBadgePill(fmt.Sprintf("%d Available", len(filtered)), badgeSky))

				if len(filtered) == 0 {
					catalogList.RecycleAll()
					catalogList.Hide()
					emptyLbl := widget.NewLabel("No curated releases are currently published for " + runtime.GOOS + "/" + runtime.GOARCH + ".")
					emptyLbl.Wrapping = fyne.TextWrapWord
					stateBox.Add(NewRowCard(emptyLbl))
					stateScroll.Show()
					return
				}

				stateScroll.Hide()
				catalogList.Show()
				catalogList.RefreshData()
			}
			if parentCtx.Err() != nil || dialogClosed.Load() {
				completeDone()
				return nil
			}
			return uiPostEvent{fn: finish, onDrop: completeDone}
		})
		return done
	}

	return loadCatalog()
}
