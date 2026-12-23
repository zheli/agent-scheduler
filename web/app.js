const state = {
  view: "jobs",
  status: null,
  jobs: [],
  runs: [],
  models: [],
  modelsLoaded: false,
  runsFilterJob: "",
  runsFilterStatus: "",
  jobsSearch: "",
  activeRun: null,
  activeRunTab: "transcript",
  eventSource: null,
  rawEvents: [],
  transcriptState: null,
  durationTimer: null,
  cronPreviewTimer: null,
};

const TEMPLATES = {
  reflection: {
    name: "Daily Agent Reflection & Skill Improvement",
    description: "Reviews recent Pi sessions from the last 24h and proposes skill, rule, or workflow improvements.",
    schedule: "30 3 * * *",
    timezone: "Local",
    thinking: "high",
    timeoutSeconds: 1800,
    concurrencyPolicy: "forbid",
    prompt: `Review my recent AI coding agent conversations from the last 24 hours (for example under ~/.pi/agent/sessions/).

Goals:
1. Identify recurring friction points, mistakes, user corrections, wasted tool loops, or missing domain knowledge.
2. Separate genuinely reusable patterns from one-off quirks.
3. Produce a concise daily reflection report in Markdown with:
   - Summary of sessions inspected
   - Top 1-3 concrete improvements to skills, AGENTS.md rules, or helper scripts (with exact file paths and proposed diffs)
   - Items deferred until seen again

Do NOT push to git or modify files outside a dedicated report unless explicitly instructed.`,
  },
  "repo-audit": {
    name: "Weekly Repository Health Check",
    description: "Audits tests, stale TODOs, dependency hygiene, and recent git churn.",
    schedule: "0 4 * * 0",
    timezone: "Local",
    thinking: "medium",
    timeoutSeconds: 1800,
    concurrencyPolicy: "forbid",
    prompt: `Perform a read-only weekly health check of this repository:
1. Review git log for the last 7 days and summarize notable changes.
2. Run the project's test suite and report any flaky or failing tests.
3. Flag any security smells, stale TODOs, or documentation drift.
4. Return a crisp Markdown summary with prioritized follow-ups.`,
  },
  blank: {
    name: "",
    description: "",
    schedule: "0 9 * * *",
    timezone: "Local",
    thinking: "",
    timeoutSeconds: 1800,
    concurrencyPolicy: "forbid",
    prompt: "",
  },
};

const $ = (id) => document.getElementById(id);

function escapeHtml(str) {
  return String(str ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
    ...opts,
  });
  if (res.status === 204) return null;
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = { error: text };
  }
  if (!res.ok) {
    throw new Error(data?.error || `HTTP ${res.status}`);
  }
  return data;
}

function toast(message, kind = "info") {
  const el = document.createElement("div");
  el.className = `toast toast-${kind}`;
  el.textContent = message;
  $("toast-container").appendChild(el);
  setTimeout(() => el.remove(), 4000);
}

function formatDateTime(iso) {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function formatRelative(iso) {
  if (!iso) return "";
  const ms = new Date(iso).getTime() - Date.now();
  const abs = Math.abs(ms);
  const past = ms < 0;
  if (abs < 60_000) return past ? "just now" : "in <1m";
  const mins = Math.round(abs / 60_000);
  if (mins < 60) return past ? `${mins}m ago` : `in ${mins}m`;
  const hrs = Math.floor(mins / 60);
  const remM = mins % 60;
  if (hrs < 48) {
    const label = remM ? `${hrs}h ${remM}m` : `${hrs}h`;
    return past ? `${label} ago` : `in ${label}`;
  }
  const days = Math.round(hrs / 24);
  return past ? `${days}d ago` : `in ${days}d`;
}

function formatDuration(ms) {
  if (ms == null || ms < 0) return "—";
  if (ms < 1000) return `${ms}ms`;
  const totalSec = Math.floor(ms / 1000);
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  const s = totalSec % 60;
  if (h > 0) return `${h}h ${m}m ${s}s`;
  if (m > 0) return `${m}m ${s}s`;
  return `${(ms / 1000).toFixed(1)}s`;
}

function formatTokens(usage) {
  if (!usage) return "—";
  const total = usage.totalTokens || (usage.input || 0) + (usage.output || 0);
  if (!total && !usage.costTotal) return "—";
  const tokStr = total >= 1000 ? `${(total / 1000).toFixed(1)}k tok` : `${total} tok`;
  if (usage.costTotal > 0) {
    return `${tokStr} · $${usage.costTotal.toFixed(4)}`;
  }
  return tokStr;
}

function statusBadgeHtml(status) {
  const s = status || "unknown";
  const label = s.replace(/_/g, " ");
  const dot = s === "running" ? `<span class="pulse-dot"></span>` : "";
  return `<span class="badge badge-${escapeHtml(s)}">${dot}${escapeHtml(label)}</span>`;
}

function shellEscape(arg) {
  if (/^[a-zA-Z0-9_./:=,@+-]+$/.test(arg)) return arg;
  return `'${String(arg).replace(/'/g, `'\\''`)}'`;
}

// Theme
function initTheme() {
  const saved = localStorage.getItem("agent-scheduler-theme");
  const prefersLight = window.matchMedia?.("(prefers-color-scheme: light)")?.matches;
  const theme = saved || (prefersLight ? "light" : "dark");
  applyTheme(theme);
}

function applyTheme(theme) {
  document.documentElement.setAttribute("data-theme", theme);
  $("theme-icon").textContent = theme === "light" ? "☾" : "☀";
}

function toggleTheme() {
  const cur = document.documentElement.getAttribute("data-theme") || "dark";
  const next = cur === "dark" ? "light" : "dark";
  localStorage.setItem("agent-scheduler-theme", next);
  applyTheme(next);
}

// Data Loading
async function refreshAll() {
  try {
    const [statusData, jobsData, runsData] = await Promise.all([
      api("/api/status"),
      api("/api/jobs"),
      api("/api/runs?limit=200"),
    ]);
    state.status = statusData;
    state.jobs = jobsData.jobs || [];
    state.runs = runsData.runs || [];
    renderStatus();
    renderJobs();
    renderRunsFilterOptions();
    renderRuns();
  } catch (err) {
    toast(`Failed to load data: ${err.message}`, "error");
  }
}

async function loadPiModels(forceRefresh = false) {
  if (state.modelsLoaded && !forceRefresh) return;
  try {
    const data = await api(`/api/pi/models${forceRefresh ? "?refresh=1" : ""}`);
    state.models = data.models || [];
    state.modelsLoaded = true;
    const dl = $("pi-models-list");
    dl.innerHTML = state.models
      .map((m) => `<option value="${escapeHtml(m.id)}">${escapeHtml(m.context || "")} ${m.thinking ? "(thinking)" : ""}</option>`)
      .join("");
    if (forceRefresh) {
      toast(`Loaded ${state.models.length} Pi models`, "success");
    }
  } catch (err) {
    if (forceRefresh) {
      toast(`Could not fetch Pi models: ${err.message}`, "error");
    }
  }
}

// Render Status
function renderStatus() {
  const st = state.status;
  if (!st) return;

  const piVer = st.piVersion ? `Pi ${st.piVersion}` : st.piBin;
  $("service-meta").textContent = `${piVer} · ${st.dataDir}`;
  $("stat-total-jobs").textContent = st.jobsCount;
  $("stat-enabled-jobs").textContent = `${st.enabledJobsCount} enabled`;
  $("stat-active-runs").textContent = st.activeRunsCount;
  $("stat-pi-version").textContent = piVer;
  $("stat-total-runs").textContent = st.totalRunsCount;
  $("stat-tz").textContent = `Host timezone: ${st.timezone || "Local"}`;

  $("nav-jobs-count").textContent = st.jobsCount;
  $("nav-runs-count").textContent = st.totalRunsCount;

  const pill = $("active-runs-pill");
  if (st.activeRunsCount > 0) {
    pill.classList.remove("hidden");
    $("active-runs-text").textContent = `${st.activeRunsCount} running`;
  } else {
    pill.classList.add("hidden");
  }

  // Earliest next run across enabled jobs
  let earliest = null;
  for (const job of state.jobs) {
    if (!job.enabled || !job.nextRunAt) continue;
    if (!earliest || new Date(job.nextRunAt) < new Date(earliest.nextRunAt)) {
      earliest = job;
    }
  }
  if (earliest) {
    $("stat-next-run").textContent = formatRelative(earliest.nextRunAt);
    $("stat-next-job").textContent = `${earliest.name} · ${formatDateTime(earliest.nextRunAt)}`;
  } else {
    $("stat-next-run").textContent = "—";
    $("stat-next-job").textContent = "No enabled schedules";
  }
}

// Render Jobs
function renderJobs() {
  const q = state.jobsSearch.trim().toLowerCase();
  const filtered = state.jobs.filter((j) => {
    if (!q) return true;
    return (
      j.name.toLowerCase().includes(q) ||
      (j.description || "").toLowerCase().includes(q) ||
      j.schedule.toLowerCase().includes(q) ||
      j.cwd.toLowerCase().includes(q) ||
      j.prompt.toLowerCase().includes(q)
    );
  });

  const listEl = $("jobs-list");
  const emptyEl = $("jobs-empty");
  if (state.jobs.length === 0) {
    listEl.innerHTML = "";
    emptyEl.classList.remove("hidden");
    return;
  }
  emptyEl.classList.add("hidden");

  if (filtered.length === 0) {
    listEl.innerHTML = `<div class="empty-state"><p class="muted">No jobs match "${escapeHtml(state.jobsSearch)}".</p></div>`;
    return;
  }

  listEl.innerHTML = filtered
    .map((job) => {
      const pills = [`<span class="pill mono" title="${escapeHtml(job.cwd)}">📁 ${escapeHtml(job.cwd)}</span>`];
      if (job.model) pills.push(`<span class="pill mono">🤖 ${escapeHtml(job.model)}</span>`);
      if (job.thinking) pills.push(`<span class="pill">🧠 ${escapeHtml(job.thinking)}</span>`);
      if (job.skills?.length) pills.push(`<span class="pill">✦ ${job.skills.length} skill${job.skills.length > 1 ? "s" : ""}</span>`);
      if (job.approveProject) pills.push(`<span class="pill">--approve</span>`);
      if (job.noSession) pills.push(`<span class="pill">--no-session</span>`);
      if (job.activeRuns > 0) pills.push(`<span class="badge badge-running"><span class="pulse-dot"></span>${job.activeRuns} active</span>`);

      const nextText = job.enabled && job.nextRunAt
        ? `Next: <strong>${escapeHtml(formatRelative(job.nextRunAt))}</strong> <span class="muted">(${escapeHtml(formatDateTime(job.nextRunAt))})</span>`
        : `<span class="muted">Schedule paused</span>`;

      const lastRunHtml = job.lastRun
        ? `<div class="job-last-run" data-open-run="${escapeHtml(job.lastRun.id)}" title="Click to inspect latest run">
            <div>
              ${statusBadgeHtml(job.lastRun.status)}
              <span class="muted">Last run ${escapeHtml(formatRelative(job.lastRun.startedAt))}</span>
            </div>
            <div class="mono muted">${escapeHtml(formatDuration(job.lastRun.durationMs))} · Inspect →</div>
          </div>`
        : `<div class="job-last-run muted" style="cursor:default">No runs yet</div>`;

      return `
        <article class="job-card ${job.enabled ? "" : "disabled"}" data-job-id="${escapeHtml(job.id)}">
          <div class="job-card-top">
            <div>
              <h3 class="job-title">${escapeHtml(job.name)}</h3>
              ${job.description ? `<p class="job-desc">${escapeHtml(job.description)}</p>` : ""}
            </div>
            <label class="switch" title="${job.enabled ? "Disable schedule" : "Enable schedule"}">
              <input type="checkbox" class="job-toggle-input" data-toggle-job="${escapeHtml(job.id)}" ${job.enabled ? "checked" : ""}>
              <span class="slider"></span>
            </label>
          </div>

          <div class="job-schedule-row">
            <div>
              <span class="cron-expr">${escapeHtml(job.schedule)}</span>
              <span class="muted small">(${escapeHtml(job.timezone || "Local")})</span>
            </div>
            <div>${nextText}</div>
          </div>

          <div class="job-pills">${pills.join("")}</div>
          ${lastRunHtml}

          <div class="job-card-actions">
            <div class="job-card-actions-left">
              <button type="button" class="btn btn-primary btn-sm" data-run-job="${escapeHtml(job.id)}">▶ Run Now</button>
              <button type="button" class="btn btn-ghost btn-sm" data-edit-job="${escapeHtml(job.id)}">Edit</button>
              <button type="button" class="btn btn-ghost btn-sm" data-history-job="${escapeHtml(job.id)}">History</button>
            </div>
            <div class="job-card-actions-right">
              <button type="button" class="btn btn-ghost btn-sm" data-delete-job="${escapeHtml(job.id)}">Delete</button>
            </div>
          </div>
        </article>
      `;
    })
    .join("");
}

// Render Runs
function renderRunsFilterOptions() {
  const select = $("runs-filter-job");
  const cur = state.runsFilterJob;
  const known = new Map();
  for (const j of state.jobs) known.set(j.id, j.name);
  for (const r of state.runs) {
    if (!known.has(r.jobId)) known.set(r.jobId, r.jobName || r.jobId);
  }
  const options = [`<option value="">All jobs</option>`];
  for (const [id, name] of known.entries()) {
    options.push(`<option value="${escapeHtml(id)}" ${id === cur ? "selected" : ""}>${escapeHtml(name)}</option>`);
  }
  select.innerHTML = options.join("");
}

function renderRuns() {
  const filtered = state.runs.filter((r) => {
    if (state.runsFilterJob && r.jobId !== state.runsFilterJob) return false;
    if (state.runsFilterStatus && r.status !== state.runsFilterStatus) return false;
    return true;
  });

  const tbody = $("runs-tbody");
  const emptyEl = $("runs-empty");

  if (filtered.length === 0) {
    tbody.innerHTML = "";
    emptyEl.classList.remove("hidden");
    return;
  }
  emptyEl.classList.add("hidden");

  tbody.innerHTML = filtered
    .map((r) => {
      const dur = r.status === "running"
        ? formatDuration(Date.now() - new Date(r.startedAt).getTime())
        : formatDuration(r.durationMs);
      const toolsCount = r.toolCalls?.length || 0;
      const actionBtn = r.status === "running"
        ? `<button type="button" class="btn btn-danger btn-sm" data-cancel-run="${escapeHtml(r.id)}">Cancel</button>`
        : `<button type="button" class="btn btn-ghost btn-sm" data-delete-run="${escapeHtml(r.id)}">Delete</button>`;

      return `
        <tr data-open-run="${escapeHtml(r.id)}">
          <td>${statusBadgeHtml(r.status)}</td>
          <td><strong>${escapeHtml(r.jobName || r.jobId)}</strong></td>
          <td><span class="pill">${escapeHtml(r.trigger)}</span></td>
          <td title="${escapeHtml(r.startedAt)}">${escapeHtml(formatDateTime(r.startedAt))} <span class="muted small">(${escapeHtml(formatRelative(r.startedAt))})</span></td>
          <td class="mono">${escapeHtml(dur)}</td>
          <td class="mono">${toolsCount}</td>
          <td class="mono">${escapeHtml(formatTokens(r.usage))}</td>
          <td class="col-actions">${actionBtn}</td>
        </tr>
      `;
    })
    .join("");
}

// View Switching
function switchView(view) {
  state.view = view;
  document.querySelectorAll(".nav-tab").forEach((btn) => {
    btn.classList.toggle("active", btn.dataset.view === view);
  });
  $("view-jobs").classList.toggle("hidden", view !== "jobs");
  $("view-runs").classList.toggle("hidden", view !== "runs");
}

// Job Modal
function openJobModal(job = null) {
  loadPiModels(false);
  $("job-form-error").classList.add("hidden");

  const isEdit = Boolean(job);
  $("job-modal-title").textContent = isEdit ? `Edit Job — ${job.name}` : "New Scheduled Job";
  $("template-bar").classList.toggle("hidden", isEdit);

  $("job-id").value = job?.id || "";
  $("job-name").value = job?.name || "";
  $("job-description").value = job?.description || "";
  $("job-schedule").value = job?.schedule || "30 3 * * *";
  $("job-timezone").value = job?.timezone || "Local";
  $("job-enabled").checked = job ? Boolean(job.enabled) : true;
  $("job-cwd").value = job?.cwd || "~";
  $("job-prompt").value = job?.prompt || "";
  $("job-model").value = job?.model || "";
  $("job-thinking").value = job?.thinking || "";
  $("job-tools").value = job?.tools || "";
  $("job-exclude-tools").value = job?.excludeTools || "";
  $("job-skills").value = (job?.skills || []).join("\n");
  $("job-append-system").value = job?.appendSystemPrompt || "";
  $("job-approve").checked = Boolean(job?.approveProject);
  $("job-no-session").checked = Boolean(job?.noSession);
  $("job-timeout").value = job?.timeoutSeconds || 1800;
  $("job-concurrency").value = job?.concurrencyPolicy || "forbid";
  $("job-extra-args").value = (job?.extraArgs || []).join("\n");
  $("job-env").value = job?.env
    ? Object.entries(job.env).map(([k, v]) => `${k}=${v}`).join("\n")
    : "";

  $("job-modal").classList.remove("hidden");
  $("job-name").focus();
  updateCronPreview();
}

function closeJobModal() {
  $("job-modal").classList.add("hidden");
}

function applyTemplate(key) {
  const tpl = TEMPLATES[key];
  if (!tpl) return;
  $("job-name").value = tpl.name;
  $("job-description").value = tpl.description;
  $("job-schedule").value = tpl.schedule;
  $("job-timezone").value = tpl.timezone;
  $("job-thinking").value = tpl.thinking;
  $("job-timeout").value = tpl.timeoutSeconds;
  $("job-concurrency").value = tpl.concurrencyPolicy;
  $("job-prompt").value = tpl.prompt;
  updateCronPreview();
}

async function updateCronPreview() {
  const schedule = $("job-schedule").value.trim();
  const timezone = $("job-timezone").value.trim() || "Local";
  const box = $("cron-preview");

  if (!schedule) {
    box.className = "cron-preview muted";
    box.textContent = "Enter a 5-field crontab expression (min hour dom month dow) or @daily / @hourly / @every 30m.";
    return;
  }

  try {
    const res = await api("/api/cron/preview", {
      method: "POST",
      body: JSON.stringify({ schedule, timezone, count: 5 }),
    });
    if (!res.valid) {
      box.className = "cron-preview error";
      box.textContent = `Invalid schedule: ${res.error}`;
      return;
    }
    box.className = "cron-preview";
    const items = (res.nextRuns || [])
      .map((iso) => `<span class="cron-preview-item">${escapeHtml(formatDateTime(iso))}</span>`)
      .join("");
    box.innerHTML = `<div><strong>Next 5 runs</strong> <span class="muted">(${escapeHtml(res.timezone)})</span></div><div class="cron-preview-list">${items}</div>`;
  } catch (err) {
    box.className = "cron-preview error";
    box.textContent = err.message;
  }
}

function scheduleCronPreview() {
  clearTimeout(state.cronPreviewTimer);
  state.cronPreviewTimer = setTimeout(updateCronPreview, 220);
}

function parseLines(text) {
  return text
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function parseEnvLines(text) {
  const env = {};
  for (const line of parseLines(text)) {
    const idx = line.indexOf("=");
    if (idx <= 0) {
      throw new Error(`Invalid environment line "${line}" — expected KEY=VALUE`);
    }
    env[line.slice(0, idx).trim()] = line.slice(idx + 1);
  }
  return env;
}

async function handleJobFormSubmit(e) {
  e.preventDefault();
  const errBox = $("job-form-error");
  errBox.classList.add("hidden");

  let env = {};
  try {
    env = parseEnvLines($("job-env").value);
  } catch (err) {
    errBox.textContent = err.message;
    errBox.classList.remove("hidden");
    return;
  }

  const payload = {
    name: $("job-name").value.trim(),
    description: $("job-description").value.trim(),
    enabled: $("job-enabled").checked,
    schedule: $("job-schedule").value.trim(),
    timezone: $("job-timezone").value.trim() || "Local",
    cwd: $("job-cwd").value.trim(),
    prompt: $("job-prompt").value.trim(),
    model: $("job-model").value.trim(),
    thinking: $("job-thinking").value,
    tools: $("job-tools").value.trim(),
    excludeTools: $("job-exclude-tools").value.trim(),
    skills: parseLines($("job-skills").value),
    appendSystemPrompt: $("job-append-system").value.trim(),
    approveProject: $("job-approve").checked,
    noSession: $("job-no-session").checked,
    timeoutSeconds: parseInt($("job-timeout").value, 10) || 1800,
    concurrencyPolicy: $("job-concurrency").value,
    extraArgs: parseLines($("job-extra-args").value),
    env,
  };

  const id = $("job-id").value;
  const saveBtn = $("job-save-btn");
  saveBtn.disabled = true;

  try {
    if (id) {
      await api(`/api/jobs/${encodeURIComponent(id)}`, {
        method: "PUT",
        body: JSON.stringify(payload),
      });
      toast("Job updated", "success");
    } else {
      await api("/api/jobs", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      toast("Job created", "success");
    }
    closeJobModal();
    await refreshAll();
  } catch (err) {
    errBox.textContent = err.message;
    errBox.classList.remove("hidden");
  } finally {
    saveBtn.disabled = false;
  }
}

// Job Actions
async function toggleJobEnabled(id, enabled) {
  try {
    await api(`/api/jobs/${encodeURIComponent(id)}/toggle`, {
      method: "POST",
      body: JSON.stringify({ enabled }),
    });
    toast(enabled ? "Job schedule enabled" : "Job schedule paused", "success");
    await refreshAll();
  } catch (err) {
    toast(`Toggle failed: ${err.message}`, "error");
    await refreshAll();
  }
}

async function triggerJobNow(id) {
  try {
    const run = await api(`/api/jobs/${encodeURIComponent(id)}/run`, { method: "POST" });
    toast(`Started run for ${run.jobName}`, "success");
    await refreshAll();
    openRunDrawer(run.id);
  } catch (err) {
    toast(`Could not start run: ${err.message}`, "error");
  }
}

async function deleteJob(id) {
  const job = state.jobs.find((j) => j.id === id);
  if (!confirm(`Delete scheduled job "${job?.name || id}"? Past run logs will remain inspectable.`)) {
    return;
  }
  try {
    await api(`/api/jobs/${encodeURIComponent(id)}`, { method: "DELETE" });
    toast("Job deleted", "success");
    await refreshAll();
  } catch (err) {
    toast(`Delete failed: ${err.message}`, "error");
  }
}

async function cancelRun(runId) {
  try {
    await api(`/api/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST" });
    toast("Cancellation signal sent", "info");
    await refreshAll();
  } catch (err) {
    toast(`Cancel failed: ${err.message}`, "error");
  }
}

async function deleteRun(runId) {
  if (!confirm("Delete this run and its event log?")) return;
  try {
    await api(`/api/runs/${encodeURIComponent(runId)}`, { method: "DELETE" });
    toast("Run deleted", "success");
    if (state.activeRun?.id === runId) closeRunDrawer();
    await refreshAll();
  } catch (err) {
    toast(`Delete failed: ${err.message}`, "error");
  }
}

// Run Inspector & Live SSE Transcript Reconstruction
function createTranscriptState() {
  return {
    items: [],          // ordered display items: user, assistant, tool, notice
    currentAssistant: null,
    toolsById: new Map(),
  };
}

function extractMessageContent(content) {
  if (typeof content === "string") {
    return { text: content, thinking: "" };
  }
  if (!Array.isArray(content)) return { text: "", thinking: "" };
  const texts = [];
  const thinkings = [];
  for (const blk of content) {
    if (!blk || typeof blk !== "object") continue;
    if (blk.type === "text" && blk.text) texts.push(blk.text);
    if (blk.type === "thinking" && blk.thinking) thinkings.push(blk.thinking);
  }
  return { text: texts.join("\n\n"), thinking: thinkings.join("\n\n") };
}

function extractToolResultText(res) {
  if (!res) return "";
  if (typeof res === "string") return res;
  if (Array.isArray(res.content)) {
    return res.content
      .map((b) => (b?.type === "text" ? b.text : JSON.stringify(b)))
      .join("\n");
  }
  return JSON.stringify(res, null, 2);
}

function summarizeArgs(args) {
  if (!args || typeof args !== "object") return "";
  for (const k of ["command", "path", "file_path", "pattern", "query", "url"]) {
    if (typeof args[k] === "string" && args[k].trim()) {
      return args[k].trim().replace(/\s+/g, " ").slice(0, 110);
    }
  }
  return JSON.stringify(args).slice(0, 100);
}

function ingestPiEvent(ts, ev) {
  if (!ev || typeof ev !== "object") return;

  switch (ev.type) {
    case "session":
      if (state.activeRun && ev.id) {
        state.activeRun.piSessionId = ev.id;
      }
      break;

    case "message_start": {
      const role = ev.message?.role;
      if (role === "user") {
        const { text } = extractMessageContent(ev.message.content);
        if (text) {
          ts.items.push({ kind: "user", text });
        }
      } else if (role === "assistant") {
        const item = {
          kind: "assistant",
          textBlocks: new Map(),
          thinkingBlocks: new Map(),
          finalText: "",
          finalThinking: "",
          model: ev.message.model || "",
          stopReason: ev.message.stopReason || "",
          errorMessage: "",
          streaming: true,
        };
        ts.currentAssistant = item;
        ts.items.push(item);
      }
      break;
    }

    case "message_update": {
      if (!ts.currentAssistant) {
        const item = {
          kind: "assistant",
          textBlocks: new Map(),
          thinkingBlocks: new Map(),
          finalText: "",
          finalThinking: "",
          model: "",
          stopReason: "",
          errorMessage: "",
          streaming: true,
        };
        ts.currentAssistant = item;
        ts.items.push(item);
      }
      const ame = ev.assistantMessageEvent;
      if (!ame) break;
      const idx = ame.contentIndex ?? 0;
      if (ame.type === "text_delta" && typeof ame.delta === "string") {
        ts.currentAssistant.textBlocks.set(idx, (ts.currentAssistant.textBlocks.get(idx) || "") + ame.delta);
      } else if (ame.type === "text_end" && typeof ame.content === "string") {
        ts.currentAssistant.textBlocks.set(idx, ame.content);
      } else if (ame.type === "thinking_delta" && typeof ame.delta === "string") {
        ts.currentAssistant.thinkingBlocks.set(idx, (ts.currentAssistant.thinkingBlocks.get(idx) || "") + ame.delta);
      } else if (ame.type === "thinking_end" && typeof ame.content === "string") {
        ts.currentAssistant.thinkingBlocks.set(idx, ame.content);
      }
      break;
    }

    case "message_end": {
      const msg = ev.message;
      if (!msg) break;
      if (msg.role === "assistant") {
        const { text, thinking } = extractMessageContent(msg.content);
        if (!ts.currentAssistant) {
          const item = {
            kind: "assistant",
            textBlocks: new Map(),
            thinkingBlocks: new Map(),
            finalText: text,
            finalThinking: thinking,
            model: msg.model || "",
            stopReason: msg.stopReason || "",
            errorMessage: msg.errorMessage || "",
            streaming: false,
          };
          ts.items.push(item);
        } else {
          ts.currentAssistant.finalText = text;
          ts.currentAssistant.finalThinking = thinking;
          ts.currentAssistant.model = msg.model || ts.currentAssistant.model;
          ts.currentAssistant.stopReason = msg.stopReason || "";
          ts.currentAssistant.errorMessage = msg.errorMessage || "";
          ts.currentAssistant.streaming = false;
          ts.currentAssistant = null;
        }
        if (state.activeRun && msg.model) {
          state.activeRun.model = msg.provider && !msg.model.includes("/")
            ? `${msg.provider}/${msg.model}`
            : msg.model;
        }
      }
      break;
    }

    case "tool_execution_start": {
      const tool = {
        kind: "tool",
        id: ev.toolCallId || `tool_${ts.items.length}`,
        name: ev.toolName || "tool",
        args: ev.args,
        summary: summarizeArgs(ev.args),
        output: "",
        status: "running",
        durationMs: null,
      };
      ts.toolsById.set(tool.id, tool);
      ts.items.push(tool);
      break;
    }

    case "tool_execution_update": {
      const tool = ts.toolsById.get(ev.toolCallId);
      if (tool) {
        tool.output = extractToolResultText(ev.partialResult);
      }
      break;
    }

    case "tool_execution_end": {
      let tool = ts.toolsById.get(ev.toolCallId);
      if (!tool) {
        tool = {
          kind: "tool",
          id: ev.toolCallId || `tool_${ts.items.length}`,
          name: ev.toolName || "tool",
          args: null,
          summary: "",
          output: "",
          status: "ok",
          durationMs: null,
        };
        ts.toolsById.set(tool.id, tool);
        ts.items.push(tool);
      }
      tool.status = ev.isError ? "error" : "ok";
      tool.durationMs = ev.durationMs ?? null;
      tool.output = extractToolResultText(ev.result);
      break;
    }

    case "auto_retry_start":
      ts.items.push({
        kind: "notice",
        role: "system",
        title: `Auto-retry ${ev.attempt}/${ev.maxAttempts}`,
        text: `${ev.errorMessage || "Retrying"} (delay ${ev.delayMs || 0}ms)`,
      });
      break;

    case "compaction_start":
      ts.items.push({
        kind: "notice",
        role: "system",
        title: "Compaction started",
        text: `Reason: ${ev.reason || "threshold"}`,
      });
      break;

    case "stderr":
    case "error":
    case "stdout":
      ts.items.push({
        kind: "notice",
        role: ev.type === "stdout" ? "system" : "stderr",
        title: ev.type,
        text: ev.text || "",
      });
      break;
  }
}

function renderTranscript() {
  const ts = state.transcriptState;
  const feed = $("transcript-feed");
  if (!ts || ts.items.length === 0) {
    feed.innerHTML = state.activeRun?.status === "running"
      ? `<div class="muted">Waiting for Pi events…</div>`
      : `<div class="muted">No transcript events recorded for this run.</div>`;
    return;
  }

  // Preserve open state of details elements by data-key
  const openKeys = new Set();
  feed.querySelectorAll("details[open][data-key]").forEach((d) => openKeys.add(d.dataset.key));

  const html = ts.items.map((item, i) => {
    if (item.kind === "user") {
      return `
        <div class="msg-card">
          <div class="msg-header"><span class="msg-role-user">User Prompt</span></div>
          <div class="msg-body">${escapeHtml(item.text)}</div>
        </div>
      `;
    }
    if (item.kind === "assistant") {
      const text = item.finalText || Array.from(item.textBlocks.entries()).sort((a, b) => a[0] - b[0]).map(([, v]) => v).join("\n\n");
      const thinking = item.finalThinking || Array.from(item.thinkingBlocks.entries()).sort((a, b) => a[0] - b[0]).map(([, v]) => v).join("\n\n");
      if (!text && !thinking && !item.errorMessage) return "";
      const tKey = `think-${i}`;
      const thinkingHtml = thinking
        ? `<details class="thinking-details" data-key="${tKey}" ${openKeys.has(tKey) ? "open" : ""}>
            <summary>Thinking (${thinking.length} chars)</summary>
            <div class="thinking-body">${escapeHtml(thinking)}</div>
          </details>`
        : "";
      const errHtml = item.errorMessage
        ? `<div class="alert alert-error" style="margin:0 12px 12px">${escapeHtml(item.errorMessage)}</div>`
        : "";
      return `
        <div class="msg-card">
          <div class="msg-header">
            <span class="msg-role-assistant">Assistant ${item.streaming ? "(streaming…)" : ""}</span>
            <span class="mono muted small">${escapeHtml(item.model || "")}</span>
          </div>
          ${thinkingHtml}
          ${text ? `<div class="msg-body">${escapeHtml(text)}</div>` : ""}
          ${errHtml}
        </div>
      `;
    }
    if (item.kind === "tool") {
      const key = `tool-${item.id}`;
      const badgeClass = item.status === "error" ? "badge-failed" : item.status === "ok" ? "badge-succeeded" : "badge-running";
      const dur = item.durationMs != null ? `${formatDuration(item.durationMs)}` : "";
      const argsStr = item.args ? JSON.stringify(item.args, null, 2) : "";
      return `
        <details class="tool-card" data-key="${escapeHtml(key)}" ${openKeys.has(key) ? "open" : ""}>
          <summary>
            <div class="tool-card-left">
              <span class="badge ${badgeClass}">${escapeHtml(item.status)}</span>
              <span class="tool-name">${escapeHtml(item.name)}</span>
              <span class="tool-summary">${escapeHtml(item.summary)}</span>
            </div>
            <span class="mono muted small">${escapeHtml(dur)}</span>
          </summary>
          <div class="tool-body">
            ${argsStr ? `<div><div class="small muted">Arguments</div><pre class="code-block">${escapeHtml(argsStr)}</pre></div>` : ""}
            ${item.output ? `<div><div class="small muted">Output</div><pre class="code-block">${escapeHtml(item.output)}</pre></div>` : ""}
          </div>
        </details>
      `;
    }
    if (item.kind === "notice") {
      return `
        <div class="msg-card">
          <div class="msg-header"><span class="msg-role-${escapeHtml(item.role)}">${escapeHtml(item.title)}</span></div>
          <div class="msg-body mono small">${escapeHtml(item.text)}</div>
        </div>
      `;
    }
    return "";
  }).join("");

  feed.innerHTML = html;

  if ($("follow-stream").checked && state.activeRunTab === "transcript") {
    const body = $("drawer-body");
    body.scrollTop = body.scrollHeight;
  }
}

function renderRawJsonl() {
  const q = $("raw-search").value.trim().toLowerCase();
  const filtered = q
    ? state.rawEvents.filter((line) => line.toLowerCase().includes(q))
    : state.rawEvents;
  $("raw-event-count").textContent = state.rawEvents.length;
  $("raw-jsonl").textContent = filtered.join("\n") || "(no events)";
}

function renderDrawerHeaderAndMeta() {
  const r = state.activeRun;
  if (!r) return;

  $("drawer-run-title").textContent = r.jobName || r.jobId;
  $("drawer-run-id").textContent = r.id;

  const badge = $("drawer-status-badge");
  badge.className = `badge badge-${r.status}`;
  badge.innerHTML = `${r.status === "running" ? '<span class="pulse-dot"></span>' : ""}${escapeHtml(r.status.replace(/_/g, " "))}`;

  const isRunning = r.status === "running";
  $("drawer-cancel-btn").classList.toggle("hidden", !isRunning);
  $("drawer-delete-btn").classList.toggle("hidden", isRunning);

  const dur = isRunning
    ? formatDuration(Date.now() - new Date(r.startedAt).getTime())
    : formatDuration(r.durationMs);

  const metaItems = [
    ["Trigger", r.trigger],
    ["Started", formatDateTime(r.startedAt)],
    ["Duration", dur],
    ["Exit Code", r.exitCode != null ? String(r.exitCode) : "—"],
    ["Model", r.model || "default"],
    ["Tokens / Cost", formatTokens(r.usage)],
    ["Pi Session", r.piSessionId ? r.piSessionId.slice(0, 12) : "—"],
  ];

  $("drawer-meta").innerHTML = metaItems
    .map(([k, v]) => `<div class="meta-item"><span class="meta-label">${escapeHtml(k)}</span><span class="meta-val">${escapeHtml(v)}</span></div>`)
    .join("");

  const errEl = $("drawer-error");
  if (r.errorMessage) {
    errEl.textContent = r.errorMessage;
    errEl.classList.remove("hidden");
  } else {
    errEl.classList.add("hidden");
  }

  $("config-command").textContent = (r.command || []).map(shellEscape).join(" ");
  $("config-cwd").textContent = r.cwd || "";
  $("config-prompt").textContent = r.prompt || "";
}

let renderScheduled = false;
function scheduleTranscriptRender() {
  if (renderScheduled) return;
  renderScheduled = true;
  requestAnimationFrame(() => {
    renderScheduled = false;
    renderTranscript();
    renderRawJsonl();
    renderDrawerHeaderAndMeta();
  });
}

function closeEventStream() {
  if (state.eventSource) {
    state.eventSource.close();
    state.eventSource = null;
  }
  if (state.durationTimer) {
    clearInterval(state.durationTimer);
    state.durationTimer = null;
  }
}

async function openRunDrawer(runId) {
  closeEventStream();
  state.rawEvents = [];
  state.transcriptState = createTranscriptState();
  switchRunTab("transcript");
  $("raw-search").value = "";
  $("follow-stream").checked = true;
  $("run-drawer-backdrop").classList.remove("hidden");

  try {
    state.activeRun = await api(`/api/runs/${encodeURIComponent(runId)}`);
    renderDrawerHeaderAndMeta();
    renderTranscript();
    renderRawJsonl();
  } catch (err) {
    toast(`Could not load run: ${err.message}`, "error");
    closeRunDrawer();
    return;
  }

  // Tick duration live while running
  state.durationTimer = setInterval(() => {
    if (state.activeRun?.status === "running") {
      renderDrawerHeaderAndMeta();
    }
  }, 1000);

  const es = new EventSource(`/api/runs/${encodeURIComponent(runId)}/stream`);
  state.eventSource = es;

  es.addEventListener("run", (e) => {
    try {
      state.activeRun = JSON.parse(e.data);
      renderDrawerHeaderAndMeta();
    } catch { /* ignore */ }
  });

  es.addEventListener("pi", (e) => {
    state.rawEvents.push(e.data);
    try {
      const ev = JSON.parse(e.data);
      ingestPiEvent(state.transcriptState, ev);
    } catch { /* ignore */ }
    scheduleTranscriptRender();
  });

  es.addEventListener("done", (e) => {
    try {
      state.activeRun = JSON.parse(e.data);
    } catch { /* ignore */ }
    closeEventStream();
    renderDrawerHeaderAndMeta();
    renderTranscript();
    renderRawJsonl();
    refreshAll();
  });

  es.onerror = () => {
    // If stream closes cleanly after done, eventSource is already null.
    if (state.eventSource === es && state.activeRun?.status !== "running") {
      closeEventStream();
    }
  };
}

function closeRunDrawer() {
  closeEventStream();
  state.activeRun = null;
  $("run-drawer-backdrop").classList.add("hidden");
}

function switchRunTab(tab) {
  state.activeRunTab = tab;
  document.querySelectorAll("[data-run-tab]").forEach((btn) => {
    btn.classList.toggle("active", btn.dataset.runTab === tab);
  });
  $("run-tab-transcript").classList.toggle("hidden", tab !== "transcript");
  $("run-tab-raw").classList.toggle("hidden", tab !== "raw");
  $("run-tab-config").classList.toggle("hidden", tab !== "config");
  $("follow-wrap").classList.toggle("hidden", tab !== "transcript");
}

// Event Listeners
function bindEvents() {
  $("theme-toggle").addEventListener("click", toggleTheme);

  document.querySelectorAll(".nav-tab").forEach((btn) => {
    btn.addEventListener("click", () => switchView(btn.dataset.view));
  });

  $("new-job-btn").addEventListener("click", () => openJobModal(null));
  $("empty-new-job-btn").addEventListener("click", () => openJobModal(null));
  $("refresh-jobs-btn").addEventListener("click", refreshAll);
  $("refresh-runs-btn").addEventListener("click", refreshAll);

  $("jobs-search").addEventListener("input", (e) => {
    state.jobsSearch = e.target.value;
    renderJobs();
  });

  $("runs-filter-job").addEventListener("change", (e) => {
    state.runsFilterJob = e.target.value;
    renderRuns();
  });

  $("runs-filter-status").addEventListener("change", (e) => {
    state.runsFilterStatus = e.target.value;
    renderRuns();
  });

  // Delegated clicks on Jobs list
  $("jobs-list").addEventListener("click", (e) => {
    const runBtn = e.target.closest("[data-run-job]");
    if (runBtn) {
      triggerJobNow(runBtn.dataset.runJob);
      return;
    }
    const editBtn = e.target.closest("[data-edit-job]");
    if (editBtn) {
      const job = state.jobs.find((j) => j.id === editBtn.dataset.editJob);
      if (job) openJobModal(job);
      return;
    }
    const histBtn = e.target.closest("[data-history-job]");
    if (histBtn) {
      state.runsFilterJob = histBtn.dataset.historyJob;
      $("runs-filter-job").value = state.runsFilterJob;
      switchView("runs");
      renderRuns();
      return;
    }
    const delBtn = e.target.closest("[data-delete-job]");
    if (delBtn) {
      deleteJob(delBtn.dataset.deleteJob);
      return;
    }
    const openRun = e.target.closest("[data-open-run]");
    if (openRun) {
      openRunDrawer(openRun.dataset.openRun);
    }
  });

  $("jobs-list").addEventListener("change", (e) => {
    const toggle = e.target.closest("[data-toggle-job]");
    if (toggle) {
      toggleJobEnabled(toggle.dataset.toggleJob, toggle.checked);
    }
  });

  // Delegated clicks on Runs table
  $("runs-tbody").addEventListener("click", (e) => {
    const cancelBtn = e.target.closest("[data-cancel-run]");
    if (cancelBtn) {
      e.stopPropagation();
      cancelRun(cancelBtn.dataset.cancelRun);
      return;
    }
    const delBtn = e.target.closest("[data-delete-run]");
    if (delBtn) {
      e.stopPropagation();
      deleteRun(delBtn.dataset.deleteRun);
      return;
    }
    const row = e.target.closest("tr[data-open-run]");
    if (row) {
      openRunDrawer(row.dataset.openRun);
    }
  });

  // Job Modal controls
  $("job-modal-close").addEventListener("click", closeJobModal);
  $("job-cancel-btn").addEventListener("click", closeJobModal);
  $("job-modal").addEventListener("click", (e) => {
    if (e.target === $("job-modal")) closeJobModal();
  });
  $("job-form").addEventListener("submit", handleJobFormSubmit);
  $("job-schedule").addEventListener("input", scheduleCronPreview);
  $("job-timezone").addEventListener("input", scheduleCronPreview);
  $("refresh-models-btn").addEventListener("click", () => loadPiModels(true));

  document.querySelectorAll("[data-cron]").forEach((btn) => {
    btn.addEventListener("click", () => {
      $("job-schedule").value = btn.dataset.cron;
      updateCronPreview();
    });
  });

  document.querySelectorAll("[data-template]").forEach((btn) => {
    btn.addEventListener("click", () => applyTemplate(btn.dataset.template));
  });

  // Drawer controls
  $("drawer-close-btn").addEventListener("click", closeRunDrawer);
  $("run-drawer-backdrop").addEventListener("click", (e) => {
    if (e.target === $("run-drawer-backdrop")) closeRunDrawer();
  });
  $("drawer-cancel-btn").addEventListener("click", () => {
    if (state.activeRun) cancelRun(state.activeRun.id);
  });
  $("drawer-rerun-btn").addEventListener("click", () => {
    if (state.activeRun) triggerJobNow(state.activeRun.jobId);
  });
  $("drawer-delete-btn").addEventListener("click", () => {
    if (state.activeRun) deleteRun(state.activeRun.id);
  });

  document.querySelectorAll("[data-run-tab]").forEach((btn) => {
    btn.addEventListener("click", () => switchRunTab(btn.dataset.runTab));
  });

  $("raw-search").addEventListener("input", renderRawJsonl);
  $("copy-raw-btn").addEventListener("click", async () => {
    await navigator.clipboard.writeText(state.rawEvents.join("\n"));
    toast("Copied raw JSONL to clipboard", "success");
  });
  $("copy-cmd-btn").addEventListener("click", async () => {
    await navigator.clipboard.writeText($("config-command").textContent);
    toast("Copied command to clipboard", "success");
  });
  $("copy-prompt-btn").addEventListener("click", async () => {
    await navigator.clipboard.writeText($("config-prompt").textContent);
    toast("Copied prompt to clipboard", "success");
  });

  // Keyboard shortcuts
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      if (!$("run-drawer-backdrop").classList.contains("hidden")) {
        closeRunDrawer();
      } else if (!$("job-modal").classList.contains("hidden")) {
        closeJobModal();
      }
    }
  });
}

// Boot
initTheme();
bindEvents();
refreshAll();

// Periodic background refresh (faster when runs are active)
setInterval(() => {
  if (document.hidden) return;
  refreshAll();
}, 10_000);
