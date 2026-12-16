package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const (
	peerDiscoveryInterval = 30 * time.Second
	peerEnsurePollDelay   = 250 * time.Millisecond
)

type ttsPeerEntry struct {
	url    string
	name   string
	static bool
	client *remote.Client
}

// CompositeTTSBackend implements remote.TTSBackend and remote.DynamicTTSAllowlist by
// serving configured local TTS families on this worker and transparently routing any
// remaining peer-supported TTS families (synthesis, streaming, model ensure, blends,
// and updates) to connected peer workers over HTTP.
type CompositeTTSBackend struct {
	local           remote.TTSBackend
	ownLocal        bool
	localAllowed    []string
	localAllowedSet map[string]bool
	peerToken       string
	selfPort        int
	selfIPs         map[string]bool
	logf            LogFunc

	mu             sync.RWMutex
	peers          map[string]*ttsPeerEntry
	blends         []config.CustomVoiceBlend
	closed         bool
	cancelDiscover context.CancelFunc
	wg             sync.WaitGroup
}

var (
	_ remote.TTSBackend          = (*CompositeTTSBackend)(nil)
	_ remote.DynamicTTSAllowlist = (*CompositeTTSBackend)(nil)
)

// NewCompositeTTSBackend wraps local with HTTP routing to static peerURLs and/or
// LAN-discovered peer-only workers.
func NewCompositeTTSBackend(
	local remote.TTSBackend,
	localAllowed []string,
	peerURLs []string,
	peerToken string,
	discoverPeers bool,
	discoveryPort int,
	selfPort int,
	logf LogFunc,
) *CompositeTTSBackend {
	if logf == nil {
		logf = defaultLogf
	}
	normLocal, localSet := normalizeCompositeFamilies(localAllowed)
	c := &CompositeTTSBackend{
		local:           local,
		ownLocal:        true,
		localAllowed:    normLocal,
		localAllowedSet: localSet,
		peerToken:       strings.TrimSpace(peerToken),
		selfPort:        selfPort,
		selfIPs:         collectLocalIPv4s(),
		logf:            logf,
		peers:           make(map[string]*ttsPeerEntry),
	}

	for _, rawURL := range peerURLs {
		normURL, err := remote.NormalizeEndpoint(rawURL)
		if err != nil || normURL == "" {
			continue
		}
		if c.isSelfURL(normURL) {
			continue
		}
		if _, exists := c.peers[normURL]; exists {
			continue
		}
		cli, cErr := remote.NewClient(normURL, c.peerToken)
		if cErr != nil {
			c.logf("[Worker-TTS-Peer] Failed to initialize static peer %s: %v", normURL, cErr)
			continue
		}
		c.peers[normURL] = &ttsPeerEntry{
			url:    normURL,
			name:   hostFromEndpoint(normURL),
			static: true,
			client: cli,
		}
		c.logf("[Worker-TTS-Peer] Registered static TTS peer: %s", normURL)
	}

	if discoverPeers && discoveryPort > 0 {
		ctx, cancel := context.WithCancel(context.Background())
		c.cancelDiscover = cancel
		c.wg.Go(func() {
			c.peerDiscoveryLoop(ctx, discoveryPort)
		})
	}

	return c
}

func normalizeCompositeFamily(fam string) string {
	norm := strings.ToLower(strings.TrimSpace(fam))
	if norm == tts.ModelKokoroIntl {
		return tts.ModelKokoro
	}
	return norm
}

func normalizeCompositeFamilies(raw []string) ([]string, map[string]bool) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	set := make(map[string]bool, len(raw))
	for _, entry := range raw {
		norm := normalizeCompositeFamily(entry)
		if norm == "" || set[norm] {
			continue
		}
		set[norm] = true
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, set
}

func collectLocalIPv4s() map[string]bool {
	ips := map[string]bool{
		"127.0.0.1": true,
		"::1":       true,
		"localhost": true,
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		addrs, aErr := iface.Addrs()
		if aErr != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if v4 := ipNet.IP.To4(); v4 != nil {
					ips[v4.String()] = true
				}
			}
		}
	}
	return ips
}

func hostFromEndpoint(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	if h := strings.TrimSpace(u.Hostname()); h != "" {
		return h
	}
	return endpoint
}

func (c *CompositeTTSBackend) isSelfURL(endpoint string) bool {
	if c.selfPort <= 0 {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	portStr := u.Port()
	if portStr == "" {
		return false
	}
	if portStr != strconv.Itoa(c.selfPort) {
		return false
	}
	return c.selfIPs[host]
}

func (c *CompositeTTSBackend) peerDiscoveryLoop(ctx context.Context, discoveryPort int) {
	c.discoverPeersOnce(ctx, discoveryPort)
	ticker := time.NewTicker(peerDiscoveryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.discoverPeersOnce(ctx, discoveryPort)
		}
	}
}

func (c *CompositeTTSBackend) discoverPeersOnce(ctx context.Context, discoveryPort int) {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	beacons, err := remote.DiscoverPeerServers(probeCtx, discoveryPort, 1200*time.Millisecond)
	cancel()
	if err != nil || len(beacons) == 0 {
		return
	}

	var added []*ttsPeerEntry
	for _, b := range beacons {
		if !b.Capabilities.TTS {
			continue
		}
		if b.Role != "" && !strings.EqualFold(b.Role, "peer") {
			continue
		}
		normURL, normErr := remote.NormalizeEndpoint(b.URL)
		if normErr != nil || normURL == "" || c.isSelfURL(normURL) {
			continue
		}

		c.mu.RLock()
		_, exists := c.peers[normURL]
		closed := c.closed
		c.mu.RUnlock()
		if closed || exists {
			continue
		}

		cli, cErr := remote.NewClient(normURL, c.peerToken)
		if cErr != nil {
			continue
		}
		entry := &ttsPeerEntry{
			url:    normURL,
			name:   firstNonEmptyString(b.Name, hostFromEndpoint(normURL)),
			static: false,
			client: cli,
		}

		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			_ = cli.Close()
			return
		}
		if _, dup := c.peers[normURL]; dup {
			c.mu.Unlock()
			_ = cli.Close()
			continue
		}
		c.peers[normURL] = entry
		blendsCopy := slices.Clone(c.blends)
		c.mu.Unlock()

		c.logf("[Worker-TTS-Peer] Discovered peer-only TTS worker %q at %s (models=%v)", entry.name, normURL, b.AllowedTTSModels)
		added = append(added, entry)

		if len(blendsCopy) > 0 {
			c.syncBlendsToPeer(entry, blendsCopy)
		}
	}
	_ = added
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (c *CompositeTTSBackend) sortedPeers() []*ttsPeerEntry {
	c.mu.RLock()
	out := make([]*ttsPeerEntry, 0, len(c.peers))
	for _, p := range c.peers {
		out = append(out, p)
	}
	c.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].static != out[j].static {
			return out[i].static
		}
		return out[i].url < out[j].url
	})
	return out
}

func (c *CompositeTTSBackend) isLocalFamily(fam string) bool {
	if len(c.localAllowedSet) == 0 {
		return true
	}
	return c.localAllowedSet[normalizeCompositeFamily(fam)]
}

func peerAllowedFamilies(info remote.InfoResponse) []string {
	if !info.Capabilities.TTS {
		return nil
	}
	if len(info.AllowedTTSModels) > 0 {
		norm, _ := normalizeCompositeFamilies(info.AllowedTTSModels)
		return norm
	}
	var raw []string
	for _, m := range info.Models {
		if m.Kind == remote.ModelKindTTS && strings.TrimSpace(m.ID) != "" {
			raw = append(raw, m.ID)
		}
	}
	raw = append(raw, info.LoadedFamilies...)
	norm, _ := normalizeCompositeFamilies(raw)
	return norm
}

func peerSupportsFamily(info remote.InfoResponse, fam string) bool {
	norm := normalizeCompositeFamily(fam)
	if norm == "" || !info.Capabilities.TTS {
		return false
	}
	return slices.Contains(peerAllowedFamilies(info), norm)
}

func peerHasFamilyReady(info remote.InfoResponse, fam string) bool {
	norm := normalizeCompositeFamily(fam)
	if st, ok := info.Models[remote.ModelKey(remote.ModelKindTTS, norm)]; ok && st.Status == remote.ModelStatusReady {
		return true
	}
	for _, lf := range info.LoadedFamilies {
		if normalizeCompositeFamily(lf) == norm {
			return true
		}
	}
	return false
}

func (c *CompositeTTSBackend) selectPeerForFamily(fam string) *ttsPeerEntry {
	norm := normalizeCompositeFamily(fam)
	if norm == "" {
		return nil
	}
	peers := c.sortedPeers()
	var fallback *ttsPeerEntry
	for _, p := range peers {
		conn, info, _ := p.client.Status()
		if !conn || !peerSupportsFamily(info, norm) {
			continue
		}
		if peerHasFamilyReady(info, norm) {
			return p
		}
		if fallback == nil {
			fallback = p
		}
	}
	return fallback
}

// AllowedTTSModels returns the union of local allowed TTS families and connected peer TTS families.
func (c *CompositeTTSBackend) AllowedTTSModels() []string {
	if len(c.localAllowed) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(c.localAllowed)+4)
	out := make([]string, 0, len(c.localAllowed)+4)
	for _, fam := range c.localAllowed {
		if !seen[fam] {
			seen[fam] = true
			out = append(out, fam)
		}
	}
	for _, p := range c.sortedPeers() {
		conn, info, _ := p.client.Status()
		if !conn {
			continue
		}
		for _, fam := range peerAllowedFamilies(info) {
			if !seen[fam] {
				seen[fam] = true
				out = append(out, fam)
			}
		}
	}
	return out
}

func (c *CompositeTTSBackend) lookupBlend(voiceID string) *config.CustomVoiceBlend {
	clean := strings.TrimSpace(voiceID)
	if clean == "" {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for i := range c.blends {
		b := c.blends[i]
		if strings.EqualFold(strings.TrimSpace(b.ID), clean) || strings.EqualFold(remote.BlendContentID(b), clean) {
			cp := b
			return &cp
		}
	}
	return nil
}

// Synthesize routes speech synthesis locally or to the connected peer serving the voice family.
func (c *CompositeTTSBackend) Synthesize(text, voiceID string, speed float32) ([]float32, int, error) {
	fam := remote.InferTTSFamilyFromVoice(voiceID)
	if c.isLocalFamily(fam) {
		if c.local == nil {
			return nil, 0, tts.ErrModelNotFound
		}
		return c.local.Synthesize(text, voiceID, speed)
	}

	peer := c.selectPeerForFamily(fam)
	if peer == nil {
		return nil, 0, fmt.Errorf("no connected peer TTS worker supports family %q", fam)
	}
	payload := remote.SynthesizeRequest{
		Text:    text,
		VoiceID: voiceID,
		Speed:   speed,
		Stream:  false,
		Blend:   c.lookupBlend(voiceID),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	resp, err := peer.client.DoStreamRequest(ctx, http.MethodPost, "/v1/tts/synthesize", bytes.NewReader(raw), "application/json", nil)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if err := handlePeerSynthError(peer.client, resp); err != nil {
		return nil, 0, err
	}
	samples, sampleRate, err := remote.ReadPCMFrame(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("read peer %s PCM frame: %w", peer.name, err)
	}
	return samples, sampleRate, nil
}

// SynthesizeStream streams synthesized PCM chunks locally or from a peer worker.
func (c *CompositeTTSBackend) SynthesizeStream(text, voiceID string, speed float32, onChunk func([]float32, int) bool) error {
	fam := remote.InferTTSFamilyFromVoice(voiceID)
	if c.isLocalFamily(fam) {
		if c.local == nil {
			return tts.ErrModelNotFound
		}
		return c.local.SynthesizeStream(text, voiceID, speed, onChunk)
	}

	peer := c.selectPeerForFamily(fam)
	if peer == nil {
		return fmt.Errorf("no connected peer TTS worker supports family %q", fam)
	}
	payload := remote.SynthesizeRequest{
		Text:    text,
		VoiceID: voiceID,
		Speed:   speed,
		Stream:  true,
		Blend:   c.lookupBlend(voiceID),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	resp, err := peer.client.DoStreamRequest(ctx, http.MethodPost, "/v1/tts/synthesize", bytes.NewReader(raw), "application/json", nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if err := handlePeerSynthError(peer.client, resp); err != nil {
		return err
	}
	for {
		samples, sampleRate, readErr := remote.ReadPCMFrame(resp.Body)
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return fmt.Errorf("read peer %s stream frame: %w", peer.name, readErr)
		}
		if len(samples) == 0 {
			continue
		}
		if onChunk != nil && !onChunk(samples, sampleRate) {
			return nil
		}
	}
}

func handlePeerSynthError(cli *remote.Client, resp *http.Response) error {
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusServiceUnavailable {
		var info remote.InfoResponse
		if json.Unmarshal(body, &info) == nil && info.State != "" {
			cli.UpdateInfoFromResponse(info)
		}
		return remote.ErrModelNotReady
	}
	var errObj struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &errObj)
	msg := firstNonEmptyString(errObj.Error, strings.TrimSpace(string(body)), fmt.Sprintf("peer HTTP %d", resp.StatusCode))
	return errors.New(msg)
}

// EnsureModel ensures a TTS model family on the local backend or the peer worker owning it.
func (c *CompositeTTSBackend) EnsureModel(ctx context.Context, family string, onProgress remote.ProgressCallback) (remote.ModelState, error) {
	fam := normalizeCompositeFamily(family)
	if c.isLocalFamily(fam) {
		if c.local == nil {
			return remote.ModelState{}, tts.ErrModelNotFound
		}
		return c.local.EnsureModel(ctx, fam, onProgress)
	}

	peer := c.selectPeerForFamily(fam)
	if peer == nil {
		return remote.ModelState{}, fmt.Errorf("no connected peer TTS worker supports family %q", fam)
	}

	c.mu.RLock()
	peerBlends := filterBlendsForFamilies(c.blends, []string{fam})
	c.mu.RUnlock()

	info, err := peer.client.EnsureModels(ctx, remote.EnsureModelsRequest{
		TTSModels:    []string{fam},
		CustomBlends: peerBlends,
	})
	if err != nil {
		return remote.ModelState{}, fmt.Errorf("peer %s ensure %s: %w", peer.name, fam, err)
	}
	if onProgress != nil {
		if st, ok := info.Models[remote.ModelKey(remote.ModelKindTTS, fam)]; ok {
			onProgress(st.ProgressPct, fmt.Sprintf("Peer %s: %s", peer.name, firstNonEmptyString(st.Status, "queued")))
		} else {
			onProgress(0, fmt.Sprintf("Peer %s: queued %s", peer.name, fam))
		}
	}

	// Poll peer readiness while relaying progress updates.
	ticker := time.NewTicker(peerEnsurePollDelay)
	defer ticker.Stop()
	lastPct := -1
	lastStatus := ""
	for {
		curInfo := peer.client.Info()
		if st, ok := curInfo.Models[remote.ModelKey(remote.ModelKindTTS, fam)]; ok {
			if st.Status == remote.ModelStatusReady {
				return annotatePeerModelState(st, peer.name), nil
			}
			if st.Status == remote.ModelStatusError {
				msg := firstNonEmptyString(st.Error, "peer model installation failed")
				return remote.ModelState{}, fmt.Errorf("peer %s %s failed: %s", peer.name, fam, msg)
			}
			if onProgress != nil && (st.ProgressPct != lastPct || st.Status != lastStatus) {
				lastPct = st.ProgressPct
				lastStatus = st.Status
				onProgress(st.ProgressPct, fmt.Sprintf("Peer %s: %s %s", peer.name, st.Status, firstNonEmptyString(st.DisplayName, fam)))
			}
		} else if curInfo.State == remote.StateReady && peerHasFamilyReady(curInfo, fam) {
			return annotatePeerModelState(remote.ModelState{
				Kind:        remote.ModelKindTTS,
				ID:          fam,
				DisplayName: displayNameForTTSFamily(fam),
				Status:      remote.ModelStatusReady,
				ProgressPct: 100,
				Loaded:      true,
			}, peer.name), nil
		}

		select {
		case <-ctx.Done():
			return remote.ModelState{}, ctx.Err()
		case <-ticker.C:
			probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			rErr := peer.client.RefreshInfo(probeCtx)
			cancel()
			if rErr != nil && (errors.Is(rErr, remote.ErrServerOffline) || errors.Is(rErr, remote.ErrUnauthorized)) {
				return remote.ModelState{}, fmt.Errorf("peer %s offline while ensuring %s: %w", peer.name, fam, rErr)
			}
		}
	}
}

func displayNameForTTSFamily(fam string) string {
	if spec, ok := tts.ModelSpecByID(fam); ok && spec.ShortName != "" {
		return spec.ShortName
	}
	return fam
}

func annotatePeerModelState(st remote.ModelState, peerName string) remote.ModelState {
	prov := strings.TrimSpace(st.Provider)
	suffix := fmt.Sprintf(" (peer: %s)", peerName)
	switch {
	case prov == "":
		st.Provider = "CPU" + suffix
	case !strings.Contains(prov, "peer:"):
		st.Provider = prov + suffix
	}
	if strings.TrimSpace(st.DisplayName) == "" {
		st.DisplayName = displayNameForTTSFamily(st.ID)
	}
	return st
}

// InspectModels merges locally inspected models with cached TTS model states from connected peers.
func (c *CompositeTTSBackend) InspectModels() []remote.ModelState {
	var out []remote.ModelState
	localSeen := make(map[string]bool)
	if c.local != nil {
		for _, m := range c.local.InspectModels() {
			norm := normalizeCompositeFamily(m.ID)
			if norm == "" || localSeen[norm] {
				continue
			}
			m.ID = norm
			localSeen[norm] = true
			out = append(out, m)
		}
	}

	peerBest := make(map[string]remote.ModelState)
	var peerOrder []string
	for _, p := range c.sortedPeers() {
		conn, info, _ := p.client.Status()
		if !conn {
			continue
		}
		for _, fam := range peerAllowedFamilies(info) {
			if c.isLocalFamily(fam) || localSeen[fam] {
				continue
			}
			cand := remote.ModelState{
				Kind:        remote.ModelKindTTS,
				ID:          fam,
				DisplayName: displayNameForTTSFamily(fam),
				Status:      remote.ModelStatusNotInstalled,
				Loaded:      false,
			}
			if st, ok := info.Models[remote.ModelKey(remote.ModelKindTTS, fam)]; ok {
				cand = st
				cand.Kind = remote.ModelKindTTS
				cand.ID = fam
			}
			cand = annotatePeerModelState(cand, p.name)
			prev, exists := peerBest[fam]
			if !exists {
				peerBest[fam] = cand
				peerOrder = append(peerOrder, fam)
				continue
			}
			if prev.Status != remote.ModelStatusReady && cand.Status == remote.ModelStatusReady {
				peerBest[fam] = cand
			}
		}
	}
	for _, fam := range peerOrder {
		out = append(out, peerBest[fam])
	}
	return out
}

func filterBlendsForFamilies(blends []config.CustomVoiceBlend, allowed []string) []config.CustomVoiceBlend {
	if len(blends) == 0 || len(allowed) == 0 {
		return nil
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, fam := range allowed {
		allowedSet[normalizeCompositeFamily(fam)] = true
	}
	var out []config.CustomVoiceBlend
	for _, b := range blends {
		fam := normalizeCompositeFamily(b.Family)
		if fam == "" {
			fam = tts.ModelKokoro
		}
		if allowedSet[fam] {
			out = append(out, b)
		}
	}
	return out
}

func (c *CompositeTTSBackend) syncBlendsToPeer(p *ttsPeerEntry, blends []config.CustomVoiceBlend) {
	if p == nil || p.client == nil {
		return
	}
	conn, info, _ := p.client.Status()
	if !conn {
		return
	}
	peerFams := peerAllowedFamilies(info)
	if len(peerFams) == 0 {
		return
	}
	peerBlends := filterBlendsForFamilies(blends, peerFams)
	// Keep previously loaded peer TTS families warm when re-syncing blends.
	var keepLoaded []string
	for _, fam := range info.LoadedFamilies {
		norm := normalizeCompositeFamily(fam)
		if norm != "" && !c.isLocalFamily(norm) {
			keepLoaded = append(keepLoaded, norm)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = p.client.EnsureModels(ctx, remote.EnsureModelsRequest{
		TTSModels:    keepLoaded,
		CustomBlends: peerBlends,
	})
}

// SyncBlends partitions custom blends between local families and connected peers.
func (c *CompositeTTSBackend) SyncBlends(blends []config.CustomVoiceBlend) error {
	c.mu.Lock()
	c.blends = slices.Clone(blends)
	c.mu.Unlock()

	var firstErr error
	if c.local != nil {
		if len(c.localAllowed) == 0 {
			if err := c.local.SyncBlends(blends); err != nil {
				firstErr = err
			}
		} else {
			localBlends := filterBlendsForFamilies(blends, c.localAllowed)
			if err := c.local.SyncBlends(localBlends); err != nil {
				firstErr = err
			}
		}
	}

	for _, p := range c.sortedPeers() {
		c.syncBlendsToPeer(p, blends)
	}
	return firstErr
}

// CheckUpdates queries local and connected peer workers for upstream TTS model updates.
func (c *CompositeTTSBackend) CheckUpdates(ctx context.Context) ([]remote.ModelUpdateInfo, error) {
	var out []remote.ModelUpdateInfo
	seen := make(map[string]bool)
	var firstErr error

	if c.local != nil {
		localUpdates, err := c.local.CheckUpdates(ctx)
		if err != nil {
			firstErr = err
		}
		for _, u := range localUpdates {
			norm := normalizeCompositeFamily(u.ID)
			if norm == "" || !c.isLocalFamily(norm) || seen[norm] {
				continue
			}
			u.ID = norm
			seen[norm] = true
			out = append(out, u)
		}
	}

	for _, p := range c.sortedPeers() {
		conn, _, _ := p.client.Status()
		if !conn {
			continue
		}
		pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		pInfo, err := p.client.CheckUpdates(pCtx)
		cancel()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, fam := range peerAllowedFamilies(pInfo) {
			if c.isLocalFamily(fam) || seen[fam] {
				continue
			}
			st, ok := pInfo.Models[remote.ModelKey(remote.ModelKindTTS, fam)]
			if !ok {
				continue
			}
			seen[fam] = true
			out = append(out, remote.ModelUpdateInfo{
				ID:              fam,
				DisplayName:     firstNonEmptyString(st.DisplayName, displayNameForTTSFamily(fam)),
				UpdateAvailable: st.UpdateAvailable,
				Reason:          st.UpdateReason,
			})
		}
	}
	return out, firstErr
}

// ApplyUpdates applies pending updates for local families locally and forwards peer families to their peers.
func (c *CompositeTTSBackend) ApplyUpdates(ctx context.Context, families []string, onProgress remote.ProgressCallback) error {
	var localFams []string
	peerNeeded := make(map[*ttsPeerEntry]bool)

	for _, raw := range families {
		fam := normalizeCompositeFamily(raw)
		if fam == "" {
			continue
		}
		if c.isLocalFamily(fam) {
			if !slices.Contains(localFams, fam) {
				localFams = append(localFams, fam)
			}
			continue
		}
		if p := c.selectPeerForFamily(fam); p != nil {
			peerNeeded[p] = true
		}
	}

	var firstErr error
	if len(localFams) > 0 && c.local != nil {
		if err := c.local.ApplyUpdates(ctx, localFams, onProgress); err != nil {
			firstErr = err
		}
	}

	for p := range peerNeeded {
		if onProgress != nil {
			onProgress(50, "Updating peer "+p.name)
		}
		if _, err := p.client.ApplyUpdates(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Voices returns the combined voice list across local and connected peer workers.
func (c *CompositeTTSBackend) Voices() []string {
	seen := make(map[string]bool)
	var out []string
	addVoice := func(v string) {
		clean := strings.TrimSpace(v)
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if c.local != nil {
		for _, v := range c.local.Voices() {
			addVoice(v)
		}
	}
	for _, p := range c.sortedPeers() {
		conn, info, _ := p.client.Status()
		if !conn {
			continue
		}
		for _, v := range info.Voices {
			if c.isLocalFamily(remote.InferTTSFamilyFromVoice(v)) {
				continue
			}
			addVoice(v)
		}
	}
	return out
}

// NumSpeakers returns the combined speaker count across local and connected peer workers.
func (c *CompositeTTSBackend) NumSpeakers() int {
	if voices := c.Voices(); len(voices) > 0 {
		return len(voices)
	}
	if c.local != nil {
		return c.local.NumSpeakers()
	}
	return 0
}

// LoadedFamilies returns the combined list of loaded TTS families across local and connected peers.
func (c *CompositeTTSBackend) LoadedFamilies() []string {
	seen := make(map[string]bool)
	var out []string
	addFam := func(f string) {
		norm := normalizeCompositeFamily(f)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		out = append(out, norm)
	}
	if c.local != nil {
		for _, f := range c.local.LoadedFamilies() {
			addFam(f)
		}
	}
	for _, p := range c.sortedPeers() {
		conn, info, _ := p.client.Status()
		if !conn {
			continue
		}
		for _, f := range info.LoadedFamilies {
			if !c.isLocalFamily(f) {
				addFam(f)
			}
		}
	}
	return out
}

// Provider describes both local and connected peer TTS execution providers.
func (c *CompositeTTSBackend) Provider() string {
	localProv := ""
	if c.local != nil {
		localProv = strings.TrimSpace(c.local.Provider())
	}
	var peerDescs []string
	for _, p := range c.sortedPeers() {
		conn, info, _ := p.client.Status()
		if !conn {
			continue
		}
		fams := peerAllowedFamilies(info)
		if len(fams) > 0 {
			peerDescs = append(peerDescs, fmt.Sprintf("%s [%s]", p.name, strings.Join(fams, ",")))
		} else {
			peerDescs = append(peerDescs, p.name)
		}
	}
	if len(peerDescs) == 0 {
		return localProv
	}
	if localProv == "" {
		return "Peers: " + strings.Join(peerDescs, ", ")
	}
	return localProv + " + Peers(" + strings.Join(peerDescs, "; ") + ")"
}

// Close stops peer discovery, closes all peer HTTP clients, and closes the local backend.
func (c *CompositeTTSBackend) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	cancel := c.cancelDiscover
	c.cancelDiscover = nil
	peers := make([]*ttsPeerEntry, 0, len(c.peers))
	for _, p := range c.peers {
		peers = append(peers, p)
	}
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	c.wg.Wait()

	var firstErr error
	for _, p := range peers {
		if p.client != nil {
			if err := p.client.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if c.ownLocal && c.local != nil {
		if err := c.local.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
