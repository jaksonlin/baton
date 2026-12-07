package rpc

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	OpUpdateCheck = "update.check"
	OpUpdateChunk = "update.chunk"

	// DefaultUpdateChunkBytes sets the client preferred chunk size (256 KiB raw; ~70-100 KiB gzipped).
	DefaultUpdateChunkBytes = 256 << 10
	// MaxUpdateChunkBytes caps raw payload bytes per encrypted chunk RPC (~1.78 MiB outer envelope).
	MaxUpdateChunkBytes = 1 << 20
)

// ReleaseArtifact describes one downloadable release binary hosted by baton serve.
type ReleaseArtifact struct {
	Target    string `json:"target"`
	Filename  string `json:"filename"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Notes     string `json:"notes,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ReleaseManifest mirrors <releases_dir>/manifest.json written at release publish time.
type ReleaseManifest struct {
	Version     string                     `json:"version"`
	Notes       string                     `json:"notes,omitempty"`
	PublishedAt string                     `json:"published_at,omitempty"`
	Artifacts   map[string]ReleaseArtifact `json:"artifacts"`
}

// UpdateCheckResponse reports the active server-hosted release manifest.
type UpdateCheckResponse struct {
	Available   bool                       `json:"available"`
	Version     string                     `json:"version,omitempty"`
	Notes       string                     `json:"notes,omitempty"`
	PublishedAt string                     `json:"published_at,omitempty"`
	Artifacts   map[string]ReleaseArtifact `json:"artifacts,omitempty"`
}

// UpdateChunkRequest asks for a bounded byte range of a signed release target.
type UpdateChunkRequest struct {
	Target     string `json:"target"`
	Offset     int64  `json:"offset"`
	Limit      int    `json:"limit,omitempty"`
	AcceptGzip bool   `json:"accept_gzip,omitempty"`
}

// UpdateChunkResponse returns one encrypted chunk plus total expected size and SHA-256.
type UpdateChunkResponse struct {
	Target   string `json:"target"`
	Offset   int64  `json:"offset"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	EOF      bool   `json:"eof"`
	RawLen   int    `json:"raw_len,omitempty"`
	Encoding string `json:"encoding,omitempty"`
	Data     []byte `json:"data"`
}

// SetReleasesDir configures the directory containing manifest.json and release binaries.
func (s *Server) SetReleasesDir(dir string) {
	s.releasesDir = strings.TrimSpace(dir)
}

func loadReleaseManifest(dir string) (ReleaseManifest, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ReleaseManifest{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return ReleaseManifest{}, err
	}
	var m ReleaseManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return ReleaseManifest{}, fmt.Errorf("parse release manifest: %w", err)
	}
	if len(m.Artifacts) == 0 {
		m.Artifacts = map[string]ReleaseArtifact{}
		return m, nil
	}

	cleaned := make(map[string]ReleaseArtifact, len(m.Artifacts))
	for target, art := range m.Artifacts {
		fname := strings.TrimSpace(art.Filename)
		if fname == "" || strings.ContainsAny(fname, "/\\") || filepath.Base(fname) != fname || fname == "." || fname == ".." {
			return ReleaseManifest{}, fmt.Errorf("invalid release artifact filename %q for target %q", art.Filename, target)
		}
		full := filepath.Join(dir, fname)
		st, err := os.Stat(full)
		if err != nil {
			return ReleaseManifest{}, fmt.Errorf("missing release artifact %q: %w", fname, err)
		}
		if st.IsDir() || !st.Mode().IsRegular() {
			return ReleaseManifest{}, fmt.Errorf("release artifact %q must be a regular file", fname)
		}
		if strings.TrimSpace(art.Target) == "" {
			art.Target = target
		}
		if strings.TrimSpace(art.Version) == "" {
			art.Version = strings.TrimSpace(m.Version)
		}
		if art.Size <= 0 {
			art.Size = st.Size()
		} else if art.Size != st.Size() {
			return ReleaseManifest{}, fmt.Errorf("release artifact %q size mismatch: manifest=%d actual=%d", fname, art.Size, st.Size())
		}
		art.Filename = fname
		cleaned[target] = art
	}
	m.Artifacts = cleaned
	return m, nil
}

func (s *Server) opUpdateCheck() (UpdateCheckResponse, error) {
	if strings.TrimSpace(s.releasesDir) == "" {
		return UpdateCheckResponse{Available: false}, nil
	}
	m, err := loadReleaseManifest(s.releasesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return UpdateCheckResponse{Available: false}, nil
		}
		return UpdateCheckResponse{}, err
	}
	return UpdateCheckResponse{
		Available:   len(m.Artifacts) > 0,
		Version:     m.Version,
		Notes:       m.Notes,
		PublishedAt: m.PublishedAt,
		Artifacts:   m.Artifacts,
	}, nil
}

func (s *Server) opUpdateChunk(body json.RawMessage) (UpdateChunkResponse, error) {
	if strings.TrimSpace(s.releasesDir) == "" {
		return UpdateChunkResponse{}, fmt.Errorf("releases directory is not configured on server")
	}
	var in UpdateChunkRequest
	if err := decodeBody(body, &in); err != nil {
		return UpdateChunkResponse{}, err
	}
	target := strings.TrimSpace(in.Target)
	if target == "" {
		return UpdateChunkResponse{}, fmt.Errorf("target is required")
	}
	m, err := loadReleaseManifest(s.releasesDir)
	if err != nil {
		return UpdateChunkResponse{}, err
	}
	art, ok := m.Artifacts[target]
	if !ok {
		return UpdateChunkResponse{}, fmt.Errorf("unknown release target %q", target)
	}
	if in.Offset < 0 || in.Offset > art.Size {
		return UpdateChunkResponse{}, fmt.Errorf("invalid chunk offset %d (size=%d)", in.Offset, art.Size)
	}
	limit := in.Limit
	if limit <= 0 || limit > MaxUpdateChunkBytes {
		limit = MaxUpdateChunkBytes
	}

	rem := art.Size - in.Offset
	if rem == 0 {
		return UpdateChunkResponse{
			Target: art.Target,
			Offset: in.Offset,
			Size:   art.Size,
			SHA256: art.SHA256,
			EOF:    true,
			Data:   []byte{},
		}, nil
	}

	want := limit
	if int64(want) > rem {
		want = int(rem)
	}
	f, err := os.Open(filepath.Join(s.releasesDir, art.Filename))
	if err != nil {
		return UpdateChunkResponse{}, err
	}
	defer f.Close()

	buf := make([]byte, want)
	n, err := f.ReadAt(buf, in.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return UpdateChunkResponse{}, err
	}
	if n == 0 && rem > 0 {
		return UpdateChunkResponse{}, fmt.Errorf("unexpected EOF reading %s at %d", art.Filename, in.Offset)
	}
	buf = buf[:n]
	rawLen := n
	outData := buf
	encoding := ""
	if in.AcceptGzip && rawLen > 0 {
		if gz, gzErr := compressGzip(buf); gzErr == nil && len(gz) < rawLen {
			outData = gz
			encoding = "gzip"
		}
	}
	return UpdateChunkResponse{
		Target:   art.Target,
		Offset:   in.Offset,
		Size:     art.Size,
		SHA256:   art.SHA256,
		EOF:      in.Offset+int64(rawLen) >= art.Size,
		RawLen:   rawLen,
		Encoding: encoding,
		Data:     outData,
	}, nil
}

func compressGzip(src []byte) ([]byte, error) {
	var cb bytes.Buffer
	gw, err := gzip.NewWriterLevel(&cb, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(src); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return cb.Bytes(), nil
}

// CheckUpdate queries the paired Baton server manifest over read-only encrypted RPC.
func (c *Client) CheckUpdate(ctx context.Context) (UpdateCheckResponse, error) {
	var out UpdateCheckResponse
	err := c.Call(ctx, OpUpdateCheck, struct{}{}, &out)
	return out, err
}

// FetchUpdateChunk downloads a verified byte slice of target binary over encrypted RPC.
func (c *Client) FetchUpdateChunk(ctx context.Context, req UpdateChunkRequest) (UpdateChunkResponse, error) {
	var out UpdateChunkResponse
	err := c.Call(ctx, OpUpdateChunk, req, &out)
	return out, err
}
