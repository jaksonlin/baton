const state = {
  devices: [],
  tasks: [],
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
    await loadOverview();
  } catch (e) {
    toast(e.message);
  } finally {
    btn.disabled = false;
  }
});

async function loadOverview() {
  try {
    const ov = await api("/api/overview");
    state.devices = ov.devices || [];
    state.tasks = ov.tasks || [];
    renderDevicesGrid();
    renderTasksList();
  } catch (e) {
    toast(e.message);
  }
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

function renderTasksList() {
  const filter = document.getElementById("task-filter").value;
  const list = state.tasks.filter((t) => filter === "all" || t.Status === filter);
  const root = document.getElementById("tasks-list");
  if (!list.length) {
    root.innerHTML = `<div class="card muted">暂无匹配任务。</div>`;
    return;
  }
  root.innerHTML = list.map((t) => `
    <div class="card clickable" data-task-id="${esc(t.ID)}">
      <div class="row" style="justify-content:space-between">
        <strong>${esc(t.Title)}</strong>
        <span class="badge ${esc(t.Status)}">${esc(t.Status)}</span>
      </div>
      <div>${esc(t.CurrentState || t.Goal || "")}</div>
      <div class="muted">项目: ${esc(t.Project || "-")} · 设备: ${esc(t.LastDeviceID || "-")} · 更新: ${new Date(t.UpdatedAt).toLocaleString()}</div>
    </div>
  `).join("");
  root.querySelectorAll("[data-task-id]").forEach((el) => {
    el.addEventListener("click", () => openTask(el.dataset.taskId));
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
    root.innerHTML = `
      <form id="task-edit-form" class="card form-grid">
        <div class="row" style="justify-content:space-between">
          <strong>${esc(t.Title)} (${esc(t.ID)})</strong>
          <select name="status">
            ${["active","blocked","paused","done","archived"].map((s) => `<option value="${s}" ${t.Status===s?"selected":""}>${s}</option>`).join("")}
          </select>
        </div>
        <input name="current_state" value="${esc(t.CurrentState)}" placeholder="当前进度">
        <textarea name="next_steps" rows="2" placeholder="下一步待办（每行一条）">${esc((t.NextSteps||[]).join("\n"))}</textarea>
        <div class="row end"><button type="submit" class="btn primary">保存任务状态</button></div>
      </form>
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
      ${mems.map((m) => `<div class="card"><span class="badge active">${esc(m.Kind)}</span> ${esc(m.Content)}</div>`).join("") || `<div class="card muted">暂无关联记忆</div>`}
    `;
    document.getElementById("task-edit-form").addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const fd = new FormData(ev.target);
      const next = String(fd.get("next_steps") || "").split("\n").map((x) => x.trim()).filter(Boolean);
      await api(`/api/tasks/${encodeURIComponent(id)}`, {
        method: "POST",
        body: JSON.stringify({
          status: fd.get("status"),
          current_state: fd.get("current_state"),
          next_steps: next,
        }),
      });
      toast("任务已更新");
      openTask(id);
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
  await loadDiscovery(false);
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
  } else if (window.location.hash === "#devices") {
    switchPage("devices");
  } else if (window.location.hash === "#setup") {
    switchPage("setup");
  } else {
    loadOverview();
  }
  setInterval(refreshStatus, 5000);
})();
