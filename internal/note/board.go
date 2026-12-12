package note

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// BoardOptions configures static offline copy-board.html generation.
type BoardOptions struct {
	Week             string
	MaxChars         int
	OutPath          string
	ExtraRedactTerms []string
}

// BoardResult summarizes the generated zero-port offline copy board.
type BoardResult struct {
	Path       string
	WeekLabel  string
	WeekParts  int
	TopicCount int
	DraftCount int
}

type boardPayload struct {
	GeneratedAt string       `json:"generated_at"`
	WeekLabel   string       `json:"week_label"`
	MaxChars    int          `json:"max_chars"`
	WeekParts   []boardPart  `json:"week_parts"`
	Topics      []boardTopic `json:"topics"`
	Drafts      []boardDraft `json:"drafts"`
}

type boardPart struct {
	Label string `json:"label"`
	Chars int    `json:"chars"`
	Text  string `json:"text"`
}

type boardTopic struct {
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	Updated     string   `json:"updated"`
	EntryCount  int      `json:"entry_count"`
	Tags        []string `json:"tags"`
	Chars       int      `json:"chars"`
	CopyText    string   `json:"copy_text"`
	RawMarkdown string   `json:"raw_markdown"`
}

type boardDraft struct {
	FileName    string   `json:"file_name"`
	Topic       string   `json:"topic"`
	Title       string   `json:"title"`
	Date        string   `json:"date"`
	Warnings    []string `json:"warnings"`
	Chars       int      `json:"chars"`
	RawMarkdown string   `json:"raw_markdown"`
}

// BuildCopyBoard generates a self-contained, zero-server, zero-CDN offline HTML board
// for visual draft review and one-click copy-paste into Google NotebookLM.
func BuildCopyBoard(vaultDir string, opts BoardOptions) (BoardResult, error) {
	weekSpec := strings.TrimSpace(opts.Week)
	if weekSpec == "" {
		weekSpec = "current"
	}
	maxChars := opts.MaxChars
	if maxChars <= 0 {
		maxChars = 15000
	}

	bRes, err := BuildBundle(vaultDir, BundleOptions{
		Week:             weekSpec,
		MaxChars:         maxChars,
		NoFile:           true,
		ExtraRedactTerms: opts.ExtraRedactTerms,
	})
	if err != nil {
		return BoardResult{}, err
	}

	weekParts := make([]boardPart, 0, len(bRes.Parts))
	for i, p := range bRes.Parts {
		lbl := fmt.Sprintf("%s（完整）", bRes.Label)
		if len(bRes.Parts) > 1 {
			lbl = fmt.Sprintf("%s · 第 %d/%d 段", bRes.Label, i+1, len(bRes.Parts))
		}
		weekParts = append(weekParts, boardPart{
			Label: lbl,
			Chars: utf8.RuneCountInString(p),
			Text:  p,
		})
	}

	topics, err := collectBoardTopics(vaultDir, opts.ExtraRedactTerms)
	if err != nil {
		return BoardResult{}, err
	}
	draftInfos, _, err := ListDrafts(vaultDir)
	if err != nil {
		return BoardResult{}, err
	}
	drafts := make([]boardDraft, 0, len(draftInfos))
	for _, di := range draftInfos {
		raw, rErr := os.ReadFile(di.Path)
		if rErr != nil {
			continue
		}
		txt := strings.TrimSpace(string(raw))
		drafts = append(drafts, boardDraft{
			FileName:    di.FileName,
			Topic:       di.Topic,
			Title:       di.Title,
			Date:        di.Date,
			Warnings:    di.Warnings,
			Chars:       utf8.RuneCountInString(txt),
			RawMarkdown: txt,
		})
	}

	payload := boardPayload{
		GeneratedAt: time.Now().Format("2006-01-02 15:04"),
		WeekLabel:   bRes.Label,
		MaxChars:    maxChars,
		WeekParts:   weekParts,
		Topics:      topics,
		Drafts:      drafts,
	}
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return BoardResult{}, err
	}
	safeJSON := strings.ReplaceAll(string(jsonBytes), "</", `<\/`)

	outPath := strings.TrimSpace(opts.OutPath)
	if outPath == "" {
		outPath = filepath.Join(vaultDir, "_bundles", "copy-board.html")
	} else {
		outPath = ExpandHome(outPath)
	}
	htmlDoc := strings.Replace(boardHTMLTemplate, "__BOARD_JSON__", safeJSON, 1)
	if err := writeFileAtomic(outPath, []byte(htmlDoc)); err != nil {
		return BoardResult{}, err
	}
	return BoardResult{
		Path:       outPath,
		WeekLabel:  bRes.Label,
		WeekParts:  len(weekParts),
		TopicCount: len(topics),
		DraftCount: len(drafts),
	}, nil
}

func collectBoardTopics(vaultDir string, extraTerms []string) ([]boardTopic, error) {
	files, err := filepath.Glob(filepath.Join(vaultDir, "topics", "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	topics := make([]boardTopic, 0, len(files))
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fm, body, _ := ParseFrontmatterAndBody(string(raw))
		slug := NormalizeSlug(firstNonEmpty(fm.Topic, strings.TrimSuffix(filepath.Base(p), ".md")))
		title := firstNonEmpty(fm.Title, slug)
		intro, entries := ParseTopicEntries(body, slug)

		var clean strings.Builder
		fmt.Fprintf(&clean, "# %s (`%s`)\n\n", title, slug)
		if sum := extractSummaryLine(intro); sum != "" {
			fmt.Fprintf(&clean, "> %s\n\n", stripForNotebookLM(sum))
		}
		for _, e := range entries {
			if ce := stripForNotebookLM(e.Raw); ce != "" {
				clean.WriteString(ce + "\n\n")
			}
		}
		copyText := stripEntryIDComments(SanitizeForDistill(clean.String(), extraTerms))
		topics = append(topics, boardTopic{
			Slug:        slug,
			Title:       title,
			Updated:     firstNonEmpty(fm.Updated, fm.Date),
			EntryCount:  len(entries),
			Tags:        fm.Tags,
			Chars:       utf8.RuneCountInString(copyText),
			CopyText:    copyText,
			RawMarkdown: strings.TrimSpace(string(raw)),
		})
	}
	sort.SliceStable(topics, func(i, j int) bool {
		if topics[i].Updated != topics[j].Updated {
			return topics[i].Updated > topics[j].Updated
		}
		return topics[i].Slug < topics[j].Slug
	})
	return topics, nil
}

const boardHTMLTemplate = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Baton-Note 离线一键复制看板</title>
<style>
  :root { --bg:#0f172a; --card:#1e293b; --muted:#94a3b8; --text:#f1f5f9; --accent:#38bdf8; --ok:#22c55e; --warn:#f59e0b; --border:#334155; }
  body { margin:0; font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif; background:var(--bg); color:var(--text); }
  .wrap { max-width:980px; margin:0 auto; padding:24px 16px 64px; }
  h1 { margin:0 0 6px; font-size:22px; }
  .sub { color:var(--muted); font-size:13px; margin-bottom:18px; }
  .bar { display:flex; flex-wrap:wrap; gap:10px; align-items:center; margin-bottom:18px; }
  .tab { background:var(--card); color:var(--text); border:1px solid var(--border); padding:8px 14px; border-radius:8px; cursor:pointer; font-size:14px; }
  .tab.active { border-color:var(--accent); color:var(--accent); font-weight:600; }
  input[type=search] { flex:1; min-width:200px; background:var(--card); color:var(--text); border:1px solid var(--border); border-radius:8px; padding:8px 12px; font-size:14px; }
  .card { background:var(--card); border:1px solid var(--border); border-radius:10px; padding:16px; margin-bottom:14px; }
  .row { display:flex; justify-content:space-between; align-items:flex-start; gap:12px; flex-wrap:wrap; }
  .title { font-size:16px; font-weight:600; }
  .meta { color:var(--muted); font-size:12px; margin-top:4px; }
  .badge { display:inline-block; background:#0b1220; border:1px solid var(--border); border-radius:999px; padding:2px 8px; font-size:11px; margin-right:6px; color:var(--accent); }
  .badge.warn { color:var(--warn); border-color:var(--warn); }
  .btn { background:var(--accent); color:#082f49; border:0; border-radius:7px; padding:7px 14px; font-weight:600; cursor:pointer; font-size:13px; }
  .btn.sec { background:#0b1220; color:var(--text); border:1px solid var(--border); }
  .btn.copied { background:var(--ok); color:#052e16; }
  pre { background:#0b1220; border:1px solid var(--border); border-radius:8px; padding:12px; white-space:pre-wrap; word-break:break-word; font-size:12.5px; line-height:1.55; max-height:360px; overflow:auto; margin:12px 0 0; }
  .empty { color:var(--muted); padding:28px; text-align:center; border:1px dashed var(--border); border-radius:10px; }
</style>
</head>
<body>
<div class="wrap">
  <h1>Baton-Note 离线复制看板</h1>
  <div class="sub" id="summary"></div>
  <div class="bar">
    <button class="tab active" data-tab="week" id="tab-week"></button>
    <button class="tab" data-tab="topics" id="tab-topics"></button>
    <button class="tab" data-tab="drafts" id="tab-drafts"></button>
    <input type="search" id="filter" placeholder="按主题、标签或正文关键词过滤...">
  </div>
  <div id="list"></div>
</div>
<script type="application/json" id="board-data">__BOARD_JSON__</script>
<script>
const data = JSON.parse(document.getElementById('board-data').textContent);
let curTab = 'week';
document.getElementById('summary').textContent =
  '生成时间：' + data.generated_at + ' · 纯本地静态页（零端口/零网络请求）· NotebookLM 请选择「添加来源 → 复制的文本」粘贴';
document.getElementById('tab-week').textContent = '本周合集 (' + data.week_parts.length + ' 段)';
document.getElementById('tab-topics').textContent = '按主题 (' + data.topics.length + ')';
document.getElementById('tab-drafts').textContent = '待审草稿 (' + data.drafts.length + ')';

async function copyText(text, btn) {
  let ok = false;
  if (navigator.clipboard && window.isSecureContext !== false) {
    try { await navigator.clipboard.writeText(text); ok = true; } catch (e) {}
  }
  if (!ok) {
    const ta = document.createElement('textarea');
    ta.value = text; ta.style.position = 'fixed'; ta.style.opacity = '0';
    document.body.appendChild(ta); ta.select();
    try { ok = document.execCommand('copy'); } catch (e) {}
    document.body.removeChild(ta);
  }
  if (ok) {
    const orig = btn.textContent;
    btn.textContent = '已复制 ✓'; btn.classList.add('copied');
    setTimeout(() => { btn.textContent = orig; btn.classList.remove('copied'); }, 1600);
  }
}

function makeCard(title, meta, badges, bodyText, btns) {
  const c = document.createElement('div'); c.className = 'card';
  const row = document.createElement('div'); row.className = 'row';
  const left = document.createElement('div');
  const t = document.createElement('div'); t.className = 'title'; t.textContent = title; left.appendChild(t);
  const m = document.createElement('div'); m.className = 'meta'; m.textContent = meta; left.appendChild(m);
  if (badges.length) {
    const bwrap = document.createElement('div'); bwrap.style.marginTop = '6px';
    badges.forEach(b => { const s = document.createElement('span'); s.className = b.warn ? 'badge warn' : 'badge'; s.textContent = b.text; bwrap.appendChild(s); });
    left.appendChild(bwrap);
  }
  const right = document.createElement('div'); right.style.display = 'flex'; right.style.gap = '8px';
  const pre = document.createElement('pre'); pre.textContent = bodyText; pre.hidden = true;
  btns.forEach(cfg => {
    const btn = document.createElement('button'); btn.className = cfg.sec ? 'btn sec' : 'btn'; btn.textContent = cfg.label;
    btn.onclick = () => copyText(cfg.text, btn);
    right.appendChild(btn);
  });
  const tog = document.createElement('button'); tog.className = 'btn sec'; tog.textContent = '预览';
  tog.onclick = () => { pre.hidden = !pre.hidden; tog.textContent = pre.hidden ? '预览' : '收起'; };
  right.appendChild(tog);
  row.appendChild(left); row.appendChild(right); c.appendChild(row); c.appendChild(pre);
  return c;
}

function render() {
  const q = document.getElementById('filter').value.trim().toLowerCase();
  const list = document.getElementById('list'); list.innerHTML = '';
  const match = txt => !q || (txt || '').toLowerCase().includes(q);
  if (curTab === 'week') {
    data.week_parts.filter(p => match(p.label + '\n' + p.text)).forEach(p => {
      list.appendChild(makeCard(p.label, '约 ' + p.chars + ' 字符 · 分段上限 ' + data.max_chars, [], p.text, [{label:'一键复制', text:p.text}]));
    });
  } else if (curTab === 'topics') {
    data.topics.filter(t => match(t.slug + ' ' + t.title + ' ' + (t.tags||[]).join(' ') + '\n' + t.copy_text)).forEach(t => {
      const badges = (t.tags || []).map(x => ({text: x}));
      list.appendChild(makeCard(t.title + ' (' + t.slug + ')', t.entry_count + ' 条 · 更新于 ' + t.updated + ' · 约 ' + t.chars + ' 字符', badges, t.copy_text, [
        {label:'复制供 NotebookLM', text:t.copy_text},
        {label:'复制完整 MD', text:t.raw_markdown, sec:true}
      ]));
    });
  } else {
    data.drafts.filter(d => match(d.file_name + ' ' + d.title + '\n' + d.raw_markdown)).forEach(d => {
      const badges = d.warnings && d.warnings.length ? d.warnings.map(w => ({text:w, warn:true})) : [{text:'未发现敏感词/路径警告'}];
      list.appendChild(makeCard('[草稿] ' + d.title, d.file_name + ' · ' + d.date + ' · 确认无误后运行 approve', badges, d.raw_markdown, [{label:'复制草稿', text:d.raw_markdown}]));
    });
  }
  if (!list.children.length) {
    const em = document.createElement('div'); em.className = 'empty'; em.textContent = '当前视图暂无匹配条目。'; list.appendChild(em);
  }
}

document.querySelectorAll('.tab').forEach(btn => btn.onclick = () => {
  document.querySelectorAll('.tab').forEach(b => b.classList.remove('active'));
  btn.classList.add('active'); curTab = btn.dataset.tab; render();
});
document.getElementById('filter').oninput = render;
render();
</script>
</body>
</html>
`
