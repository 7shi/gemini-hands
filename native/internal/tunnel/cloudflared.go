package tunnel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
)

const (
	// DefaultCloudflaredVersion is the pinned cloudflared release version.
	DefaultCloudflaredVersion = "2026.12.0"
	// DefaultCloudflaredBaseURL is the base download URL for official cloudflared releases.
	DefaultCloudflaredBaseURL = "https://github.com/cloudflare/cloudflared/releases/download"

	maxCloudflaredBinaryBytes = 200 << 20
)

type cloudflaredAssetSpec struct {
	Asset   string
	Archive string
	SHA256  string
}

var cloudflaredAssets2026120 = map[string]cloudflaredAssetSpec{
	"darwin/arm64": {
		Asset:   "cloudflared-darwin-arm64.tgz",
		Archive: "tgz",
		SHA256:  "898c3fbb9660b56c1badc03e9cb978e9c503c206dc9ce611126da681de726d60",
	},
	"darwin/amd64": {
		Asset:   "cloudflared-darwin-amd64.tgz",
		Archive: "tgz",
		SHA256:  "09d1bf18ac1659e14d008e4111be2e312b0227173ace39f96219c8e1fa3bf5a7",
	},
	"linux/amd64": {
		Asset:   "cloudflared-linux-amd64",
		Archive: "raw",
		SHA256:  "55a73f40dfac9bee4a3bde83d8e8ff9364ba35816c4921adca949dc4fb9ba3ef",
	},
	"linux/arm64": {
		Asset:   "cloudflared-linux-arm64",
		Archive: "raw",
		SHA256:  "113022beb797eb4bb1fa4a32f451aac7ea013dbfad1a55ee22b59c424bf2d373",
	},
	"windows/amd64": {
		Asset:   "cloudflared-windows-amd64.exe",
		Archive: "raw",
		SHA256:  "d0e5ea55d46d0d28e5b55029f5a960b08751594634eb75e43652aeeb0082bcba",
	},
}

// CloudflaredInfo describes a resolved cloudflared binary and how it was obtained.
type CloudflaredInfo struct {
	Path    string
	Source  string
	Bundled bool
}

// EnsureOptions controls how EnsureCloudflared locates or downloads cloudflared.
type EnsureOptions struct {
	AutoDownload  bool
	ForceDownload bool
	StatusOut     io.Writer
	Version       string
	BaseURL       string
	ProxyURL      string
	HTTPClient    *http.Client
	GOOS          string
	GOARCH        string
	SkipChecksum  bool
}

// CloudflaredBinDir returns ~/.gemini-hands/bin (or GEMINI_HANDS_HOME/bin).
func CloudflaredBinDir() string {
	return filepath.Join(config.Dir(), "bin")
}

// ManagedCloudflaredPath returns the managed cloudflared binary path inside CloudflaredBinDir.
func ManagedCloudflaredPath() string {
	return filepath.Join(CloudflaredBinDir(), cloudflaredBinaryName(runtime.GOOS))
}

func cloudflaredBinaryName(goos string) string {
	if goos == "windows" {
		return "cloudflared.exe"
	}
	return "cloudflared"
}

func embeddedExtractPath(binDir string, gzData []byte, goos string) string {
	sum := sha256.Sum256(gzData)
	tag := hex.EncodeToString(sum[:])[:12]
	name := "cloudflared-embedded-" + tag
	if goos == "windows" {
		name += ".exe"
	}
	return filepath.Join(binDir, name)
}

func isRegularFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// FindCloudflared inspects available cloudflared binaries without downloading.
func FindCloudflared() CloudflaredInfo {
	if envPath := strings.TrimSpace(os.Getenv("GEMINI_HANDS_CLOUDFLARED")); envPath != "" {
		if isRegularFile(envPath) {
			return CloudflaredInfo{Path: envPath, Source: "env"}
		}
	}
	if gz := embeddedCloudflaredGzip(); len(gz) > 0 {
		return CloudflaredInfo{
			Path:    embeddedExtractPath(CloudflaredBinDir(), gz, runtime.GOOS),
			Source:  "embedded",
			Bundled: true,
		}
	}
	managed := ManagedCloudflaredPath()
	if isRegularFile(managed) {
		return CloudflaredInfo{Path: managed, Source: "managed"}
	}
	if path, err := exec.LookPath("cloudflared"); err == nil && strings.TrimSpace(path) != "" {
		return CloudflaredInfo{Path: path, Source: "path"}
	}
	return CloudflaredInfo{}
}

// EnsureCloudflared locates cloudflared or downloads and installs it when AutoDownload is enabled.
func EnsureCloudflared(ctx context.Context, opts EnsureOptions) (CloudflaredInfo, error) {
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}

	if envPath := strings.TrimSpace(os.Getenv("GEMINI_HANDS_CLOUDFLARED")); envPath != "" {
		if !isRegularFile(envPath) {
			return CloudflaredInfo{}, &config.Error{
				Msg: fmt.Sprintf("GEMINI_HANDS_CLOUDFLARED points to missing file: %s", envPath),
			}
		}
		return CloudflaredInfo{Path: envPath, Source: "env"}, nil
	}

	binDir := CloudflaredBinDir()
	if !opts.ForceDownload {
		if gz := embeddedCloudflaredGzip(); len(gz) > 0 {
			outPath, err := extractGzipBinary(gz, binDir, goos)
			if err != nil {
				return CloudflaredInfo{}, &config.Error{
					Msg: fmt.Sprintf("failed to extract bundled cloudflared: %v", err),
				}
			}
			return CloudflaredInfo{Path: outPath, Source: "embedded", Bundled: true}, nil
		}
		managed := filepath.Join(binDir, cloudflaredBinaryName(goos))
		if isRegularFile(managed) {
			return CloudflaredInfo{Path: managed, Source: "managed"}, nil
		}
		if path, err := exec.LookPath("cloudflared"); err == nil && strings.TrimSpace(path) != "" {
			return CloudflaredInfo{Path: path, Source: "path"}, nil
		}
		if !opts.AutoDownload {
			return CloudflaredInfo{}, &config.Error{
				Msg: i18n.T("err.no_cloudflared", map[string]any{"install": i18n.T("install.cloudflared", nil)}),
			}
		}
	}

	return downloadCloudflared(ctx, opts, binDir, goos, goarch)
}

func downloadCloudflared(ctx context.Context, opts EnsureOptions, binDir, goos, goarch string) (CloudflaredInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = strings.TrimSpace(os.Getenv("GEMINI_HANDS_CLOUDFLARED_VERSION"))
	}
	if version == "" {
		version = DefaultCloudflaredVersion
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("GEMINI_HANDS_CLOUDFLARED_BASE_URL")), "/")
	}
	if baseURL == "" {
		baseURL = DefaultCloudflaredBaseURL
	}

	spec, err := resolveAssetSpec(goos, goarch)
	if err != nil {
		return CloudflaredInfo{}, err
	}
	downloadURL := baseURL + "/" + version + "/" + spec.Asset
	writeStatus(opts.StatusOut, "Downloading cloudflared %s (%s/%s) from %s\n", version, goos, goarch, downloadURL)

	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return CloudflaredInfo{}, err
	}

	client := opts.HTTPClient
	if client == nil {
		proxyStr := strings.TrimSpace(opts.ProxyURL)
		if proxyStr == "" {
			proxyStr = strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROXY"))
		}
		if proxyStr != "" {
			normProxy, err := NormalizeProxyURL(proxyStr)
			if err != nil {
				return CloudflaredInfo{}, err
			}
			parsedProxy, err := url.Parse(normProxy)
			if err != nil {
				return CloudflaredInfo{}, err
			}
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.Proxy = http.ProxyURL(parsedProxy)
			client = &http.Client{Timeout: 5 * time.Minute, Transport: tr}
		} else {
			client = &http.Client{Timeout: 5 * time.Minute}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return CloudflaredInfo{}, err
	}
	req.Header.Set("User-Agent", "gemini-hands")

	resp, err := client.Do(req)
	if err != nil {
		return CloudflaredInfo{}, &config.Error{
			Msg: fmt.Sprintf("failed to download cloudflared from %s: %v", downloadURL, err),
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return CloudflaredInfo{}, &config.Error{
			Msg: fmt.Sprintf("failed to download cloudflared from %s: HTTP %d", downloadURL, resp.StatusCode),
		}
	}

	tmpAsset, err := os.CreateTemp(binDir, "cloudflared-asset-*")
	if err != nil {
		return CloudflaredInfo{}, err
	}
	tmpAssetPath := tmpAsset.Name()
	cleanupAsset := func() { _ = os.Remove(tmpAssetPath) }
	defer cleanupAsset()

	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmpAsset, hasher), io.LimitReader(resp.Body, maxCloudflaredBinaryBytes+1))
	closeErr := tmpAsset.Close()
	if err != nil {
		return CloudflaredInfo{}, &config.Error{
			Msg: fmt.Sprintf("failed while downloading cloudflared: %v", err),
		}
	}
	if closeErr != nil {
		return CloudflaredInfo{}, closeErr
	}
	if n > maxCloudflaredBinaryBytes {
		return CloudflaredInfo{}, &config.Error{
			Msg: fmt.Sprintf("downloaded cloudflared asset exceeds %d bytes", maxCloudflaredBinaryBytes),
		}
	}

	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if version == DefaultCloudflaredVersion && !opts.SkipChecksum && spec.SHA256 != "" {
		if !strings.EqualFold(gotHash, spec.SHA256) {
			return CloudflaredInfo{}, &config.Error{
				Msg: fmt.Sprintf("cloudflared SHA256 mismatch for %s: got %s, want %s", spec.Asset, gotHash, spec.SHA256),
			}
		}
	}

	destPath := filepath.Join(binDir, cloudflaredBinaryName(goos))
	tmpBin, err := os.CreateTemp(binDir, "cloudflared-bin-*")
	if err != nil {
		return CloudflaredInfo{}, err
	}
	tmpBinPath := tmpBin.Name()
	cleanupBin := func() { _ = os.Remove(tmpBinPath) }

	switch spec.Archive {
	case "tgz":
		if err := extractBinaryFromTGZ(tmpAssetPath, tmpBin, goos); err != nil {
			_ = tmpBin.Close()
			cleanupBin()
			return CloudflaredInfo{}, err
		}
	default:
		src, err := os.Open(tmpAssetPath)
		if err != nil {
			_ = tmpBin.Close()
			cleanupBin()
			return CloudflaredInfo{}, err
		}
		_, copyErr := io.Copy(tmpBin, io.LimitReader(src, maxCloudflaredBinaryBytes))
		_ = src.Close()
		if copyErr != nil {
			_ = tmpBin.Close()
			cleanupBin()
			return CloudflaredInfo{}, copyErr
		}
	}
	if err := tmpBin.Close(); err != nil {
		cleanupBin()
		return CloudflaredInfo{}, err
	}
	if err := os.Chmod(tmpBinPath, 0o755); err != nil {
		cleanupBin()
		return CloudflaredInfo{}, err
	}
	if err := os.Rename(tmpBinPath, destPath); err != nil {
		cleanupBin()
		return CloudflaredInfo{}, err
	}
	writeStatus(opts.StatusOut, "Installed cloudflared to %s\n", destPath)
	return CloudflaredInfo{Path: destPath, Source: "downloaded"}, nil
}

func resolveAssetSpec(goos, goarch string) (cloudflaredAssetSpec, error) {
	key := goos + "/" + goarch
	spec, ok := cloudflaredAssets2026120[key]
	if !ok {
		return cloudflaredAssetSpec{}, &config.Error{
			Msg: fmt.Sprintf("no cloudflared release mapping for %s; install cloudflared manually or set GEMINI_HANDS_CLOUDFLARED", key),
		}
	}
	return spec, nil
}

func extractBinaryFromTGZ(tgzPath string, dst io.Writer, goos string) error {
	f, err := os.Open(tgzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return &config.Error{Msg: fmt.Sprintf("invalid cloudflared gzip archive: %v", err)}
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	wantName := cloudflaredBinaryName(goos)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return &config.Error{Msg: fmt.Sprintf("invalid cloudflared tar archive: %v", err)}
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		if strings.HasPrefix(base, "._") {
			continue
		}
		if base != wantName && base != "cloudflared" {
			continue
		}
		n, err := io.Copy(dst, io.LimitReader(tr, maxCloudflaredBinaryBytes+1))
		if err != nil {
			return err
		}
		if n > maxCloudflaredBinaryBytes {
			return &config.Error{Msg: fmt.Sprintf("extracted cloudflared binary exceeds %d bytes", maxCloudflaredBinaryBytes)}
		}
		if n == 0 {
			return &config.Error{Msg: "extracted cloudflared binary is empty"}
		}
		return nil
	}
	return &config.Error{Msg: fmt.Sprintf("cloudflared binary not found in archive %s", tgzPath)}
}

func extractGzipBinary(gzData []byte, binDir, goos string) (string, error) {
	if len(gzData) == 0 {
		return "", errors.New("empty gzip payload")
	}
	dest := embeddedExtractPath(binDir, gzData, goos)
	if isRegularFile(dest) {
		_ = os.Chmod(dest, 0o755)
		return dest, nil
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return "", err
	}
	gz, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		return "", err
	}
	defer gz.Close()

	tmp, err := os.CreateTemp(binDir, "cloudflared-emb-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	n, err := io.Copy(tmp, io.LimitReader(gz, maxCloudflaredBinaryBytes+1))
	closeErr := tmp.Close()
	if err != nil {
		cleanup()
		return "", err
	}
	if closeErr != nil {
		cleanup()
		return "", closeErr
	}
	if n == 0 || n > maxCloudflaredBinaryBytes {
		cleanup()
		return "", fmt.Errorf("invalid embedded binary size %d", n)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		cleanup()
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		cleanup()
		return "", err
	}
	return dest, nil
}

// CloudflaredVersion runs `<binPath> --version` and returns its trimmed first line.
func CloudflaredVersion(binPath string) string {
	if strings.TrimSpace(binPath) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binPath, "--version").CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	line := strings.Split(strings.TrimSpace(string(out)), "\n")[0]
	return strings.TrimSpace(line)
}

func writeStatus(w io.Writer, format string, args ...any) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintf(w, format, args...)
}
