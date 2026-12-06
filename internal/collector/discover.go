package collector

import "time"

// DiscoveredSource describes one AI tool adapter's enablement, found directories, and configuration state.
type DiscoveredSource struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Enabled     bool     `json:"enabled"`
	Found       bool     `json:"found"`
	Dirs        []string `json:"dirs"`
	ExtraDirs   []string `json:"extra_dirs,omitempty"`
	Hint        string   `json:"hint"`
}

// DiscoveryReport summarizes local + WSL AI tool discovery results across all built-in Sources.
type DiscoveryReport struct {
	ScannedAt       time.Time          `json:"scanned_at"`
	ConfigPath      string             `json:"config_path,omitempty"`
	AutoDiscoverWSL bool               `json:"auto_discover_wsl"`
	WSLDistros      []string           `json:"wsl_distros,omitempty"`
	Sources         []DiscoveredSource `json:"sources"`
	FoundCount      int                `json:"found_count"`
}

// SourceMeta returns a user-friendly display name and default directory hint for a built-in source.
func SourceMeta(name string) (displayName, hint string) {
	switch name {
	case "antigravity":
		return "Antigravity", "~/.gemini/antigravity"
	case "cursor":
		return "Cursor", "~/.cursor/projects"
	case "zcode":
		return "智谱 ZCode", "~/.zcode (cli/db/db.sqlite)"
	case "minimax":
		return "MiniMax Agent", "~/.minimax (v2/sqlite/runtime-state.sqlite)"
	case "kimi":
		return "Kimi Code", "~/.kimi-code (sessions/.../wire.jsonl)"
	case "dsh":
		return "DeepSeek Harness", "~/.dsh (storages/session_projcache)"
	case "claude":
		return "Claude 兼容 CLI", "$CLAUDE_CONFIG_DIR / ~/.claude / ~/.claude-*"
	default:
		return name, ""
	}
}

// DiscoverAll scans every built-in Source under opts and returns a structured DiscoveryReport.
func DiscoverAll(opts Options, enabledFn func(name string) bool) DiscoveryReport {
	sources := DefaultSources()
	rep := DiscoveryReport{
		ScannedAt:  time.Now().UTC(),
		WSLDistros: append([]string(nil), opts.WSLDistros...),
		Sources:    make([]DiscoveredSource, 0, len(sources)),
	}
	for _, src := range sources {
		name := src.Name()
		displayName, hint := SourceMeta(name)
		enabled := enabledFn == nil || enabledFn(name)
		dirs := src.DiscoverDirs(opts)
		if dirs == nil {
			dirs = []string{}
		}
		var extras []string
		if len(opts.ExtraDirs[name]) > 0 {
			extras = append([]string(nil), opts.ExtraDirs[name]...)
		}
		found := len(dirs) > 0
		if found {
			rep.FoundCount++
		}
		rep.Sources = append(rep.Sources, DiscoveredSource{
			Name:        name,
			DisplayName: displayName,
			Enabled:     enabled,
			Found:       found,
			Dirs:        dirs,
			ExtraDirs:   extras,
			Hint:        hint,
		})
	}
	return rep
}
