const state = {
  devices: [],
  tasks: [],
  selectedTaskId: "",
  memories: [],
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
    if (st.wsl_distros && st.wsl_distros.length > 0) {
      wsl.hidden = false;
      wsl.textContent = `WSL: ${st.wsl_distros.join(", ")}`;
    } else {
      wsl.hidden = true;
    }
  } catch (_) {}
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

refreshStatus();
loadOverview();
setInterval(refreshStatus, 5000);
