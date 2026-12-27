package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/ws"
)

// buildListenHostOptions builds dropdown labels, label->host mappings, and the selected label
// for a server bind-host pulldown (Localhost, detected LAN interfaces, All interfaces, Custom...).
func buildListenHostOptions(curHost string, ifaces []ws.NetworkInterface, revealIP bool) (options []string, optMap map[string]string, selectedLabel string) {
	optMap = make(map[string]string, len(ifaces)+3)
	options = make([]string, 0, len(ifaces)+3)
	used := make(map[string]int)

	localLabel := "Localhost only (127.0.0.1)"
	options = append(options, localLabel)
	optMap[localLabel] = "127.0.0.1"

	if ws.IsLoopbackHost(curHost) && (curHost == "127.0.0.1" || strings.EqualFold(curHost, "localhost")) {
		selectedLabel = localLabel
	}

	for _, iface := range ifaces {
		opt := ws.OverlayHostOption{Host: iface.IP, Label: iface.Name, IsPrimary: iface.IsPrimary}
		lbl := formatUniqueOptionLabel(opt, revealIP, used)
		options = append(options, lbl)
		optMap[lbl] = iface.IP
		if strings.EqualFold(curHost, iface.IP) {
			selectedLabel = lbl
		}
	}

	allLabel := "All interfaces (0.0.0.0)"
	options = append(options, allLabel)
	optMap[allLabel] = "0.0.0.0"
	if ws.IsWildcardHost(curHost) && (curHost == "0.0.0.0" || curHost == "*") {
		selectedLabel = allLabel
	}

	customLabel := "Custom..."
	options = append(options, customLabel)
	optMap[customLabel] = "__custom__"
	if selectedLabel == "" {
		selectedLabel = customLabel
	}

	return options, optMap, selectedLabel
}

// ListenHostControlConfig configures a reusable server bind-host pulldown with interface refresh,
// LAN IP masking toggle, and collapsible custom host entry.
type ListenHostControlConfig struct {
	Label               string
	CustomLabel         string
	LabelWidth          float32
	Placeholder         string
	InitialHost         string
	IsInitializing      func() bool
	IsRevealed          func() bool
	OnToggleReveal      func()
	ListInterfaces      func(refresh bool) []ws.NetworkInterface
	OnRefreshInterfaces func()
	OnStatus            func(msg string)
}

// ListenHostControl combines a bind-host select dropdown, interface refresh button, LAN IP reveal
// toggle button, and collapsible custom bind-host text entry.
type ListenHostControl struct {
	cfg ListenHostControlConfig

	Select     *widget.Select
	HostEntry  *ScrollPassEntry
	CustomRow  fyne.CanvasObject
	RefreshBtn *widget.Button
	RevealBtn  *widget.Button
	ListenRow  fyne.CanvasObject
	OptionMap  map[string]string

	suppressChange bool
	revealLANIPs   bool
	cachedIfaces   []ws.NetworkInterface
}

// NewListenHostControl constructs a reusable server bind-host control.
func NewListenHostControl(cfg ListenHostControlConfig) *ListenHostControl {
	if strings.TrimSpace(cfg.Label) == "" {
		cfg.Label = "Listen On:"
	}
	if strings.TrimSpace(cfg.CustomLabel) == "" {
		cfg.CustomLabel = "Custom Bind Host:"
	}

	ctrl := &ListenHostControl{
		cfg: cfg,
	}

	ctrl.HostEntry = NewScrollPassEntry()
	if cfg.Placeholder != "" {
		ctrl.HostEntry.SetPlaceHolder(cfg.Placeholder)
	}
	if initHost := ws.NormalizeHost(cfg.InitialHost); initHost != "" {
		ctrl.HostEntry.SetText(initHost)
	}

	ctrl.RevealBtn = widget.NewButtonWithIcon("Show LAN IPs", theme.VisibilityIcon(), func() {
		if ctrl.cfg.OnToggleReveal != nil {
			ctrl.cfg.OnToggleReveal()
			return
		}
		ctrl.revealLANIPs = !ctrl.revealLANIPs
		ctrl.SyncRevealButton()
		ctrl.RefreshOptionsPreservingSelection(ctrl.cfg.Placeholder)
	})
	ctrl.RevealBtn.Importance = widget.LowImportance

	ctrl.RefreshBtn = widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		ctrl.listInterfaces(true)
		if ctrl.cfg.OnRefreshInterfaces != nil {
			ctrl.cfg.OnRefreshInterfaces()
		} else {
			ctrl.RefreshOptionsPreservingSelection(ctrl.cfg.Placeholder)
		}
		if ctrl.cfg.OnStatus != nil {
			ctrl.cfg.OnStatus("Refreshed network interfaces.")
		}
	})

	ctrl.Select = widget.NewSelect(nil, func(selected string) {
		if ctrl.suppressChange || (ctrl.cfg.IsInitializing != nil && ctrl.cfg.IsInitializing()) {
			return
		}
		target, ok := ctrl.OptionMap[selected]
		if !ok {
			return
		}
		if target == "__custom__" {
			if ctrl.CustomRow != nil {
				ctrl.CustomRow.Show()
			}
			ctrl.SyncRevealButton()
			return
		}
		if ctrl.CustomRow != nil {
			ctrl.CustomRow.Hide()
		}
		if ctrl.HostEntry != nil {
			ctrl.HostEntry.SetText(target)
		}
		ctrl.SyncRevealButton()
	})

	innerRow := container.NewBorder(
		nil, nil, nil,
		container.NewHBox(ctrl.RefreshBtn, ctrl.RevealBtn),
		ctrl.Select,
	)
	if cfg.LabelWidth > 0 {
		ctrl.ListenRow = NewFormRow(cfg.LabelWidth, cfg.Label, innerRow)
		ctrl.CustomRow = NewFormRow(cfg.LabelWidth, cfg.CustomLabel, ctrl.HostEntry)
	} else {
		ctrl.ListenRow = container.NewBorder(nil, nil, widget.NewLabel(cfg.Label), nil, innerRow)
		ctrl.CustomRow = container.NewBorder(nil, nil, widget.NewLabel(cfg.CustomLabel), nil, ctrl.HostEntry)
	}
	ctrl.CustomRow.Hide()

	return ctrl
}

func (c *ListenHostControl) isRevealed() bool {
	if c.cfg.IsRevealed != nil {
		return c.cfg.IsRevealed()
	}
	return c.revealLANIPs
}

func (c *ListenHostControl) listInterfaces(refresh bool) []ws.NetworkInterface {
	if c.cfg.ListInterfaces != nil {
		return c.cfg.ListInterfaces(refresh)
	}
	if !refresh && c.cachedIfaces != nil {
		return c.cachedIfaces
	}
	ifaces := ws.ListLANInterfaces()
	ws.SortNetworkInterfaces(ifaces)
	c.cachedIfaces = ifaces
	return ifaces
}

// SyncRevealButton updates the Show/Hide LAN IPs button and masks raw custom non-loopback hosts.
func (c *ListenHostControl) SyncRevealButton() {
	revealed := c.isRevealed()
	label := "Show LAN IPs"
	icon := theme.VisibilityIcon()
	if revealed {
		label = "Hide LAN IPs"
		icon = theme.VisibilityOffIcon()
	}
	if c.RevealBtn != nil {
		c.RevealBtn.SetText(label)
		c.RevealBtn.SetIcon(icon)
	}
	if c.HostEntry != nil {
		txt := strings.TrimSpace(c.HostEntry.Text)
		c.HostEntry.Password = !revealed && txt != "" && !ws.IsLoopbackHost(txt) && !ws.IsWildcardHost(txt)
		c.HostEntry.Refresh()
	}
}

func (c *ListenHostControl) applyOptions(options []string, optMap map[string]string, selectedLabel string) {
	c.OptionMap = optMap
	prevSuppress := c.suppressChange
	c.suppressChange = true
	c.Select.Options = options
	c.Select.SetSelected(selectedLabel)
	c.suppressChange = prevSuppress
	c.Select.Refresh()
	if c.CustomRow != nil {
		if selectedLabel == "Custom..." {
			c.CustomRow.Show()
		} else {
			c.CustomRow.Hide()
		}
	}
}

// RefreshOptions rebuilds dropdown options for curHost and toggles CustomRow visibility.
func (c *ListenHostControl) RefreshOptions(curHost string) {
	if c.Select == nil {
		return
	}
	normHost := ws.NormalizeHost(curHost)
	if normHost == "" {
		normHost = ws.NormalizeHost(c.cfg.Placeholder)
	}
	options, optMap, selectedLabel := buildListenHostOptions(normHost, c.listInterfaces(false), c.isRevealed())
	c.applyOptions(options, optMap, selectedLabel)
}

// IsCustomSelected reports whether the dropdown currently has "Custom..." selected.
func (c *ListenHostControl) IsCustomSelected() bool {
	if c.Select == nil {
		return false
	}
	return c.OptionMap[c.Select.Selected] == "__custom__"
}

// RefreshOptionsPreservingSelection rebuilds dropdown options while keeping "Custom..." selected
// if the user is currently editing a custom bind host.
func (c *ListenHostControl) RefreshOptionsPreservingSelection(fallback string) {
	if c.Select == nil {
		return
	}
	if !c.IsCustomSelected() {
		c.RefreshOptions(c.SelectedHost(fallback))
		return
	}
	options, optMap, _ := buildListenHostOptions(ws.NormalizeHost(fallback), c.listInterfaces(false), c.isRevealed())
	c.applyOptions(options, optMap, "Custom...")
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiLowerString(s string) string {
	for i := range len(s) {
		if s[i] >= 'A' && s[i] <= 'Z' {
			buf := []byte(s)
			for j := i; j < len(buf); j++ {
				buf[j] = asciiLower(buf[j])
			}
			return string(buf)
		}
	}
	return s
}

func isIPChar(b byte, ipv6 bool) bool {
	return (b >= '0' && b <= '9') ||
		(b >= 'a' && b <= 'f') ||
		(b >= 'A' && b <= 'F') ||
		b == '.' ||
		(ipv6 && b == ':')
}

func replaceIPToken(text, rawLower, mask string) string {
	n := len(rawLower)
	if n == 0 || len(text) < n {
		return text
	}
	isIPv6 := strings.ContainsRune(rawLower, ':')
	var b strings.Builder
	pos := 0
	for i := 0; i <= len(text)-n; {
		if asciiLower(text[i]) != rawLower[0] {
			i++
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			if asciiLower(text[i+j]) != rawLower[j] {
				match = false
				break
			}
		}
		if !match {
			i++
			continue
		}
		end := i + n
		leftOK := i == 0 || !isIPChar(text[i-1], isIPv6)
		rightOK := end == len(text) || !isIPChar(text[end], isIPv6)
		if leftOK && rightOK {
			if pos == 0 {
				b.Grow(len(text))
			}
			b.WriteString(text[pos:i])
			b.WriteString(mask)
			pos = end
			i = end
			continue
		}
		i++
	}
	if pos == 0 {
		return text
	}
	b.WriteString(text[pos:])
	return b.String()
}

// maskLANIPsInText redacts non-loopback, non-wildcard LAN IP literals in error/status text.
func maskLANIPsInText(text, customHost string, ifaces []ws.NetworkInterface) string {
	if text == "" {
		return text
	}
	type replacement struct {
		rawLower string
		mask     string
	}
	seen := make(map[string]struct{}, len(ifaces)+1)
	pairs := make([]replacement, 0, len(ifaces)+1)

	for _, iface := range ifaces {
		ip := ws.NormalizeHost(iface.IP)
		if ip == "" || ws.IsLoopbackHost(ip) || ws.IsWildcardHost(ip) {
			continue
		}
		key := asciiLowerString(ip)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		mask := ws.FormatOptionLabel(ws.OverlayHostOption{Host: ip, Label: iface.Name}, false)
		if strings.TrimSpace(mask) == "" {
			mask = "LAN interface"
		}
		pairs = append(pairs, replacement{rawLower: key, mask: mask})
	}

	if ch := ws.NormalizeHost(customHost); ch != "" && !ws.IsLoopbackHost(ch) && !ws.IsWildcardHost(ch) {
		key := asciiLowerString(ch)
		if _, exists := seen[key]; !exists {
			pairs = append(pairs, replacement{rawLower: key, mask: "LAN interface"})
		}
	}

	if len(pairs) == 0 {
		return text
	}
	slices.SortFunc(pairs, func(a, b replacement) int {
		return cmp.Compare(len(b.rawLower), len(a.rawLower))
	})

	out := text
	for _, p := range pairs {
		out = replaceIPToken(out, p.rawLower, p.mask)
	}
	return out
}

// SelectedHost returns the currently selected host or custom bind host, falling back to fallback.
func (c *ListenHostControl) SelectedHost(fallback string) string {
	if c.Select != nil {
		if selHost, ok := c.OptionMap[c.Select.Selected]; ok && selHost != "__custom__" {
			return selHost
		}
	}
	if c.HostEntry != nil {
		if h := ws.NormalizeHost(c.HostEntry.Text); h != "" {
			return h
		}
	}
	return fallback
}

// AuthSecretControlConfig configures a reusable server auth secret row with Generate and Copy actions.
type AuthSecretControlConfig struct {
	Window               fyne.Window
	Label                string
	SecretName           string
	LabelWidth           float32
	Entry                fyne.CanvasObject
	GetText              func() string
	SetText              func(string)
	CurrentSecret        func() string
	SaveSecret           func(string) error
	RotateConfirmTitle   string
	RotateConfirmMessage string
	OnSaved              func(newSecret string)
	OnStatus             func(msg string)
}

// AuthSecretControl pairs a secret entry field with Generate (with rotation confirm) and Copy buttons.
type AuthSecretControl struct {
	GenerateBtn *widget.Button
	CopyBtn     *widget.Button
	Row         fyne.CanvasObject
}

// NewAuthSecretControl constructs a reusable secret input row with Generate and Copy buttons.
func NewAuthSecretControl(cfg AuthSecretControlConfig) *AuthSecretControl {
	secretName := strings.TrimSpace(cfg.SecretName)
	if secretName == "" {
		secretName = "Auth Token"
	}
	label := strings.TrimSpace(cfg.Label)
	if label == "" {
		label = secretName + ":"
	}
	rotateTitle := strings.TrimSpace(cfg.RotateConfirmTitle)
	if rotateTitle == "" {
		rotateTitle = "Rotate " + secretName + "?"
	}
	rotateMsg := strings.TrimSpace(cfg.RotateConfirmMessage)
	if rotateMsg == "" {
		rotateMsg = fmt.Sprintf("Generate a new %s?\n\nExisting clients using the old value will need to be updated.", secretName)
	}

	ctrl := &AuthSecretControl{}

	ctrl.GenerateBtn = widget.NewButtonWithIcon("Generate", theme.ViewRefreshIcon(), func() {
		applyGenerated := func() {
			tok, genErr := ws.GenerateAuthToken()
			if genErr != nil {
				if cfg.OnStatus != nil {
					cfg.OnStatus(fmt.Sprintf("Warning: Failed to generate %s: %v", secretName, genErr))
				}
				return
			}
			if cfg.SaveSecret != nil {
				if saveErr := cfg.SaveSecret(tok); saveErr != nil {
					if cfg.OnStatus != nil {
						cfg.OnStatus(fmt.Sprintf("Warning: Failed to save %s to OS Keyring: %v", secretName, saveErr))
					}
					return
				}
			}
			if cfg.SetText != nil {
				cfg.SetText(tok)
			}
			if appObj := fyne.CurrentApp(); appObj != nil && appObj.Clipboard() != nil {
				appObj.Clipboard().SetContent(tok)
			}
			if cfg.OnSaved != nil {
				cfg.OnSaved(tok)
			}
			if cfg.OnStatus != nil {
				cfg.OnStatus(fmt.Sprintf("Generated new %s (saved in OS Keyring) and copied to clipboard.", secretName))
			}
		}

		existing := ""
		if cfg.CurrentSecret != nil {
			existing = cfg.CurrentSecret()
		}
		if existing != "" && cfg.Window != nil {
			dialog.ShowConfirm(
				rotateTitle,
				rotateMsg,
				func(confirmed bool) {
					if confirmed {
						applyGenerated()
					}
				},
				cfg.Window,
			)
			return
		}
		applyGenerated()
	})
	ctrl.GenerateBtn.Importance = widget.MediumImportance

	ctrl.CopyBtn = widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		tok := ""
		if cfg.GetText != nil {
			tok = cfg.GetText()
		}
		if tok == "" && cfg.CurrentSecret != nil {
			tok = cfg.CurrentSecret()
		}
		if tok == "" {
			if cfg.OnStatus != nil {
				cfg.OnStatus(fmt.Sprintf("Warning: No %s is set yet — click Generate to create one.", secretName))
			}
			return
		}
		if appObj := fyne.CurrentApp(); appObj != nil && appObj.Clipboard() != nil {
			appObj.Clipboard().SetContent(tok)
		}
		if cfg.OnStatus != nil {
			cfg.OnStatus(fmt.Sprintf("Copied %s to clipboard.", secretName))
		}
	})
	ctrl.CopyBtn.Importance = widget.MediumImportance

	inner := container.NewBorder(nil, nil, nil, container.NewHBox(ctrl.GenerateBtn, ctrl.CopyBtn), cfg.Entry)
	if cfg.LabelWidth > 0 {
		ctrl.Row = NewFormRow(cfg.LabelWidth, label, inner)
	} else {
		ctrl.Row = container.NewBorder(nil, nil, widget.NewLabel(label), nil, inner)
	}
	return ctrl
}
