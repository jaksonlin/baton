package main

import (
	"strings"
	"testing"

	"baton/internal/collector"
	"baton/internal/web"
)

func TestFormatTrayStatus(t *testing.T) {
	t.Parallel()
	if s := formatTrayStatus(web.SyncStatus{Updating: true, UpdateProgress: 42}); !strings.Contains(s, "42%") {
		t.Fatalf("unexpected updating status: %s", s)
	}
	if s := formatTrayStatus(web.SyncStatus{Syncing: true}); !strings.Contains(s, "同步中") {
		t.Fatalf("unexpected syncing status: %s", s)
	}
	if s := formatTrayStatus(web.SyncStatus{LastError: "dial timeout"}); !strings.Contains(s, "离线") {
		t.Fatalf("unexpected offline status: %s", s)
	}
	if s := formatTrayStatus(web.SyncStatus{LastSyncAt: "2026-12-06T00:00:00Z", LastInserted: 3}); !strings.Contains(s, "3") {
		t.Fatalf("unexpected synced status: %s", s)
	}
}

func TestTrayDiscoveryFormatting(t *testing.T) {
	t.Parallel()

	if line := formatTrayModeLine(web.SyncStatus{Mode: "readonly-private", RemoteReadEnabled: false}); !strings.Contains(line, "纯离线") {
		t.Fatalf("unexpected offline private mode line: %s", line)
	}
	if line := formatTrayModeLine(web.SyncStatus{Mode: "readonly-private", RemoteReadEnabled: true}); !strings.Contains(line, "云端只读") {
		t.Fatalf("unexpected readonly remote mode line: %s", line)
	}
	if tip := formatTrayTooltip(web.SyncStatus{Mode: "readonly-private", TotalPushed: 2, LastSyncAt: "2026-12-06T00:00:00Z"}); !strings.Contains(tip, "[私有防外发]") {
		t.Fatalf("unexpected readonly tooltip: %s", tip)
	}
	if line := formatTrayUpdateLine(web.SyncStatus{UpdateAvailable: true, LatestVersion: "20261206-v2"}); !strings.Contains(line, "20261206-v2") {
		t.Fatalf("unexpected update menu line: %s", line)
	}
	if tip := formatTrayTooltip(web.SyncStatus{UpdateAvailable: true, LatestVersion: "20261206-v2", LastSyncAt: "2026-12-06T00:00:00Z"}); !strings.Contains(tip, "有新版本") {
		t.Fatalf("expected update hint in tooltip: %s", tip)
	}
	if line := formatTraySourcesLine(web.SyncStatus{Status: "unconfigured"}); !strings.Contains(line, "配对") {
		t.Fatalf("unexpected unconfigured sources line: %s", line)
	}
	if s := formatTrayStatus(web.SyncStatus{Status: "unconfigured"}); !strings.Contains(s, "待配对") {
		t.Fatalf("unexpected unconfigured status: %s", s)
	}
	if u := consoleURLForStatus("http://127.0.0.1:7788", web.SyncStatus{Status: "unconfigured"}); u != "http://127.0.0.1:7788/#setup" {
		t.Fatalf("unexpected unconfigured console URL: %s", u)
	}
	if line := formatTraySourcesLine(web.SyncStatus{}); !strings.Contains(line, "未探测到 AI 工具") {
		t.Fatalf("unexpected empty sources line: %s", line)
	}
	stMany := web.SyncStatus{
		LastSyncAt:    "2026-12-06T12:00:00Z",
		TotalPushed:   5,
		ActiveSources: []string{"antigravity", "cursor", "zcode", "minimax", "kimi", "dsh", "claude"},
	}
	if line := formatTraySourcesLine(stMany); !strings.Contains(line, "7 个") || !strings.Contains(line, "...") {
		t.Fatalf("expected truncated summary for 7 tools, got: %s", line)
	}
	if tip := formatTrayTooltip(stMany); !strings.Contains(tip, "7个工具") {
		t.Fatalf("unexpected tooltip: %s", tip)
	}

	rep := collector.DiscoveryReport{
		AutoDiscoverWSL: true,
		WSLDistros:      []string{"Ubuntu-26.04"},
		FoundCount:      2,
		Sources: []collector.DiscoveredSource{
			{
				Name:        "zcode",
				DisplayName: "智谱 ZCode",
				Enabled:     true,
				Found:       true,
				Dirs:        []string{`C:\Users\alice\.zcode`},
			},
			{
				Name:        "kimi",
				DisplayName: "Kimi Code",
				Enabled:     false,
				Found:       true,
				Dirs:        []string{`C:\Users\alice\.kimi-code`},
			},
			{
				Name:        "dsh",
				DisplayName: "DeepSeek Harness",
				Enabled:     true,
				Found:       false,
				Hint:        "~/.dsh",
			},
		},
	}
	msg := formatDiscoveryDialog(rep)
	for _, want := range []string{
		"已发现 2 个工具",
		"Ubuntu-26.04",
		"[✓] 智谱 ZCode (zcode)",
		"[×] Kimi Code (kimi) [已停用]",
		"[ ] DeepSeek Harness (dsh) — 未发现 (~/.dsh)",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("dialog missing %q:\n%s", want, msg)
		}
	}
}
