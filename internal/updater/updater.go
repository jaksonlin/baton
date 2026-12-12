package updater

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"baton/internal/rpc"
)

// KnownReleaseFiles maps standard cross-compiled binary filenames to RPC manifest target IDs.
var KnownReleaseFiles = map[string]string{
	"baton-windows-amd64.exe":      "baton-windows-amd64",
	"baton-tray-windows-amd64.exe": "baton-tray-windows-amd64",
	"baton-linux-amd64":            "baton-linux-amd64",
	"baton-linux-arm64":            "baton-linux-arm64",
	"baton-darwin-arm64":           "baton-darwin-arm64",
	"baton-darwin-amd64":           "baton-darwin-amd64",
}

// CheckResult describes whether the current running binary should offer an upgrade.
type CheckResult struct {
	Available      bool                `json:"available"`
	CurrentVersion string              `json:"current_version,omitempty"`
	LatestVersion  string              `json:"latest_version,omitempty"`
	Notes          string              `json:"notes,omitempty"`
	PublishedAt    string              `json:"published_at,omitempty"`
	Target         string              `json:"target,omitempty"`
	Artifact       rpc.ReleaseArtifact `json:"artifact,omitempty"`
}

// TargetName formats the canonical OS/arch artifact lookup key for a Baton binary.
func TargetName(binaryName, goos, goarch string) string {
	return fmt.Sprintf("%s-%s-%s", strings.TrimSpace(binaryName), strings.TrimSpace(goos), strings.TrimSpace(goarch))
}

// CurrentExePath returns the canonical path to the running executable (resolving symlinks when possible).
func CurrentExePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		return resolved, nil
	}
	return filepath.Clean(exe), nil
}

// FileSHA256 computes the lowercase hex SHA-256 digest and byte size of path.
func FileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Evaluate compares a server manifest against the local running version & binary SHA-256.
func Evaluate(manifest rpc.UpdateCheckResponse, currentVersion, selfSHA256, target string) CheckResult {
	res := CheckResult{
		CurrentVersion: strings.TrimSpace(currentVersion),
		Target:         strings.TrimSpace(target),
	}
	if !manifest.Available {
		return res
	}
	art, ok := manifest.Artifacts[res.Target]
	if !ok || strings.TrimSpace(art.SHA256) == "" || art.Size <= 0 {
		return res
	}
	latestVer := strings.TrimSpace(art.Version)
	if latestVer == "" {
		latestVer = strings.TrimSpace(manifest.Version)
	}
	notes := strings.TrimSpace(art.Notes)
	if notes == "" {
		notes = strings.TrimSpace(manifest.Notes)
	}
	res.LatestVersion = latestVer
	res.Notes = notes
	res.PublishedAt = strings.TrimSpace(manifest.PublishedAt)

	if selfSHA256 != "" && strings.EqualFold(strings.TrimSpace(selfSHA256), strings.TrimSpace(art.SHA256)) {
		return res
	}
	if res.CurrentVersion != "" && res.CurrentVersion != "dev" && latestVer != "" && res.CurrentVersion == latestVer {
		return res
	}
	if isCurrentNewer(res.CurrentVersion, latestVer) {
		return res
	}

	res.Available = true
	res.Artifact = art
	return res
}

// DownloadToTemp streams all chunks for art over encrypted RPC into destDir and verifies size & SHA-256.
func DownloadToTemp(
	ctx context.Context,
	backend rpc.Backend,
	art rpc.ReleaseArtifact,
	destDir string,
	onProgress func(done, total int64),
) (string, error) {
	if backend == nil {
		return "", fmt.Errorf("backend is required for update download")
	}
	if strings.TrimSpace(art.Target) == "" || art.Size <= 0 || strings.TrimSpace(art.SHA256) == "" {
		return "", fmt.Errorf("incomplete release artifact metadata for %q", art.Target)
	}

	f, err := os.CreateTemp(destDir, ".baton-update-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp update file: %w", err)
	}
	tmpPath := f.Name()
	success := false
	defer func() {
		if !success {
			_ = f.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk, err := fetchChunkWithRetry(ctx, backend, rpc.UpdateChunkRequest{
			Target:     art.Target,
			Offset:     offset,
			Limit:      rpc.DefaultUpdateChunkBytes,
			AcceptGzip: true,
		}, 4)
		if err != nil {
			return "", err
		}
		rawData, err := decodeChunkData(chunk)
		if err != nil {
			return "", err
		}
		if len(rawData) > 0 {
			if offset+int64(len(rawData)) > art.Size {
				return "", fmt.Errorf("downloaded bytes (%d) exceed declared size (%d)", offset+int64(len(rawData)), art.Size)
			}
			if _, err := f.Write(rawData); err != nil {
				return "", fmt.Errorf("write update chunk: %w", err)
			}
			_, _ = h.Write(rawData)
			offset += int64(len(rawData))
			if onProgress != nil {
				onProgress(offset, art.Size)
			}
		} else if !chunk.EOF {
			return "", fmt.Errorf("empty non-EOF update chunk at offset %d", offset)
		}
		if chunk.EOF || offset >= art.Size {
			break
		}
	}

	if offset != art.Size {
		return "", fmt.Errorf("truncated update download: got %d bytes, want %d", offset, art.Size)
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, strings.TrimSpace(art.SHA256)) {
		return "", fmt.Errorf("update SHA-256 mismatch: got %s, want %s", gotSHA, art.SHA256)
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return "", fmt.Errorf("chmod update binary: %w", err)
		}
	}
	success = true
	return tmpPath, nil
}

func fetchChunkWithRetry(ctx context.Context, backend rpc.Backend, req rpc.UpdateChunkRequest, maxAttempts int) (rpc.UpdateChunkResponse, error) {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	backoffs := []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond, 3000 * time.Millisecond}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		chunk, err := backend.FetchUpdateChunk(ctx, req)
		if err == nil {
			return chunk, nil
		}
		lastErr = err
		if ctx.Err() != nil || errors.Is(err, rpc.ErrReadOnlyClient) || attempt == maxAttempts-1 {
			break
		}
		wait := backoffs[len(backoffs)-1]
		if attempt < len(backoffs) {
			wait = backoffs[attempt]
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return rpc.UpdateChunkResponse{}, ctx.Err()
		case <-timer.C:
		}
	}
	return rpc.UpdateChunkResponse{}, lastErr
}

func decodeChunkData(chunk rpc.UpdateChunkResponse) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(chunk.Encoding)) {
	case "":
		return chunk.Data, nil
	case "gzip":
		gr, err := gzip.NewReader(bytes.NewReader(chunk.Data))
		if err != nil {
			return nil, fmt.Errorf("open gzip update chunk: %w", err)
		}
		defer gr.Close()
		raw, err := io.ReadAll(io.LimitReader(gr, int64(rpc.MaxUpdateChunkBytes)+1024))
		if err != nil {
			return nil, fmt.Errorf("decompress update chunk: %w", err)
		}
		if len(raw) > rpc.MaxUpdateChunkBytes {
			return nil, fmt.Errorf("decompressed update chunk exceeds %d bytes", rpc.MaxUpdateChunkBytes)
		}
		if chunk.RawLen > 0 && len(raw) != chunk.RawLen {
			return nil, fmt.Errorf("decompressed chunk size mismatch: got %d, want %d", len(raw), chunk.RawLen)
		}
		return raw, nil
	default:
		return nil, fmt.Errorf("unsupported update chunk encoding %q", chunk.Encoding)
	}
}

// ReplaceBinary atomically swaps tmpPath into targetExePath, renaming aside running Windows binaries to .old.
func ReplaceBinary(tmpPath, targetExePath string) error {
	if runtime.GOOS == "windows" {
		oldPath := targetExePath + ".old"
		_ = os.Remove(oldPath)
		if _, err := os.Stat(targetExePath); err == nil {
			if err := os.Rename(targetExePath, oldPath); err != nil {
				return fmt.Errorf("move active binary aside: %w", err)
			}
			if err := os.Rename(tmpPath, targetExePath); err != nil {
				_ = os.Rename(oldPath, targetExePath)
				return fmt.Errorf("install updated binary: %w", err)
			}
			return nil
		}
	}
	if err := os.Rename(tmpPath, targetExePath); err != nil {
		return fmt.Errorf("replace binary: %w", err)
	}
	return nil
}

// ApplySelfUpdate downloads, verifies, and swaps the running executable plus any sibling Windows binary.
func ApplySelfUpdate(
	ctx context.Context,
	backend rpc.Backend,
	manifest rpc.UpdateCheckResponse,
	binaryName, exePath string,
	onProgress func(pct int),
) (rpc.ReleaseArtifact, bool, error) {
	if strings.TrimSpace(exePath) == "" {
		return rpc.ReleaseArtifact{}, false, fmt.Errorf("cannot locate running executable path")
	}
	target := TargetName(binaryName, runtime.GOOS, runtime.GOARCH)
	art, ok := manifest.Artifacts[target]
	if !ok {
		return rpc.ReleaseArtifact{}, false, fmt.Errorf("manifest has no artifact for %s", target)
	}
	if strings.TrimSpace(art.Target) == "" {
		art.Target = target
	}

	destDir := filepath.Dir(exePath)
	tmpPath, err := DownloadToTemp(ctx, backend, art, destDir, func(done, total int64) {
		if onProgress != nil && total > 0 {
			pct := int((done * 95) / total)
			onProgress(pct)
		}
	})
	if err != nil {
		return rpc.ReleaseArtifact{}, false, err
	}
	if err := ReplaceBinary(tmpPath, exePath); err != nil {
		_ = os.Remove(tmpPath)
		return rpc.ReleaseArtifact{}, false, err
	}

	siblingUpdated := updateSiblingBinary(ctx, backend, manifest, binaryName, destDir)
	if onProgress != nil {
		onProgress(100)
	}
	return art, siblingUpdated, nil
}

func updateSiblingBinary(ctx context.Context, backend rpc.Backend, manifest rpc.UpdateCheckResponse, binaryName, dir string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	var sibName, sibFile string
	switch strings.TrimSpace(binaryName) {
	case "baton-tray":
		sibName = "baton"
		sibFile = "baton.exe"
	case "baton":
		sibName = "baton-tray"
		sibFile = "baton-tray.exe"
	default:
		return false
	}
	sibPath := filepath.Join(dir, sibFile)
	st, err := os.Stat(sibPath)
	if err != nil || st.IsDir() {
		return false
	}
	sibTarget := TargetName(sibName, runtime.GOOS, runtime.GOARCH)
	sibArt, ok := manifest.Artifacts[sibTarget]
	if !ok || strings.TrimSpace(sibArt.SHA256) == "" || sibArt.Size <= 0 {
		return false
	}
	if curSHA, _, err := FileSHA256(sibPath); err == nil && strings.EqualFold(curSHA, sibArt.SHA256) {
		return false
	}
	if strings.TrimSpace(sibArt.Target) == "" {
		sibArt.Target = sibTarget
	}
	tmp, err := DownloadToTemp(ctx, backend, sibArt, dir, nil)
	if err != nil {
		return false
	}
	if err := ReplaceBinary(tmp, sibPath); err != nil {
		_ = os.Remove(tmp)
		return false
	}
	return true
}

// CleanupOldBinary best-effort deletes leftover .old executables from a prior Windows self-update.
func CleanupOldBinary(exePath string) {
	exePath = strings.TrimSpace(exePath)
	if exePath != "" {
		_ = os.Remove(exePath + ".old")
		dir := filepath.Dir(exePath)
		_ = os.Remove(filepath.Join(dir, "baton.exe.old"))
		_ = os.Remove(filepath.Join(dir, "baton-tray.exe.old"))
	}
}

// GenerateManifest scans dir for standard Baton artifacts, hashes each file, and atomically writes manifest.json.
func GenerateManifest(dir, version, notes string) (rpc.ReleaseManifest, error) {
	dir = strings.TrimSpace(dir)
	version = strings.TrimSpace(version)
	notes = strings.TrimSpace(notes)
	if dir == "" {
		return rpc.ReleaseManifest{}, fmt.Errorf("release directory is required")
	}
	if version == "" {
		return rpc.ReleaseManifest{}, fmt.Errorf("release version is required")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	names := make([]string, 0, len(KnownReleaseFiles))
	for fn := range KnownReleaseFiles {
		names = append(names, fn)
	}
	sort.Strings(names)

	artifacts := make(map[string]rpc.ReleaseArtifact)
	for _, fn := range names {
		target := KnownReleaseFiles[fn]
		full := filepath.Join(dir, fn)
		st, err := os.Stat(full)
		if err != nil || st.IsDir() || !st.Mode().IsRegular() {
			continue
		}
		sum, size, err := FileSHA256(full)
		if err != nil {
			return rpc.ReleaseManifest{}, fmt.Errorf("hash %s: %w", fn, err)
		}
		artifacts[target] = rpc.ReleaseArtifact{
			Target:    target,
			Filename:  fn,
			Version:   version,
			SHA256:    sum,
			Size:      size,
			Notes:     notes,
			UpdatedAt: now,
		}
	}
	if len(artifacts) == 0 {
		return rpc.ReleaseManifest{}, fmt.Errorf("no known release binaries found in %s", dir)
	}

	m := rpc.ReleaseManifest{
		Version:     version,
		Notes:       notes,
		PublishedAt: now,
		Artifacts:   artifacts,
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return rpc.ReleaseManifest{}, err
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dir, ".manifest-*.json.tmp")
	if err != nil {
		return rpc.ReleaseManifest{}, err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return rpc.ReleaseManifest{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return rpc.ReleaseManifest{}, err
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	if err := os.Rename(tmpPath, manifestPath); err != nil {
		_ = os.Remove(tmpPath)
		return rpc.ReleaseManifest{}, err
	}
	return m, nil
}
