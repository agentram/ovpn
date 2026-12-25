package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"xraykeeper/internal/ha"
	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

const (
	proxyHAProxyListenPort = 15443
	proxyHAProxyStatsPort  = 8404
	proxyHAProxyAddress    = "haproxy"

	proxyGeodataRefreshInterval = 24 * time.Hour
	proxyGeodataWarnAfter       = 72 * time.Hour
)

type proxyPresetConfig struct {
	Key              string
	DirectDomainSets []string
	DirectIPSets     []string
	GeoSiteURL       string
	GeoIPURL         string
	GeoSiteCacheName string
	GeoIPCacheName   string
}

func proxyPresetConfigForServer(srv model.Server) (proxyPresetConfig, error) {
	if !srv.IsProxy() {
		return proxyPresetConfig{}, fmt.Errorf("server %s is role %s, expected proxy", srv.Name, srv.NormalizedRole())
	}
	switch srv.NormalizedProxyPreset() {
	case model.ProxyPresetRU:
		return proxyPresetConfig{
			Key:              model.ProxyPresetRU,
			DirectDomainSets: []string{"geosite:ru-available-only-inside", "regexp:.*\\.ru$", "regexp:.*\\.su$", "regexp:.*\\.xn--p1ai$"},
			DirectIPSets:     []string{"geoip:ru", "geoip:private"},
			GeoSiteURL:       "https://raw.githubusercontent.com/runetfreedom/russia-blocked-geosite/release/geosite.dat",
			GeoIPURL:         "https://raw.githubusercontent.com/runetfreedom/russia-blocked-geoip/release/geoip.dat",
			GeoSiteCacheName: "proxy-ru-geosite.dat",
			GeoIPCacheName:   "proxy-ru-geoip.dat",
		}, nil
	case model.ProxyPresetCN:
		return proxyPresetConfig{
			Key:              model.ProxyPresetCN,
			DirectDomainSets: []string{"geosite:cn", "regexp:.*\\.cn$", "regexp:.*\\.xn--fiqs8s$", "regexp:.*\\.xn--fiqz9s$", "regexp:.*\\.xn--55qx5d$", "regexp:.*\\.xn--io0a7i$"},
			DirectIPSets:     []string{"geoip:cn", "geoip:private"},
			GeoSiteURL:       "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat",
			GeoIPURL:         "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat",
			GeoSiteCacheName: "proxy-cn-geosite.dat",
			GeoIPCacheName:   "proxy-cn-geoip.dat",
		}, nil
	default:
		return proxyPresetConfig{}, fmt.Errorf("unsupported proxy preset %q", strings.TrimSpace(srv.ProxyPreset))
	}
}

func proxyServiceEmail() string {
	return "proxy-service@cluster"
}

func (a *App) vpnServiceUsers(srv model.Server) ([]xraycfg.ServiceUser, error) {
	if !srv.IsVPN() {
		return nil, nil
	}
	// An entry may still route to a detached backend until it is applied again, so
	// keep the service user until no entry needs it.
	entries, err := a.store.BackendEntryServers(a.ctx, srv.ID)
	if err != nil {
		return nil, fmt.Errorf("check proxy attachments for %s: %w", srv.Name, err)
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(srv.ProxyServiceUUID) == "" {
		return nil, fmt.Errorf("vpn backend %s is attached to a proxy but proxy_service_uuid is empty", srv.Name)
	}
	return []xraycfg.ServiceUser{{
		UUID:  srv.ProxyServiceUUID,
		Email: proxyServiceEmail(),
	}}, nil
}

// planBackendProxyServiceUUID returns the backends whose missing service UUID the
// attachment assigns, with the UUID set. It changes nothing; the caller validates
// the pool with these values and saves them only then.
func planBackendProxyServiceUUID(backend model.Server, existingBackends []model.Server) []model.Server {
	if !backend.IsVPN() {
		return nil
	}
	sharedUUID := ""
	multipleUUIDs := false
	for _, existing := range existingBackends {
		existingUUID := strings.TrimSpace(existing.ProxyServiceUUID)
		if existingUUID == "" {
			continue
		}
		if sharedUUID == "" {
			sharedUUID = existingUUID
			continue
		}
		if existingUUID != sharedUUID {
			multipleUUIDs = true
			break
		}
	}
	if multipleUUIDs {
		return nil
	}
	backendUUID := strings.TrimSpace(backend.ProxyServiceUUID)
	if sharedUUID == "" {
		sharedUUID = backendUUID
	}
	if sharedUUID == "" {
		sharedUUID = uuid.NewString()
	}
	var changed []model.Server
	for _, existing := range existingBackends {
		if strings.TrimSpace(existing.ProxyServiceUUID) != "" || existing.ID == backend.ID {
			continue
		}
		existing.ProxyServiceUUID = sharedUUID
		changed = append(changed, existing)
	}
	if backendUUID == "" {
		backend.ProxyServiceUUID = sharedUUID
		changed = append(changed, backend)
	}
	return changed
}

func (a *App) attachedBackendServers(proxy model.Server) ([]model.Server, error) {
	if !proxy.IsProxy() {
		return nil, fmt.Errorf("server %s is role %s, expected proxy", proxy.Name, proxy.NormalizedRole())
	}
	return a.store.ListAttachedBackendServers(a.ctx, proxy.ID)
}

func (a *App) ensureVPNBackendsCompatible(backends []model.Server) error {
	return ha.ValidatePool(backends)
}

func (a *App) validateAttachedBackendProfiles(srv model.Server, profiles []string) error {
	if !srv.IsVPN() {
		return nil
	}
	for _, profile := range profiles {
		if profile == model.TransportProfileRealityTCPVision {
			return nil
		}
	}
	attached, err := a.store.BackendHasAttachedProxy(a.ctx, srv.ID)
	if err != nil {
		return fmt.Errorf("check proxy attachments for %s: %w", srv.Name, err)
	}
	if attached {
		return fmt.Errorf("vpn backend %s is attached to a proxy and requires %s on 443/tcp; detach it before disabling or replacing that profile", srv.Name, model.TransportProfileRealityTCPVision)
	}
	// A detached backend still serves the entry until the entry is applied without it.
	entries, err := a.store.BackendEntryServers(a.ctx, srv.ID)
	if err != nil {
		return fmt.Errorf("check proxy attachments for %s: %w", srv.Name, err)
	}
	if len(entries) == 0 {
		return nil
	}
	entry, err := a.store.GetServerByID(a.ctx, entries[0])
	if err != nil {
		return fmt.Errorf("check proxy attachments for %s: %w", srv.Name, err)
	}
	return fmt.Errorf("HA entry %s still routes to vpn backend %s, which requires %s on 443/tcp; run `xraykeeper server ha-apply %s` first", entry.Name, srv.Name, model.TransportProfileRealityTCPVision, entry.Name)
}

func (a *App) buildProxyRelay(proxy model.Server) (*xraycfg.ProxyRelay, []model.Server, error) {
	backends, err := a.attachedBackendServers(proxy)
	if err != nil {
		return nil, nil, err
	}
	if len(backends) == 0 {
		if a.haApply {
			return &xraycfg.ProxyRelay{Closed: true}, nil, nil
		}
		return nil, nil, fmt.Errorf("proxy server has no attached backends; to stop routing through %s, run `xraykeeper server ha-apply %s`", proxy.Name, proxy.Name)
	}
	if err := a.ensureVPNBackendsCompatible(backends); err != nil {
		return nil, nil, err
	}
	base := backends[0]
	shortID := firstShortID(base.RealityShortIDs)
	if shortID == "" {
		return nil, nil, fmt.Errorf("backend %s has no REALITY short id configured", base.Name)
	}
	return &xraycfg.ProxyRelay{
		Address:     proxyHAProxyAddress,
		Port:        proxyHAProxyListenPort,
		ServiceUUID: base.ProxyServiceUUID,
		ServerName:  base.RealityServerName,
		PublicKey:   base.RealityPublicKey,
		ShortID:     shortID,
	}, backends, nil
}

func (a *App) ensureProxyGeodataAssets(srv model.Server) (string, string, error) {
	preset, err := proxyPresetConfigForServer(srv)
	if err != nil {
		return "", "", err
	}
	geositePath, geoipPath, err := a.proxyGeodataPaths(srv)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(envOr("XRAYKEEPER_PROXY_GEOSITE_PATH", "")) != "" {
		return geositePath, geoipPath, nil
	}
	if a.dryRun {
		// A preview reads cached geodata as it is and downloads missing files into a
		// temporary directory, so it writes nothing under the data directory (#110).
		if ensureReadableFile(geositePath) == nil && ensureReadableFile(geoipPath) == nil {
			return geositePath, geoipPath, nil
		}
		tmp, err := a.tempDir()
		if err != nil {
			return "", "", err
		}
		geositePath, geoipPath = filepath.Join(tmp, filepath.Base(geositePath)), filepath.Join(tmp, filepath.Base(geoipPath))
	}
	cacheDir := filepath.Dir(geositePath)
	if err := util.EnsureDir(cacheDir); err != nil {
		return "", "", err
	}
	if err := a.ensureDownloadedAsset(a.ctx, envOr("XRAYKEEPER_PROXY_GEOSITE_URL", preset.GeoSiteURL), geositePath, proxyGeodataRefreshInterval); err != nil {
		return "", "", err
	}
	if err := a.ensureDownloadedAsset(a.ctx, envOr("XRAYKEEPER_PROXY_GEOIP_URL", preset.GeoIPURL), geoipPath, proxyGeodataRefreshInterval); err != nil {
		return "", "", err
	}
	return geositePath, geoipPath, nil
}

func (a *App) proxyGeodataPaths(srv model.Server) (string, string, error) {
	if geosite := strings.TrimSpace(envOr("XRAYKEEPER_PROXY_GEOSITE_PATH", "")); geosite != "" {
		geoip := strings.TrimSpace(envOr("XRAYKEEPER_PROXY_GEOIP_PATH", ""))
		if geoip == "" {
			return "", "", fmt.Errorf("XRAYKEEPER_PROXY_GEOIP_PATH is required when XRAYKEEPER_PROXY_GEOSITE_PATH is set")
		}
		if err := ensureReadableFile(geosite); err != nil {
			return "", "", err
		}
		if err := ensureReadableFile(geoip); err != nil {
			return "", "", err
		}
		return geosite, geoip, nil
	}
	preset, err := proxyPresetConfigForServer(srv)
	if err != nil {
		return "", "", err
	}
	cacheDir := filepath.Join(a.dataDir, "geodata")
	return filepath.Join(cacheDir, preset.GeoSiteCacheName), filepath.Join(cacheDir, preset.GeoIPCacheName), nil
}

func (a *App) proxyGeodataState(srv model.Server) ([]string, bool, error) {
	geositePath, geoipPath, err := a.proxyGeodataPaths(srv)
	if err != nil {
		return nil, false, err
	}
	preset, err := proxyPresetConfigForServer(srv)
	if err != nil {
		return nil, false, err
	}
	paths := []struct {
		label string
		path  string
	}{
		{label: "geosite", path: geositePath},
		{label: "geoip", path: geoipPath},
	}
	var details []string
	stale := false
	for _, item := range paths {
		st, err := os.Stat(item.path)
		if err != nil {
			return nil, false, fmt.Errorf("%s asset %s: %w", item.label, item.path, err)
		}
		age := time.Since(st.ModTime()).Round(time.Minute)
		details = append(details,
			fmt.Sprintf("%s_path=%s", item.label, item.path),
			fmt.Sprintf("%s_age=%s", item.label, age),
		)
		if age > proxyGeodataWarnAfter {
			stale = true
		}
	}
	details = append(details, "proxy_preset="+preset.Key)
	return details, stale, nil
}

func ensureReadableFile(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s is a directory, expected file", path)
	}
	return nil
}

func (a *App) ensureDownloadedAsset(ctx context.Context, url string, dst string, maxAge time.Duration) error {
	if st, err := os.Stat(dst); err == nil && time.Since(st.ModTime()) <= maxAge {
		return nil
	}
	tmp := dst + ".tmp"
	defer os.Remove(tmp)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: unexpected status %s", url, resp.Status)
	}
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
