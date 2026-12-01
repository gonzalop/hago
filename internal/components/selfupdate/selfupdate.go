// Package selfupdate provides the opt-in hago self-update entity on the
// update domain. Release checking is disabled by default; when enabled via
// --update-check / HAGO_UPDATE_CHECK=1, it runs notify-only unless running as
// a plain writable binary under systemd with --update-apply / HAGO_UPDATE_APPLY=1.
package selfupdate

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/systeminfo"
)

const (
	// PlatformName is the platform name for update.hago.
	PlatformName = "hago"

	// EntityID is the entity_id of the hago self-update entity.
	EntityID = "update.hago"

	// DefaultReleaseURL is the GitHub Releases endpoint checked when update checks are enabled.
	DefaultReleaseURL = "https://api.github.com/repos/gonzalop/hago/releases/latest"

	// DefaultCheckInterval is how often hago checks for new releases when enabled.
	DefaultCheckInterval = 6 * time.Hour

	maxMetadataBytes = 4 << 20
	maxBinaryBytes   = 256 << 20
)

// Options configure the hago self-update entity.
type Options struct {
	Hass             *core.Hass
	Entities         *entity.Manager
	Config           *coreconfig.Config
	InstalledVersion string
	AllowApply       bool
	ReleaseURL       string
	HTTPClient       *http.Client
	CheckInterval    time.Duration
	Backup           func(context.Context) error
	OnRestart        func()
	Log              *slog.Logger

	// Optional environment overrides (for tests).
	ExecPath     func() (string, error)
	InContainer  func() bool
	UnderSystemd func() bool
	GOOS         string
	GOARCH       string
}

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type githubRelease struct {
	TagName    string         `json:"tag_name"`
	HTMLURL    string         `json:"html_url"`
	Body       string         `json:"body"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Assets     []releaseAsset `json:"assets"`
}

// SelfUpdate manages the update.hago entity and periodic release checks.
type SelfUpdate struct {
	entity        *hagoUpdateEntity
	hass          *core.Hass
	releaseURL    string
	allowedHosts  map[string]bool
	allowHTTP     bool
	client        *http.Client
	checkInterval time.Duration
	allowApply    bool
	backupFn      func(context.Context) error
	onRestart     func()
	log           *slog.Logger
	execPathFn    func() (string, error)
	inContainer   func() bool
	underSystemd  func() bool
	goos          string
	goarch        string

	mu            sync.Mutex
	latestRelease *githubRelease
	applyReason   string
	cancelPoll    func()
	installing    bool
	stopCh        chan struct{}
	stopOnce      sync.Once
}

// Setup creates update.hago on the update component and starts opt-in release checks.
func Setup(o Options) (*SelfUpdate, error) {
	if o.Entities == nil {
		return nil, errors.New("selfupdate: Entities is required")
	}
	installed := strings.TrimSpace(o.InstalledVersion)
	if installed == "" {
		installed = "dev"
	}
	releaseURL := strings.TrimSpace(o.ReleaseURL)
	if releaseURL == "" {
		releaseURL = DefaultReleaseURL
	}
	var client *http.Client
	if o.HTTPClient == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	} else {
		copied := *o.HTTPClient
		client = &copied
	}
	allowedHosts, allowHTTP := allowedReleaseHosts(releaseURL)
	interval := o.CheckInterval
	if interval <= 0 {
		interval = DefaultCheckInterval
	}
	log := o.Log
	if log == nil {
		if o.Hass != nil && o.Hass.Log != nil {
			log = o.Hass.Log
		} else {
			log = slog.Default()
		}
	}
	log = log.With("component", "selfupdate")

	execPathFn := o.ExecPath
	if execPathFn == nil {
		execPathFn = defaultExecPath
	}
	inContainer := o.InContainer
	if inContainer == nil {
		inContainer = systeminfo.Container
	}
	underSystemd := o.UnderSystemd
	if underSystemd == nil {
		underSystemd = defaultUnderSystemd
	}
	goos := o.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := o.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}

	s := &SelfUpdate{
		hass:          o.Hass,
		releaseURL:    releaseURL,
		allowedHosts:  allowedHosts,
		allowHTTP:     allowHTTP,
		client:        client,
		checkInterval: interval,
		allowApply:    o.AllowApply,
		backupFn:      o.Backup,
		onRestart:     o.OnRestart,
		log:           log,
		execPathFn:    execPathFn,
		inContainer:   inContainer,
		underSystemd:  underSystemd,
		goos:          goos,
		goarch:        goarch,
		stopCh:        make(chan struct{}),
	}
	origRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if err := s.validateDownloadURL(req.URL.String()); err != nil {
			return err
		}
		if origRedirect != nil {
			return origRedirect(req, via)
		}
		return nil
	}

	canApply, reason := s.CanSelfApply()
	s.applyReason = reason

	comp := o.Entities.Component(update.Domain)
	if comp == nil {
		comp = update.Setup(o.Entities)
		if o.Config != nil {
			o.Config.Components().Add(update.Domain)
		}
	}

	ent := newHagoUpdateEntity(s, installed, canApply, o.Backup != nil)
	s.entity = ent

	p := comp.YAMLPlatform(PlatformName, 0, nil, nil)
	if err := p.AddEntities(context.Background(), []entity.Entity{ent}, false, nil); err != nil {
		return nil, err
	}

	if o.Hass != nil {
		o.Hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
			go s.runInitialAndSchedule()
		})
		o.Hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
			s.Stop()
		})
	}
	return s, nil
}

// CanSelfApply reports whether self-apply is currently permitted along with a reason if not.
func (s *SelfUpdate) CanSelfApply() (bool, string) {
	if !s.allowApply {
		return false, "self-apply disabled (requires --update-apply or HAGO_UPDATE_APPLY=1)"
	}
	if s.inContainer() {
		return false, "notify-only inside a container"
	}
	if !s.underSystemd() {
		return false, "self-apply requires running under systemd"
	}
	exe, err := s.execPathFn()
	if err != nil {
		return false, fmt.Sprintf("executable path unavailable: %v", err)
	}
	st, err := os.Stat(exe)
	if err != nil || !st.Mode().IsRegular() {
		return false, "executable is not a plain regular file"
	}
	if !dirWritable(filepath.Dir(exe)) {
		return false, "executable directory is not writable"
	}
	return true, ""
}

// Stop halts background update checks.
func (s *SelfUpdate) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.mu.Lock()
		cancel := s.cancelPoll
		s.cancelPoll = nil
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
}

// CheckNow fetches the latest release metadata and updates update.hago's state.
func (s *SelfUpdate) CheckNow(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.releaseURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	var installedVer *string
	s.entity.Mutate(func() {
		installedVer = s.entity.InstalledVersion()
	})
	if installedVer != nil {
		req.Header.Set("User-Agent", "hago/"+*installedVer)
	} else {
		req.Header.Set("User-Agent", "hago")
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("release check failed with HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
	if err != nil {
		return err
	}
	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return err
	}
	if rel.Draft || rel.Prerelease || strings.TrimSpace(rel.TagName) == "" {
		return nil
	}

	tag := strings.TrimSpace(rel.TagName)
	var summary *string
	if b := strings.TrimSpace(rel.Body); b != "" {
		summary = &b
	}
	var htmlURL *string
	if u := strings.TrimSpace(rel.HTMLURL); u != "" {
		htmlURL = &u
	}

	s.mu.Lock()
	s.latestRelease = &rel
	s.mu.Unlock()

	entity.Apply(s.entity, func() {
		s.entity.AttrLatestVersion = &tag
		s.entity.AttrReleaseSummary = summary
		s.entity.AttrReleaseURL = htmlURL
	})
	return nil
}

func (s *SelfUpdate) runInitialAndSchedule() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := s.checkSafe(ctx); err != nil {
		s.log.Debug("hago release check failed", "error", err)
	}
	cancel()

	if s.hass != nil && s.hass.Timers != nil {
		var mu sync.Mutex
		var timerCancel func()
		scheduleNext := func() {}
		scheduleNext = func() {
			mu.Lock()
			defer mu.Unlock()
			select {
			case <-s.stopCh:
				return
			default:
			}
			cancelFn := s.hass.Timers.AfterFunc(s.checkInterval, func() {
				go func() {
					c, done := context.WithTimeout(context.Background(), 30*time.Second)
					if err := s.checkSafe(c); err != nil {
						s.log.Debug("hago release check failed", "error", err)
					}
					done()
					scheduleNext()
				}()
			})
			timerCancel = func() { _ = cancelFn() }
		}
		s.mu.Lock()
		select {
		case <-s.stopCh:
			s.mu.Unlock()
			return
		default:
		}
		s.cancelPoll = func() {
			mu.Lock()
			if timerCancel != nil {
				timerCancel()
				timerCancel = nil
			}
			mu.Unlock()
		}
		s.mu.Unlock()
		scheduleNext()
		return
	}

	t := time.NewTicker(s.checkInterval)
	defer t.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-t.C:
			c, done := context.WithTimeout(context.Background(), 30*time.Second)
			if err := s.checkSafe(c); err != nil {
				s.log.Debug("hago release check failed", "error", err)
			}
			done()
		}
	}
}

func (s *SelfUpdate) checkSafe(ctx context.Context) error {
	select {
	case <-s.stopCh:
		return context.Canceled
	default:
	}
	return s.CheckNow(ctx)
}

func (s *SelfUpdate) install(ctx context.Context, _ *string, takeBackup bool) error {
	s.mu.Lock()
	if s.installing {
		s.mu.Unlock()
		return errors.New("update installation already in progress")
	}
	s.installing = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.installing = false
		s.mu.Unlock()
	}()

	eligible, reason := s.CanSelfApply()
	if !eligible {
		return errors.New(reason)
	}
	exePath, err := s.execPathFn()
	if err != nil {
		return err
	}

	s.setProgress(true, int64(5))
	s.mu.Lock()
	rel := s.latestRelease
	s.mu.Unlock()
	if rel == nil {
		if err := s.CheckNow(ctx); err != nil {
			return err
		}
		s.mu.Lock()
		rel = s.latestRelease
		s.mu.Unlock()
	}
	if rel == nil {
		return errors.New("no release metadata available")
	}

	asset, isTarGz, ok := findAsset(rel.Assets, s.goos, s.goarch)
	if !ok {
		return fmt.Errorf("no release asset for %s/%s", s.goos, s.goarch)
	}
	expectedSHA, err := s.fetchExpectedSHA256(ctx, rel.Assets, asset.Name)
	if err != nil {
		return err
	}

	if takeBackup && s.backupFn != nil {
		s.setProgress(true, int64(10))
		if err := s.backupFn(ctx); err != nil {
			return fmt.Errorf("pre-update backup failed: %w", err)
		}
	}

	s.setProgress(true, int64(20))
	payload, err := s.downloadWithProgress(ctx, asset.BrowserDownloadURL, asset.Size)
	if err != nil {
		return err
	}

	s.setProgress(true, int64(90))
	sum := sha256.Sum256(payload)
	gotHex := hex.EncodeToString(sum[:])
	if !strings.EqualFold(gotHex, expectedSHA) {
		return fmt.Errorf("checksum mismatch for %s: got %s want %s", asset.Name, gotHex, expectedSHA)
	}

	binBytes := payload
	if isTarGz {
		binBytes, err = extractBinaryFromTarGz(payload, s.goos)
		if err != nil {
			return err
		}
	}

	s.setProgress(true, int64(95))
	if err := atomicReplaceExecutable(exePath, binBytes); err != nil {
		return err
	}

	entity.Apply(s.entity, func() {
		installed := rel.TagName
		s.entity.AttrInstalledVersion = &installed
		s.entity.AttrUpdatePercentage = int64(100)
	})
	if s.onRestart != nil {
		s.onRestart()
	}
	return nil
}

func (s *SelfUpdate) setProgress(inProgress bool, pct any) {
	entity.Apply(s.entity, func() {
		p := inProgress
		s.entity.AttrInProgress = entity.Set(&p)
		s.entity.AttrUpdatePercentage = pct
	})
}

func (s *SelfUpdate) fetchExpectedSHA256(ctx context.Context, assets []releaseAsset, targetName string) (string, error) {
	var csAsset *releaseAsset
	for i := range assets {
		nameLower := strings.ToLower(assets[i].Name)
		if assets[i].Name == targetName+".sha256" || nameLower == "checksums.txt" || nameLower == "sha256sums" {
			csAsset = &assets[i]
			if assets[i].Name == targetName+".sha256" {
				break
			}
		}
	}
	if csAsset == nil {
		return "", fmt.Errorf("missing SHA-256 checksum asset for %s", targetName)
	}
	if err := s.validateDownloadURL(csAsset.BrowserDownloadURL); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, csAsset.BrowserDownloadURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum download failed with HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
	if err != nil {
		return "", err
	}
	return parseSHA256ForAsset(string(raw), targetName)
}

func parseSHA256ForAsset(content, targetName string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 1 && len(fields[0]) == 64 && isHex(fields[0]) {
			return strings.ToLower(fields[0]), nil
		}
		if len(fields) >= 2 && len(fields[0]) == 64 && isHex(fields[0]) {
			name := strings.TrimPrefix(fields[len(fields)-1], "*")
			if filepath.Base(name) == targetName || name == targetName {
				return strings.ToLower(fields[0]), nil
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("checksum not found for %s", targetName)
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

func (s *SelfUpdate) downloadWithProgress(ctx context.Context, rawURL string, totalSize int64) ([]byte, error) {
	if err := s.validateDownloadURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("asset download failed with HTTP %d", resp.StatusCode)
	}
	if totalSize <= 0 && resp.ContentLength > 0 {
		totalSize = resp.ContentLength
	}
	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	var readTotal int64
	lastPct := int64(20)
	lr := io.LimitReader(resp.Body, maxBinaryBytes+1)
	for {
		n, readErr := lr.Read(chunk)
		if n > 0 {
			readTotal += int64(n)
			if readTotal > maxBinaryBytes {
				return nil, fmt.Errorf("release asset exceeds %d bytes", maxBinaryBytes)
			}
			_, _ = buf.Write(chunk[:n])
			if totalSize > 0 {
				pct := min(int64(20)+(readTotal*65)/totalSize, 85)
				if pct >= lastPct+5 {
					lastPct = pct
					s.setProgress(true, pct)
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	return buf.Bytes(), nil
}

func findAsset(assets []releaseAsset, goos, goarch string) (releaseAsset, bool, bool) {
	arches := archAliases(goarch)
	matchesTarget := func(name string) bool {
		l := strings.ToLower(name)
		if !strings.Contains(l, goos) {
			return false
		}
		for _, a := range arches {
			if strings.Contains(l, a) {
				return true
			}
		}
		return false
	}
	// Prefer .tar.gz archives first, then raw binary assets.
	for _, a := range assets {
		l := strings.ToLower(a.Name)
		if strings.HasSuffix(l, ".sha256") {
			continue
		}
		if (strings.HasSuffix(l, ".tar.gz") || strings.HasSuffix(l, ".tgz")) && matchesTarget(l) {
			return a, true, true
		}
	}
	for _, a := range assets {
		l := strings.ToLower(a.Name)
		if strings.HasSuffix(l, ".sha256") || strings.HasSuffix(l, ".txt") || strings.HasSuffix(l, ".sig") {
			continue
		}
		if matchesTarget(l) {
			return a, false, true
		}
	}
	return releaseAsset{}, false, false
}

func archAliases(goarch string) []string {
	switch goarch {
	case "amd64":
		return []string{"amd64", "x86_64"}
	case "arm64":
		return []string{"arm64", "aarch64"}
	case "arm":
		return []string{"armv7", "arm"}
	default:
		return []string{goarch}
	}
}

func allowedReleaseHosts(releaseURL string) (map[string]bool, bool) {
	hosts := make(map[string]bool)
	u, err := url.Parse(releaseURL)
	if err != nil {
		return hosts, false
	}
	h := strings.ToLower(u.Hostname())
	if h != "" {
		hosts[h] = true
	}
	if h == "api.github.com" || h == "github.com" {
		hosts["api.github.com"] = true
		hosts["github.com"] = true
		hosts["objects.githubusercontent.com"] = true
		hosts["release-assets.githubusercontent.com"] = true
	}
	return hosts, strings.EqualFold(u.Scheme, "http")
}

func (s *SelfUpdate) validateDownloadURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid release download URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !s.allowHTTP {
			return fmt.Errorf("release download URL must use https: %s", rawURL)
		}
	default:
		return fmt.Errorf("disallowed release download URL scheme %q", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("release download URL must not contain userinfo")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || !s.allowedHosts[host] {
		return fmt.Errorf("disallowed release download host %q", host)
	}
	return nil
}

func extractBinaryFromTarGz(data []byte, goos string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid gzip release archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	wantName := "hago"
	if goos == "windows" {
		wantName = "hago.exe"
	}
	const maxArchiveBytes = maxBinaryBytes + 16<<20
	tr := tar.NewReader(io.LimitReader(gz, maxArchiveBytes))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("corrupt tar release archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) == wantName {
			b, err := io.ReadAll(io.LimitReader(tr, maxBinaryBytes+1))
			if err != nil {
				return nil, fmt.Errorf("reading release binary: %w", err)
			}
			if len(b) > maxBinaryBytes {
				return nil, fmt.Errorf("release binary exceeds %d bytes", maxBinaryBytes)
			}
			return b, nil
		}
	}
	return nil, fmt.Errorf("release archive did not contain %s binary", wantName)
}

func atomicReplaceExecutable(exePath string, binBytes []byte) error {
	dir := filepath.Dir(exePath)
	tmp, err := os.CreateTemp(dir, ".hago-update-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(binBytes); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func defaultExecPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func defaultUnderSystemd() bool {
	return os.Getenv("INVOCATION_ID") != "" || os.Getenv("NOTIFY_SOCKET") != ""
}

func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".hago-writecheck-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

type hagoUpdateEntity struct {
	update.Entity
	s *SelfUpdate
}

var (
	_ update.Update    = (*hagoUpdateEntity)(nil)
	_ update.Installer = (*hagoUpdateEntity)(nil)
)

func newHagoUpdateEntity(s *SelfUpdate, installed string, canApply, hasBackup bool) *hagoUpdateEntity {
	e := &hagoUpdateEntity{s: s}
	uid := "hago_self_update"
	title := "hago"
	e.Attr.UniqueID = &uid
	e.Attr.Name = entity.Set(&title)
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrTitle = &title
	e.AttrInstalledVersion = &installed
	sf := int64(0)
	if canApply {
		sf = update.FeatureInstall | update.FeatureProgress
		if hasBackup {
			sf |= update.FeatureBackup
		}
	}
	e.Attr.SupportedFeatures = &sf
	return e
}

// SuggestedObjectID ensures the entity is named update.hago.
func (e *hagoUpdateEntity) SuggestedObjectID() string { return PlatformName }

// EntityPicture returns nil so the frontend uses the standard package-up update icon
// instead of requesting a non-existent /api/brands/integration/hago/icon.png.
func (e *hagoUpdateEntity) EntityPicture() *string { return nil }

// Update checks the configured release feed on demand (e.g. homeassistant.update_entity).
func (e *hagoUpdateEntity) Update(ctx context.Context) error {
	return e.s.checkSafe(ctx)
}

// Install performs an atomic self-update if eligible and restarts hago.
func (e *hagoUpdateEntity) Install(ctx context.Context, version *string, backup bool) error {
	return e.s.install(ctx, version, backup)
}
