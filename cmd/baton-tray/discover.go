package main

import (
	"fmt"
	"strings"

	"baton/internal/collector"
	"baton/internal/web"
)

func consoleURLForStatus(base string, st web.SyncStatus) string {
	if st.Status == "unconfigured" {
		return base + "/#setup"
	}
	return base
}

func formatTraySourcesLine(st web.SyncStatus) string {
	if st.Status == "unconfigured" {
		return "尚未连接服务器 (请先完成配对)"
	}
	if len(st.ActiveSources) == 0 {
		return "未探测到 AI 工具 (点下方探测)"
	}
	joined := strings.Join(st.ActiveSources, ", ")
	if len([]rune(joined)) > 34 {
		r := []rune(joined)
		joined = string(r[:31]) + "..."
	}
	return fmt.Sprintf("已探测工具: %d 个 (%s)", len(st.ActiveSources), joined)
}

func formatTrayModeLine(st web.SyncStatus) string {
	if st.Status == "unconfigured" {
		return "模式: 未初始化 (点击配对或启用私有模式)"
	}
	if st.Mode == "readonly-private" {
		if st.RemoteReadEnabled {
			return "模式: 私有防外发 (云端只读)"
		}
		return "模式: 私有防外发 (纯离线)"
	}
	return "模式: 读写同步"
}

func formatTrayUpdateLine(st web.SyncStatus) string {
	if !st.UpdateAvailable || strings.TrimSpace(st.LatestVersion) == "" {
		return ""
	}
	return fmt.Sprintf("⬆ 发现新版本 %s (点击更新...)", st.LatestVersion)
}

func formatTrayTooltip(st web.SyncStatus) string {
	base := formatTrayStatus(st)
	prefix := "Baton — "
	if st.Mode == "readonly-private" {
		prefix = "Baton [私有防外发] — "
	}
	suffix := ""
	if st.UpdateAvailable && strings.TrimSpace(st.LatestVersion) != "" {
		suffix = " (有新版本)"
	}
	if len(st.ActiveSources) > 0 {
		return fmt.Sprintf("%s%s · %d个工具%s", prefix, base, len(st.ActiveSources), suffix)
	}
	return prefix + base + suffix
}

func formatDiscoveryDialog(rep collector.DiscoveryReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Baton 本机自动探测结果（已发现 %d 个工具）：\n", rep.FoundCount)
	if rep.AutoDiscoverWSL {
		if len(rep.WSLDistros) > 0 {
			fmt.Fprintf(&b, "运行中 WSL: %s\n", strings.Join(rep.WSLDistros, ", "))
		} else {
			b.WriteString("运行中 WSL: 暂无\n")
		}
	}
	b.WriteString("\n")

	for _, s := range rep.Sources {
		marker := "[ ]"
		if s.Found && s.Enabled {
			marker = "[✓]"
		} else if s.Found && !s.Enabled {
			marker = "[×]"
		}
		stateTag := ""
		if !s.Enabled {
			stateTag = " [已停用]"
		}
		if s.Found {
			fmt.Fprintf(&b, "%s %s (%s)%s\n", marker, s.DisplayName, s.Name, stateTag)
			limit := len(s.Dirs)
			if limit > 2 {
				limit = 2
			}
			for i := 0; i < limit; i++ {
				fmt.Fprintf(&b, "    • %s\n", s.Dirs[i])
			}
			if len(s.Dirs) > 2 {
				fmt.Fprintf(&b, "    • ... 共 %d 个目录\n", len(s.Dirs))
			}
		} else {
			fmt.Fprintf(&b, "%s %s (%s)%s — 未发现 (%s)\n", marker, s.DisplayName, s.Name, stateTag, s.Hint)
		}
	}

	b.WriteString("\n是否打开本地控制台查看详情、调整开关或添加自定义目录？")
	return b.String()
}
