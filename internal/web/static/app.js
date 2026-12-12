const state = {
  devices: [],
  tasks: [],
  projects: [],
  taskMetrics: {},
  overviewMode: "project",
  selectedTaskId: "",
  memories: [],
  probedPubKey: "",
};

function esc(s) {
  return String(s ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
}

function toast(msg) {
  const el = document.getElementById("toast");
  el.textContent = msg;
  el.hidden = false;
  clearTimeout(toast._t);
  toast._t = setTimeout(() => { el.hidden = true; }, 2400);
}

async function api(url, opts = {}) {
  const res = await fetch(url, {
    headers: { "Content-Type": "application/json" },
    ...opts,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  return data;
}

function switchPage(page) {
  document.querySelectorAll("#nav-tabs button").forEach((b) => {
    b.classList.toggle("active", b.dataset.page === page);
  });
  document.querySelectorAll(".page").forEach((p) => {
    p.classList.toggle("active", p.id === `page-${page}`);
  });
  if (page === "overview") loadOverview();
  if (page === "memories") loadMemories();
  if (page === "devices") loadDevicesPage();
}

document.getElementById("nav-tabs").addEventListener("click", (e) => {
  if (e.target.dataset.page) switchPage(e.target.dataset.page);
});

async function refreshStatus() {
  try {
    const st = await api("/api/status");
    const dot = document.getElementById("sync-dot");
    const txt = document.getElementById("sync-status-text");
    const modeBadge = document.getElementById("mode-badge");
    const wsl = document.getElementById("wsl-badge");
    const setupTab = document.getElementById("nav-setup-tab");

    if (st.status === "unconfigured") {
      dot.className = "dot warn";
      txt.textContent = "待配对";
      if (setupTab) setupTab.hidden = false;
    } else {
      if (setupTab) setupTab.hidden = true;
      if (st.status === "ui-only") {
        dot.className = "dot warn";
        txt.textContent = "仅控制台模式";
      } else if (st.syncing) {
        dot.className = "dot warn";
        txt.textContent = "同步中...";
      } else if (st.last_error) {
        dot.className = "dot err";
        txt.textContent = `离线重试: ${st.last_error}`;
      } else {
        dot.className = "dot ok";
        txt.textContent = st.last_sync_at
          ? `已同步 (累计推送 ${st.total_pushed})`
          : "就绪";
      }
    }
    if (modeBadge) {
      if (st.status === "unconfigured") {
        modeBadge.hidden = true;
      } else if (st.mode === "readonly-private") {
        modeBadge.hidden = false;
        modeBadge.className = "badge paused clickable";
        modeBadge.textContent = st.remote_read_enabled ? "私有防外发 (云端只读)" : "私有防外发 (纯离线)";
      } else {
        modeBadge.hidden = false;
        modeBadge.className = "badge active clickable";
        modeBadge.textContent = "读写同步";
      }
    }
    if (st.wsl_distros && st.wsl_distros.length > 0) {
      wsl.hidden = false;
      wsl.textContent = `WSL: ${st.wsl_distros.join(", ")}`;
    } else {
      wsl.hidden = true;
    }
    const srcs = document.getElementById("sources-badge");
    if (srcs) {
      if (st.active_sources && st.active_sources.length > 0) {
        srcs.hidden = false;
        srcs.textContent = `来源: ${st.active_sources.join(", ")}`;
      } else {
        srcs.hidden = true;
      }
    }
    const updBadge = document.getElementById("update-badge");
    if (updBadge) {
      if (st.updating) {
        updBadge.hidden = false;
        updBadge.textContent = `更新中 ${st.update_progress || 0}%`;
      } else if (st.update_available && st.latest_version) {
        updBadge.hidden = false;
        updBadge.textContent = `新版本 ${st.latest_version}`;
      } else {
        updBadge.hidden = true;
      }
    }
    renderUpdateCard(st);
    return st;
  } catch (_) {
    return null;
  }
}

document.getElementById("btn-sync").addEventListener("click", async () => {
  const btn = document.getElementById("btn-sync");
  btn.disabled = true;
  try {
    await api("/api/sync", { method: "POST", body: "{}" });
    toast("同步完成");
    await refreshStatus();
    await loadOverview({ force: true });
  } catch (e) {
    toast(e.message);
  } finally {
    btn.disabled = false;
  }
});

async function loadOverview(opts = {}) {
  const force = Boolean(opts && opts.force);
  if (!state.devices.length && !state.tasks.length) {
    const devGrid = document.getElementById("devices-grid");
    const taskRoot = document.getElementById("tasks-list");
    if (devGrid) devGrid.innerHTML = `<div class="card muted">正在加载设备列表…</div>`;
    if (taskRoot) taskRoot.innerHTML = `<div class="card muted">正在加载跨设备任务线…</div>`;
  }
  try {
    const ov = await api(force ? "/api/overview?refresh=1" : "/api/overview");
    state.devices = ov.devices || [];
    state.tasks = ov.tasks || [];
    state.projects = ov.projects || [];
    state.taskMetrics = ov.task_metrics || {};
    renderOverviewStats();
    renderDevicesGrid();
    renderTasksList();
  } catch (e) {
    toast(e.message);
  }
}

function normProjClient(raw) {
  let s = String(raw || "").trim().toLowerCase();
  if (s.startsWith("project:")) s = s.slice(8).trim();
  if (/^[a-z]-.+/.test(s)) s = s.slice(2);
  return s || "general";
}

function taskProjectKey(t) {
  return state.taskMetrics[t.ID]?.project || normProjClient(t.Project);
}

function renderOverviewStats() {
  const strip = document.getElementById("overview-stats");
  if (!strip) return;
  const visibleProjects = state.projects.filter((p) => (p.total_tasks || 0) > 0 || (p.total_turns || 0) > 0 || (p.active_memories || 0) > 0);
  const activeTasks = state.tasks.filter((t) => t.Status === "active" || t.Status === "blocked").length;
  const activeMems = state.projects.reduce((acc, p) => acc + (p.active_memories || 0), 0);
  const supMems = state.projects.reduce((acc, p) => acc + (p.superseded_memories || 0), 0);
  const undig = state.projects.reduce((acc, p) => acc + (p.undigested_turns || 0), 0);
  if (!visibleProjects.length && !state.tasks.length) {
    strip.hidden = true;
    return;
  }
  strip.hidden = false;
  strip.innerHTML = `
    <span class="badge">工程数: ${visibleProjects.length}</span>
    <span class="badge active">进行中任务: ${activeTasks} / ${state.tasks.length}</span>
    <span class="badge ok">生效记忆: ${activeMems}${supMems ? ` · 已替代 ${supMems}` : ""}</span>
    ${undig ? `<span class="badge warn">待提炼对话: ${undig} 轮</span>` : `<span class="badge">对话已全部提炼</span>`}
  `;
}

function renderDevicesGrid() {
  const root = document.getElementById("devices-grid");
  if (!state.devices.length) {
    root.innerHTML = `<div class="card muted">暂无设备，可前往「设备与接入」签发 Token。</div>`;
    return;
  }
  root.innerHTML = state.devices.map((d) => {
    const st = d.revoked_at ? "revoked" : "active";
    return `<div class="card">
      <div class="row" style="justify-content:space-between">
        <strong>${esc(d.name || d.id)}</strong>
        <span class="badge ${st}">${d.revoked_at ? "已吊销" : esc(d.os || "online")}</span>
      </div>
      <div class="muted">${esc(d.id)} · ${esc(d.default_client)}</div>
      <div class="muted">工作区: ${esc(d.last_workspace || "-")}</div>
      <div class="muted">最近在线: ${d.last_seen_at ? new Date(d.last_seen_at).toLocaleString() : "-"}</div>
    </div>`;
  }).join("");
}

document.getElementById("task-filter").addEventListener("change", renderTasksList);
document.getElementById("view-by-project")?.addEventListener("click", () => {
  state.overviewMode = "project";
  document.getElementById("view-by-project")?.classList.add("primary");
  document.getElementById("view-flat")?.classList.remove("primary");
  renderTasksList();
});
document.getElementById("view-flat")?.addEventListener("click", () => {
  state.overviewMode = "flat";
  document.getElementById("view-flat")?.classList.add("primary");
  document.getElementById("view-by-project")?.classList.remove("primary");
  renderTasksList();
});

function renderTaskItemHTML(t, nested) {
  const m = state.taskMetrics[t.ID] || {};
  const cls = `${nested ? "task-item" : "card clickable"}${t.Status === "archived" ? " archived" : ""}`;
  const stale = m.stale_days >= 7 && (t.Status === "active" || t.Status === "blocked")
    ? `<span class="badge warn">停滞 ${m.stale_days} 天</span>`
    : "";
  const devs = (m.devices && m.devices.length) ? m.devices.join(", ") : (t.LastDeviceID || "-");
  const memText = `${m.active_memories || 0}生效${m.superseded_memories ? `/${m.superseded_memories}已替代` : ""}`;
  return `
    <div class="${cls}" data-task-id="${esc(t.ID)}">
      <div class="row" style="justify-content:space-between">
        <strong>${esc(t.Title)}</strong>
        <div class="row">
          ${stale}
          <span class="badge ${esc(t.Status)}">${esc(t.Status)}</span>
        </div>
      </div>
      <div>${esc(t.CurrentState || t.Goal || "")}</div>
      <div class="muted">工程: ${esc(m.project || t.Project || "-")} · Checkpoint: ${m.checkpoint_count || 0} · 记忆: ${memText} · 设备: ${esc(devs)} · 更新: ${new Date(t.UpdatedAt).toLocaleString()}</div>
    </div>
  `;
}

function renderTasksList() {
  const filter = document.getElementById("task-filter").value;
  const list = state.tasks.filter((t) => filter === "all" || t.Status === filter);
  const root = document.getElementById("tasks-list");

  if (state.overviewMode === "flat") {
    if (!list.length) {
      root.innerHTML = `<div class="card muted">暂无匹配任务。</div>`;
      return;
    }
    root.innerHTML = list.map((t) => renderTaskItemHTML(t, false)).join("");
    root.querySelectorAll("[data-task-id]").forEach((el) => {
      el.addEventListener("click", () => openTask(el.dataset.taskId));
    });
    return;
  }

  const grouped = new Map();
  for (const t of list) {
    const key = taskProjectKey(t);
    if (!grouped.has(key)) grouped.set(key, []);
    grouped.get(key).push(t);
  }

  const orderedRollups = [];
  const seen = new Set();
  for (const r of state.projects) {
    const tasksForProj = grouped.get(r.project) || [];
    const showEmptyProj = filter === "all" && ((r.total_turns || 0) > 0 || (r.active_memories || 0) > 0);
    if (tasksForProj.length > 0 || showEmptyProj) {
      orderedRollups.push({ rollup: r, tasks: tasksForProj });
    }
    seen.add(r.project);
  }
  for (const [proj, tasksForProj] of grouped.entries()) {
    if (!seen.has(proj)) {
      orderedRollups.push({
        rollup: { project: proj, active_tasks: tasksForProj.filter((t) => t.Status === "active" || t.Status === "blocked").length, total_tasks: tasksForProj.length },
        tasks: tasksForProj,
      });
    }
  }

  if (!orderedRollups.length) {
    root.innerHTML = `<div class="card muted">暂无匹配工程或任务。</div>`;
    return;
  }

  root.innerHTML = orderedRollups.map(({ rollup: r, tasks }) => {
    const devs = (r.devices && r.devices.length) ? r.devices.join(", ") : "-";
    const srcs = (r.sources && r.sources.length) ? r.sources.join(", ") : "-";
    return `
      <details open class="card project-group">
        <summary class="project-summary">
          <div class="row" style="justify-content:space-between">
            <div class="row">
              <strong>${esc(r.project)}</strong>
              <span class="badge active">${r.active_tasks || 0} 活跃 / ${tasks.length} 任务</span>
              <span class="badge ok">记忆 ${r.active_memories || 0} 生效${r.superseded_memories ? ` · ${r.superseded_memories} 已替代` : ""}</span>
              <span class="badge">Checkpoint ${r.checkpoint_count || 0}</span>
              ${r.undigested_turns ? `<span class="badge warn">待提炼 ${r.undigested_turns} 轮</span>` : ""}
            </div>
            <button type="button" class="btn btn-proj-mem" data-proj-mem="${esc(r.project)}">查看该工程记忆</button>
          </div>
          <div class="muted">设备: ${esc(devs)} · 工具: ${esc(srcs)}${r.total_turns ? ` · 原始对话 ${r.total_turns} 轮` : ""}${r.last_activity_at ? ` · 最近活跃: ${new Date(r.last_activity_at).toLocaleString()}` : ""}</div>
        </summary>
        <div class="project-body">
          ${tasks.length
            ? tasks.map((t) => renderTaskItemHTML(t, true)).join("")
            : `<div class="muted">该工程暂无提炼后的任务条（已有对话将由后台按 2 分钟巡检自动生成）。</div>`}
        </div>
      </details>
    `;
  }).join("");

  root.querySelectorAll("[data-task-id]").forEach((el) => {
    el.addEventListener("click", () => openTask(el.dataset.taskId));
  });
  root.querySelectorAll("[data-proj-mem]").forEach((btn) => {
    btn.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      const proj = btn.dataset.projMem;
      switchPage("memories");
      const qEl = document.getElementById("mem-query");
      if (qEl) qEl.value = proj === "general" ? "" : proj;
      loadMemories();
    });
  });
}

async function openTask(id) {
  state.selectedTaskId = id;
  switchPage("task");
  const root = document.getElementById("task-detail-root");
  root.innerHTML = `<div class="card muted">加载任务中...</div>`;
  try {
    const data = await api(`/api/tasks/${encodeURIComponent(id)}`);
    const t = data.task;
    const cps = data.checkpoints || [];
    const mems = data.memories || [];
    const otherTasks = state.tasks.filter((x) => x.ID !== t.ID && x.Status !== "archived");
    const mergeRowHTML = otherTasks.length ? `
      <div class="card row" style="justify-content:space-between">
        <span class="muted">碎片归并：将此任务的 Checkpoint 与记忆合并到</span>
        <div class="row">
          <select id="task-merge-target">
            ${otherTasks.map((x) => `<option value="${esc(x.ID)}">[${esc(taskProjectKey(x))}] ${esc(x.Title)}</option>`).join("")}
          </select>
          <button type="button" id="btn-task-merge" class="btn">合并到目标任务</button>
        </div>
      </div>` : "";

    root.innerHTML = `
      <form id="task-edit-form" class="card form-grid">
        <div class="row" style="justify-content:space-between">
          <strong>${esc(t.Title)} (${esc(t.ID)})</strong>
          <select name="status">
            ${["active","blocked","paused","done","archived"].map((s) => `<option value="${s}" ${t.Status===s?"selected":""}>${s}</option>`).join("")}
          </select>
        </div>
        <div class="row">
          <input name="project" value="${esc(t.Project || "")}" placeholder="所属工程名 (如 omni-base / vericanon)" style="min-width:220px">
          <input name="current_state" value="${esc(t.CurrentState)}" placeholder="当前进度" style="flex:1;min-width:240px">
        </div>
        <textarea name="next_steps" rows="2" placeholder="下一步待办（每行一条）">${esc((t.NextSteps||[]).join("\n"))}</textarea>
        <div class="row end"><button type="submit" class="btn primary">保存任务状态</button></div>
      </form>
      ${mergeRowHTML}
      <h3>跨设备 Checkpoint 时间线 (${cps.length})</h3>
      ${cps.map((cp) => `<div class="card">
        <div class="row" style="justify-content:space-between">
          <strong>${esc(cp.DeviceID)} · ${esc(cp.Client)}</strong>
          <span class="muted">${new Date(cp.CreatedAt).toLocaleString()}</span>
        </div>
        <div>${esc(cp.Summary)}</div>
        <div class="muted">工作区: ${esc(cp.Workspace || "-")}</div>
        ${(cp.Decisions||[]).length ? `<div class="muted">决策: ${esc(cp.Decisions.join("; "))}</div>` : ""}
        ${(cp.Blockers||[]).length ? `<div class="muted">卡点: ${esc(cp.Blockers.join("; "))}</div>` : ""}
      </div>`).join("") || `<div class="card muted">暂无 Checkpoint</div>`}
      <h3>相关生效记忆 (${mems.length})</h3>
      ${mems.map((m) => `<div class="card"><span class="badge active">${esc(m.Kind)}</span> <span class="muted">${esc(m.Scope)}</span> ${esc(m.Content)}</div>`).join("") || `<div class="card muted">暂无关联记忆</div>`}
    `;
    document.getElementById("task-edit-form").addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const fd = new FormData(ev.target);
      const next = String(fd.get("next_steps") || "").split("\n").map((x) => x.trim()).filter(Boolean);
      await api(`/api/tasks/${encodeURIComponent(id)}`, {
        method: "POST",
        body: JSON.stringify({
          project: fd.get("project"),
          status: fd.get("status"),
          current_state: fd.get("current_state"),
          next_steps: next,
        }),
      });
      toast("任务已更新");
      openTask(id);
    });
    document.getElementById("btn-task-merge")?.addEventListener("click", async () => {
      const targetID = document.getElementById("task-merge-target")?.value;
      if (!targetID) return;
      if (!confirm("确认将该任务的 Checkpoint 和关联记忆合并至目标任务，并归档当前碎片任务？")) return;
      try {
        await api(`/api/tasks/${encodeURIComponent(id)}/merge`, {
          method: "POST",
          body: JSON.stringify({ target_task_id: targetID }),
        });
        toast("已完成任务合并");
        await loadOverview();
        openTask(targetID);
      } catch (e) {
        toast(e.message);
      }
    });
  } catch (e) {
    root.innerHTML = `<div class="card muted">${esc(e.message)}</div>`;
  }
}

document.getElementById("mem-search-btn").addEventListener("click", loadMemories);
document.getElementById("mem-status").addEventListener("change", loadMemories);
document.getElementById("mem-clear-sup").addEventListener("click", () => {
  document.getElementById("mem-supersedes-id").value = "";
  document.getElementById("mem-clear-sup").hidden = true;
});

document.getElementById("mem-add-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const fd = new FormData(ev.target);
  try {
    await api("/api/memories", {
      method: "POST",
      body: JSON.stringify({
        kind: fd.get("kind"),
        scope: fd.get("scope"),
        content: fd.get("content"),
        supersedes_id: fd.get("supersedes_id"),
      }),
    });
    ev.target.reset();
    ev.target.scope.value = "global";
    document.getElementById("mem-clear-sup").hidden = true;
    toast("记忆已保存");
    loadMemories();
  } catch (e) {
    toast(e.message);
  }
});

async function loadMemories() {
  const status = document.getElementById("mem-status").value;
  const q = document.getElementById("mem-query").value;
  const root = document.getElementById("memories-list");
  if (root) root.innerHTML = `<div class="card muted">正在加载记忆…</div>`;
  try {
    const res = await api(`/api/memories?status=${encodeURIComponent(status)}&q=${encodeURIComponent(q)}`);
    state.memories = res.memories || [];
    if (!state.memories.length) {
      root.innerHTML = `<div class="card muted">暂无匹配的记忆条目。</div>`;
      return;
    }
    root.innerHTML = state.memories.map((m) => `
      <div class="card">
        <div class="row" style="justify-content:space-between">
          <div class="row">
            <span class="badge ${esc(m.Status)}">${esc(m.Status)}</span>
            <span class="badge">${esc(m.Kind)}</span>
            <span class="muted">${esc(m.Scope)} · ${esc(m.SourceDeviceID || "-")}</span>
          </div>
          <div class="row">
            ${m.Status === "active"
              ? `<button class="btn" data-sup="${esc(m.ID)}">替代纠偏</button>
                 <button class="btn danger" data-retract="${esc(m.ID)}">撤回</button>`
              : `<button class="btn" data-restore="${esc(m.ID)}">恢复生效</button>`}
          </div>
        </div>
        <div style="margin-top:6px">${esc(m.Content)}</div>
        <div class="muted">ID: ${esc(m.ID)}${m.SupersededBy ? ` · 已被 ${esc(m.SupersededBy)} 替代` : ""}</div>
      </div>
    `).join("");
    root.querySelectorAll("[data-sup]").forEach((b) => b.addEventListener("click", () => {
      document.getElementById("mem-supersedes-id").value = b.dataset.sup;
      document.getElementById("mem-clear-sup").hidden = false;
      document.getElementById("mem-add-form").content.focus();
    }));
    root.querySelectorAll("[data-retract]").forEach((b) => b.addEventListener("click", async () => {
      await api(`/api/memories/${encodeURIComponent(b.dataset.retract)}/retract`, { method: "POST", body: "{}" });
      toast("已撤回");
      loadMemories();
    }));
    root.querySelectorAll("[data-restore]").forEach((b) => b.addEventListener("click", async () => {
      await api(`/api/memories/${encodeURIComponent(b.dataset.restore)}/restore`, { method: "POST", body: "{}" });
      toast("已恢复生效");
      loadMemories();
    }));
  } catch (e) {
    toast(e.message);
  }
}

async function loadDevicesPage() {
  await Promise.all([loadModeState(), loadDiscovery(false)]);
  try {
    const [sn, ov] = await Promise.all([api("/api/snippets"), api("/api/overview")]);
    document.getElementById("snippet-mcp-http").textContent = sn.mcp_http_json || "";
    document.getElementById("snippet-mcp-stdio").textContent = sn.mcp_stdio_json || "";
    const devs = ov.devices || [];
    const root = document.getElementById("devices-manage-list");
    root.innerHTML = devs.map((d) => `
      <div class="card row" style="justify-content:space-between">
        <div>
          <strong>${esc(d.name || d.id)}</strong> <span class="muted">(${esc(d.id)} · ${esc(d.os)})</span>
          <div class="muted">最后工作区: ${esc(d.last_workspace || "-")}</div>
        </div>
        ${d.revoked_at
          ? `<span class="badge revoked">已吊销</span>`
          : `<button class="btn danger" data-revoke="${esc(d.id)}">吊销 Token</button>`}
      </div>
    `).join("") || `<div class="card muted">暂无设备</div>`;
    root.querySelectorAll("[data-revoke]").forEach((b) => b.addEventListener("click", async () => {
      await api(`/api/devices/${encodeURIComponent(b.dataset.revoke)}/revoke`, { method: "POST", body: "{}" });
      toast(`已吊销 ${b.dataset.revoke}`);
      loadDevicesPage();
    }));
  } catch (e) {
    toast(e.message);
  }
}

document.getElementById("dev-create-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const fd = new FormData(ev.target);
  try {
    const res = await api("/api/devices", {
      method: "POST",
      body: JSON.stringify({
        id: fd.get("id"),
        name: fd.get("name"),
        os: fd.get("os"),
        default_client: fd.get("default_client"),
      }),
    });
    document.getElementById("dev-snippet-box").hidden = false;
    document.getElementById("snippet-toml").textContent = res.config_toml || "";
    ev.target.reset();
    toast("已签发设备 Token");
    loadDevicesPage();
  } catch (e) {
    toast(e.message);
  }
});

async function loadDiscovery(rescan) {
  const btn = document.getElementById("btn-discover");
  if (btn) btn.disabled = true;
  try {
    const rep = await api("/api/discover", rescan ? { method: "POST", body: "{}" } : {});
    renderDiscovery(rep);
    if (rescan) {
      await refreshStatus();
      toast(`探测完成：发现 ${rep.found_count} 个工具目录`);
    }
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function renderDiscovery(rep) {
  const meta = document.getElementById("discover-meta");
  const wslToggle = document.getElementById("discover-wsl-toggle");
  const list = document.getElementById("discover-sources-list");
  const cfgPath = document.getElementById("discover-cfg-path");
  if (!meta || !list) return;

  const sources = rep.sources || [];
  const wslList = (rep.wsl_distros || []).length ? ` · WSL: ${rep.wsl_distros.join(", ")}` : "";
  meta.textContent = `已探测到 ${rep.found_count || 0} / ${sources.length} 个本机工具${wslList}`;
  if (wslToggle) wslToggle.checked = !!rep.auto_discover_wsl;
  if (cfgPath) cfgPath.textContent = rep.config_path ? `保存目标: ${rep.config_path}` : "";

  list.innerHTML = sources.map((s) => {
    const statusBadge = !s.enabled
      ? `<span class="badge paused">已停用</span>`
      : (s.found ? `<span class="badge active">已探测 (${(s.dirs || []).length})</span>` : `<span class="badge">未发现</span>`);
    const dirsHTML = (s.dirs || []).length
      ? `<div class="row">${s.dirs.map((d) => `<span class="dir-chip">${esc(d)}</span>`).join("")}</div>`
      : `<div class="muted">默认目录: ${esc(s.hint || "-")}</div>`;
    const extras = s.extra_dirs || [];
    return `<div class="source-item" data-source="${esc(s.name)}">
      <div class="row" style="justify-content:space-between">
        <label class="row" style="cursor:pointer">
          <input type="checkbox" class="src-enabled" ${s.enabled ? "checked" : ""}>
          <strong>${esc(s.display_name || s.name)}</strong>
          <span class="muted">(${esc(s.name)})</span>
        </label>
        ${statusBadge}
      </div>
      ${dirsHTML}
      <details ${extras.length ? "open" : ""}>
        <summary class="muted">自定义目录 (${extras.length})</summary>
        <textarea class="src-extra-dirs" rows="2" placeholder="每行一个目录，留空则仅用默认探测">${esc(extras.join("\n"))}</textarea>
      </details>
    </div>`;
  }).join("");
}

document.getElementById("btn-discover")?.addEventListener("click", () => loadDiscovery(true));

document.getElementById("btn-save-sources")?.addEventListener("click", async () => {
  const btn = document.getElementById("btn-save-sources");
  const wslToggle = document.getElementById("discover-wsl-toggle");
  const items = document.querySelectorAll("#discover-sources-list .source-item");
  const sources = {};
  items.forEach((el) => {
    const name = el.dataset.source;
    const enabled = !!el.querySelector(".src-enabled")?.checked;
    const raw = el.querySelector(".src-extra-dirs")?.value || "";
    const extraDirs = raw.split(/\r?\n/).map((x) => x.trim()).filter(Boolean);
    sources[name] = { enabled, extra_dirs: extraDirs };
  });

  if (btn) btn.disabled = true;
  try {
    const rep = await api("/api/sources", {
      method: "POST",
      body: JSON.stringify({
        auto_discover_wsl: wslToggle ? wslToggle.checked : true,
        sources,
      }),
    });
    renderDiscovery(rep);
    await refreshStatus();
    toast("配置已保存并触发同步");
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

document.getElementById("sources-badge")?.addEventListener("click", () => switchPage("devices"));
document.getElementById("mode-badge")?.addEventListener("click", () => switchPage("devices"));
document.getElementById("update-badge")?.addEventListener("click", () => {
  switchPage("devices");
  document.getElementById("update-card")?.scrollIntoView({ behavior: "smooth", block: "center" });
});

function renderUpdateCard(st) {
  const curEl = document.getElementById("upd-current-ver");
  const txtEl = document.getElementById("upd-status-text");
  const notesEl = document.getElementById("upd-notes");
  const progEl = document.getElementById("upd-progress");
  const applyBtn = document.getElementById("btn-update-apply");
  if (!curEl || !txtEl) return;

  curEl.textContent = `当前版本：${st.version || "dev"}`;
  if (st.updating) {
    txtEl.textContent = `正在从服务器加密下载并校验安装包 (${st.update_progress || 0}%)...`;
    if (progEl) {
      progEl.hidden = false;
      progEl.textContent = `下载与替换进度：${st.update_progress || 0}%`;
    }
    if (applyBtn) {
      applyBtn.hidden = false;
      applyBtn.disabled = true;
    }
    return;
  }
  if (progEl) progEl.hidden = true;

  if (st.update_available && st.latest_version) {
    txtEl.textContent = `发现服务端新版本：${st.latest_version}`;
    if (notesEl) {
      notesEl.hidden = !st.update_notes;
      notesEl.textContent = st.update_notes || "";
    }
    if (applyBtn) {
      applyBtn.hidden = false;
      applyBtn.disabled = false;
    }
  } else {
    if (st.mode === "readonly-private" && !st.remote_read_enabled) {
      txtEl.textContent = "离线私有模式：已禁用联网检查更新（可在下方开启云端只读后启用）。";
    } else if (!st.has_remote_server) {
      txtEl.textContent = "尚未绑定服务器，绑定后可加密拉取客户端更新。";
    } else if (st.update_error) {
      txtEl.textContent = `检查更新失败：${st.update_error}`;
    } else {
      txtEl.textContent = "当前已是最新版（或服务端暂未发布更新包）。";
    }
    if (notesEl) notesEl.hidden = true;
    if (applyBtn) applyBtn.hidden = true;
  }
}

document.getElementById("btn-update-check")?.addEventListener("click", async () => {
  const btn = document.getElementById("btn-update-check");
  if (btn) btn.disabled = true;
  try {
    const res = await api("/api/update/check", { method: "POST", body: "{}" });
    await refreshStatus();
    if (res.available) {
      toast(`发现新版本 ${res.latest_version}`);
    } else {
      toast("当前已是最新版本");
    }
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

document.getElementById("btn-update-apply")?.addEventListener("click", async () => {
  const btn = document.getElementById("btn-update-apply");
  if (!confirm("确认从服务器加密下载新版本并立即重启 Baton 客户端？")) return;
  if (btn) btn.disabled = true;
  try {
    const res = await api("/api/update/apply", { method: "POST", body: "{}" });
    toast(`已安装 ${res.version}，${res.restarting ? "客户端正在重启..." : "请手动重启客户端生效"}`);
    if (res.restarting) {
      setTimeout(async () => {
        for (let i = 0; i < 20; i++) {
          await new Promise((r) => setTimeout(r, 700));
          try {
            const h = await fetch("/health");
            if (h.ok) {
              window.location.reload();
              return;
            }
          } catch (_) {}
        }
        await refreshStatus();
      }, 900);
    } else {
      await refreshStatus();
    }
  } catch (e) {
    toast(e.message);
    await refreshStatus();
  } finally {
    if (btn) btn.disabled = false;
  }
});

async function loadModeState() {
  try {
    const ms = await api("/api/mode");
    const radios = document.querySelectorAll('input[name="baton-mode"]');
    radios.forEach((r) => { r.checked = (r.value === ms.mode); });
    const rr = document.getElementById("mode-remote-read");
    if (rr) {
      rr.checked = !!ms.remote_read_enabled;
      rr.disabled = !ms.has_remote_server;
    }
    const terms = document.getElementById("mode-redact-terms");
    if (terms) terms.value = (ms.redact_terms || []).join("\n");
    const meta = document.getElementById("mode-db-meta");
    if (meta) {
      meta.textContent = ms.mode === "readonly-private"
        ? `本地私有库: ${ms.private_db_path}`
        : (ms.server_url ? `远端服务器: ${ms.server_url}` : "尚未绑定远端服务器");
    }
    const invCard = document.getElementById("pair-invite-card");
    const devForm = document.getElementById("dev-create-form");
    const isPrivate = ms.mode === "readonly-private";
    if (invCard) invCard.hidden = isPrivate;
    if (devForm) devForm.hidden = isPrivate;
  } catch (e) {
    toast(e.message);
  }
}

document.getElementById("btn-save-mode")?.addEventListener("click", async () => {
  const btn = document.getElementById("btn-save-mode");
  const mode = document.querySelector('input[name="baton-mode"]:checked')?.value || "read-write";
  const remoteRead = !!document.getElementById("mode-remote-read")?.checked;
  const rawTerms = document.getElementById("mode-redact-terms")?.value || "";
  const redactTerms = rawTerms.split(/\r?\n/).map((x) => x.trim()).filter(Boolean);
  if (btn) btn.disabled = true;
  try {
    await api("/api/mode", {
      method: "POST",
      body: JSON.stringify({
        mode,
        remote_read_enabled: remoteRead,
        redact_terms: redactTerms,
      }),
    });
    await refreshStatus();
    await loadDevicesPage();
    toast(`已切换至 ${mode === "readonly-private" ? "私有防外发" : "读写同步"} 模式`);
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

document.getElementById("btn-setup-private")?.addEventListener("click", async () => {
  const btn = document.getElementById("btn-setup-private");
  if (btn) btn.disabled = true;
  try {
    await api("/api/mode", {
      method: "POST",
      body: JSON.stringify({ mode: "readonly-private", remote_read_enabled: false }),
    });
    await refreshStatus();
    switchPage("devices");
    toast("已启用私有防外发模式（所有写入仅保留在本机）");
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

document.getElementById("btn-export-preview")?.addEventListener("click", async () => {
  const inc = !!document.getElementById("exp-include-tasks")?.checked;
  try {
    const res = await api(`/api/export/markdown?include_tasks=${inc ? "1" : "0"}`);
    const box = document.getElementById("export-preview-box");
    const meta = document.getElementById("export-preview-meta");
    const pre = document.getElementById("export-preview-md");
    if (box) box.hidden = false;
    if (meta) meta.textContent = `共导出 ${res.count || 0} 条记忆（已脱敏，可直接导入 NotebookLM）`;
    if (pre) pre.textContent = res.markdown || "";
  } catch (e) {
    toast(e.message);
  }
});

document.getElementById("btn-export-download")?.addEventListener("click", () => {
  const inc = !!document.getElementById("exp-include-tasks")?.checked;
  window.location.href = `/api/export/markdown?download=1&include_tasks=${inc ? "1" : "0"}`;
});

document.getElementById("btn-export-copy")?.addEventListener("click", async () => {
  const txt = document.getElementById("export-preview-md")?.textContent || "";
  if (!txt) return;
  try {
    await navigator.clipboard.writeText(txt);
    toast("已复制到剪贴板");
  } catch (e) {
    toast("复制失败，请手动全选或点下载 .md");
  }
});

document.getElementById("btn-toggle-import")?.addEventListener("click", () => {
  const box = document.getElementById("import-md-box");
  if (box) box.hidden = !box.hidden;
});

document.getElementById("import-md-file")?.addEventListener("change", async (ev) => {
  const f = ev.target.files?.[0];
  if (!f) return;
  const txt = await f.text();
  const area = document.getElementById("import-md-text");
  if (area) area.value = txt;
});

document.getElementById("btn-import-submit")?.addEventListener("click", async () => {
  const md = document.getElementById("import-md-text")?.value || "";
  const btn = document.getElementById("btn-import-submit");
  if (!md.trim()) {
    toast("请先输入或选择 Markdown 内容");
    return;
  }
  if (btn) btn.disabled = true;
  try {
    const res = await api("/api/import/markdown", {
      method: "POST",
      body: JSON.stringify({ markdown: md }),
    });
    toast(`导入完成：新增 ${res.imported} 条，跳过重复 ${res.skipped} 条`);
    document.getElementById("import-md-text").value = "";
    loadMemories();
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

async function probePairServer(inputVal) {
  const fpBox = document.getElementById("pair-fp-box");
  const btn = document.getElementById("btn-pair-probe");
  const val = String(inputVal ?? "").trim();
  if (!val) {
    toast("请先输入服务器地址或邀请串");
    return;
  }
  if (btn) btn.disabled = true;
  try {
    const res = await api("/api/pair/probe", {
      method: "POST",
      body: JSON.stringify({ input: val }),
    });
    state.probedPubKey = res.server_pubkey || "";
    const urlInput = document.getElementById("pair-server-url");
    const codeInput = document.getElementById("pair-code");
    const nameInput = document.getElementById("pair-device-name");
    if (urlInput && res.server_url) urlInput.value = res.server_url;
    if (codeInput && res.code) codeInput.value = res.code;
    if (nameInput && !nameInput.value && res.hostname) nameInput.value = res.hostname;
    if (fpBox) {
      fpBox.hidden = false;
      fpBox.textContent = `已验证服务端公钥指纹: ${res.fingerprint}`;
    }
    toast("已连上服务器并拿到公钥");
  } catch (e) {
    state.probedPubKey = "";
    if (fpBox) fpBox.hidden = true;
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
}

document.getElementById("btn-pair-probe")?.addEventListener("click", () => {
  const inv = document.getElementById("pair-invite")?.value?.trim();
  const srv = document.getElementById("pair-server-url")?.value?.trim();
  probePairServer(inv || srv);
});

document.getElementById("pair-invite")?.addEventListener("input", (ev) => {
  const v = ev.target.value.trim();
  if (v.startsWith("baton://pair?")) probePairServer(v);
});

document.getElementById("pair-setup-form")?.addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const btn = document.getElementById("btn-pair-submit");
  const invite = document.getElementById("pair-invite")?.value?.trim() || "";
  const serverURL = document.getElementById("pair-server-url")?.value?.trim() || "";
  const code = document.getElementById("pair-code")?.value?.trim() || "";
  const deviceName = document.getElementById("pair-device-name")?.value?.trim() || "";
  if (btn) btn.disabled = true;
  try {
    const res = await api("/api/pair/complete", {
      method: "POST",
      body: JSON.stringify({
        invite,
        server_url: serverURL,
        server_pubkey: state.probedPubKey,
        code,
        device_name: deviceName,
      }),
    });
    toast(`配对成功 (${res.device.id})，正在开启本机同步`);
    await refreshStatus();
    switchPage("devices");
    if (res.discovery) renderDiscovery(res.discovery);
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

document.getElementById("btn-create-invite")?.addEventListener("click", async () => {
  const btn = document.getElementById("btn-create-invite");
  if (btn) btn.disabled = true;
  try {
    const res = await api("/api/pair/create", { method: "POST", body: "{}" });
    const out = document.getElementById("pair-invite-out");
    const meta = document.getElementById("pair-invite-meta");
    const uri = document.getElementById("pair-invite-uri");
    if (out) out.hidden = false;
    if (meta) {
      meta.textContent = `一次性配对码: ${res.code} · 公钥指纹: ${res.fingerprint} · 过期: ${new Date(res.expires_at).toLocaleTimeString()}`;
    }
    if (uri) uri.textContent = res.pair_uri || "";
    toast(`已生成配对码 ${res.code}`);
  } catch (e) {
    toast(e.message);
  } finally {
    if (btn) btn.disabled = false;
  }
});

(async function init() {
  const st = await refreshStatus();
  if (st && st.status === "unconfigured") {
    switchPage("setup");
  } else if (window.location.hash === "#devices" || window.location.hash === "#settings" || window.location.hash === "#update") {
    switchPage("devices");
  } else if (window.location.hash === "#setup") {
    switchPage("setup");
  } else {
    loadOverview();
  }
  setInterval(refreshStatus, 5000);
})();
