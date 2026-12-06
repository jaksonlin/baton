package main

import (
	"strings"
	"testing"

	"baton/internal/web"
)

func TestFormatTrayStatus(t *testing.T) {
	t.Parallel()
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
