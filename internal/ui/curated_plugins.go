package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func (v *PluginsTabView) browseCurated() {
	if v.window == nil || v.session == nil || v.session.PluginManager() == nil {
		return
	}
	mgr := v.session.PluginManager()
	body := container.NewVBox(widget.NewLabel("Loading catalog…"))
	pane := dialog.NewCustom("Browse Plugins", "Close", body, v.window)
	pane.Show()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		entries, offline, err := pluginhost.CuratedCatalog(ctx)
		fyne.Do(func() {
			body.RemoveAll()
			if err != nil {
				body.Add(widget.NewLabel(err.Error()))
				return
			}
			if offline {
				body.Add(widget.NewLabel("Using the bundled catalog."))
			}
			count := 0
			for _, e := range entries {
				if !e.IsWASM() && e.Platform != runtime.GOOS+"/"+runtime.GOARCH {
					continue
				}
				count++
				title := "Install"
				if e.IsWASM() {
					for _, st := range mgr.Plugins() {
						if st.UUID == e.UUID && st.Runtime == pluginv1.RuntimeKind_RUNTIME_KIND_WASM {
							if st.Version != e.Version {
								title = "Update"
							} else {
								title = "Reinstall verified release"
							}
							break
						}
					}
				} else if pin := v.currentConfig().Plugins.TrustedNative[e.UUID]; pin.PackageSHA256 != "" {
					title = "Reinstall verified release"
					for _, st := range mgr.Plugins() {
						if st.UUID == e.UUID && st.Version != e.Version {
							title = "Update"
						}
					}
				}
				button := widget.NewButton(title, nil)
				install := func(manual string) {
					button.Disable()
					button.SetText("Installing…")
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
						defer cancel()
						err := mgr.InstallCurated(ctx, e, manual)
						fyne.Do(func() {
							if err != nil {
								button.SetText(title)
								button.Enable()
								dialog.ShowError(err, v.window)
								return
							}
							pane.Hide()
							v.Refresh()
							v.reportStatus(e.Name + " " + e.Version + " installed")
						})
					}()
				}
				button.OnTapped = func() {
					button.Disable()
					go func() {
						manual, err := mgr.ManualCuratedInstall(e.UUID)
						fyne.Do(func() {
							if err != nil {
								button.Enable()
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
									button.Enable()
								}
							}, v.window)
							confirm.SetConfirmText("Stop and reinstall")
							confirm.Show()
						})
					}()
				}
				body.Add(container.NewHBox(widget.NewLabel(e.Name+" "+e.Version), button))
				if e.IsWASM() {
					body.Add(widget.NewLabel("Sandboxed WASM plugin (cross-platform)"))
				} else {
					body.Add(widget.NewLabel("Native plugin. Runs with your Windows permissions"))
				}
			}
			if count == 0 {
				body.Add(widget.NewLabel("No curated releases for this platform."))
			}
		})
	}()
}
