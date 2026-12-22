// agent-fleet console (V0.6). Talks only to the documented hub API
// (protocol.md §5): snapshot + change stream for state, REST for actions.
// Everything rendered from the hub is escaped with esc().
//
// Layout: toolbar filters · conversation list · conversation · features and
// details. No counts in navigation: state is shown with colour dots and
// pills, and the list itself is the answer to "what is going on".

import { Terminal } from "./term.js";

const $ = (sel, root = document) => root.querySelector(sel);
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

const S = {
  token: localStorage.getItem("fleet.token") || "",
  user: localStorage.getItem("fleet.user") || "",
  nodes: new Map(), mgroups: new Map(), goals: new Map(), projects: new Map(),
  sessions: new Map(), approvals: new Map(), profiles: new Map(), secrets: new Map(),
  cursor: 0, hubId: "", ws: null, wsRetry: 0,
  filter: { status: "all", origin: "", node: "", agent: "", project: "", goal: "", mgrp: "", q: "" },
  view: "empty", // empty | session | new
  machine: localStorage.getItem("fleet.machine") || "", // "" = all machines
  selected: null,
};

// ---------------------------------------------------------------- icons
const ICONS = {
  plus: "M12 5v14M5 12h14",
  search: "M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14zM20 20l-4-4",
  send: "M12 19V5M6 11l6-6 6 6",
  pause: "M9 6v12M15 6v12",
  play: "M8 5.5v13l10.5-6.5z",
  stop: "M7 7h10v10H7z",
  node: "M4 5h16v10H4zM9 19h6M12 15v4",
  group: "M3 7h7v7H3zM14 7h7v7h-7zM8.5 18h7",
  target: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM12 12h.01",
  folder: "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z",
  key: "M15 9a3 3 0 1 1-6 0 3 3 0 0 1 6 0zM12 12v8M12 16h3M12 19h2",
  power: "M12 3v8M6.3 6.3a8 8 0 1 0 11.4 0",
  sidebar: "M4 5h16v14H4zM15 5v14",
  back: "M15 6l-6 6 6 6",
  batch: "M4 7h16M4 12h16M4 17h10",
  chevron: "M7 10l5 5 5-5",
  edit: "M4 20h4L19 9l-4-4L4 16zM14 6l4 4",
  archive: "M4 5h16v4H4zM5 9v10h14V9M10 13h4",
  keyboard: "M3 7h18v10H3zM7 11h.01M11 11h.01M15 11h.01M7 14h10",
  bell: "M6 16V11a6 6 0 1 1 12 0v5l1.5 2h-15zM10 20.5a2 2 0 0 0 4 0",
  tools: "M14.7 6.3a4 4 0 0 0-5.4 5.4L4 17v3h3l5.3-5.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.8-.8-.8-2.8z",
  check: "M5 12.5l4.5 4.5L19 7",
};
const icon = (name) => `<svg class="i" viewBox="0 0 24 24" aria-hidden="true"><path d="${ICONS[name]}"/></svg>`;

// ---------------------------------------------------------------- labels
const STATE_LABEL = {
  pending: "排队中", starting: "启动中", running: "运行中", awaiting_approval: "待审批", awaiting_input: "待输入",
  idle: "已完成", failed: "失败", lost: "已中断", stopping: "停止中", stopped: "已停止",
};
const STATUS_TABS = [["all", "全部"], ["attention", "需要处理"], ["running", "进行中"], ["completed", "已完成"], ["archived", "已归档"]];
const AGENT_LABEL = { claude_code: "Claude Code", codex: "Codex", zcode: "Zcode", deepseek_harness: "DeepSeek Harness", pty: "PTY", fake: "Fake（测试）" };
const attention = (st) =>
  st === "awaiting_approval" || st === "awaiting_input" ? "waiting"
  : st === "failed" || st === "lost" ? "error"
  : st === "idle" || st === "stopped" ? "completed" : "running";
// Agents are an open set (V0.8): a node reports a display name for agents
// the console has no label for.
const agentName = (k) => AGENT_LABEL[k] || reportedName(k) || k;
const reportedName = (k) => {
  for (const n of S.nodes.values()) for (const a of n.agents || []) if (a.kind === k && a.name) return a.name;
  return "";
};
const nodeName = (id) => S.nodes.get(id)?.name || id?.slice(-6) || "?";
const projectName = (id) => S.projects.get(id)?.name || "—";
const isObserved = (s) => s.origin === "observed";
const ago = (t) => {
  const s = Math.max(0, (Date.now() - new Date(t)) / 1000);
  if (s < 60) return "刚刚";
  if (s < 3600) return `${Math.floor(s / 60)} 分钟`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小时`;
  if (s < 7 * 86400) return `${Math.floor(s / 86400)} 天`;
  return new Date(t).toLocaleDateString();
};
const uuid = () => crypto.randomUUID ? crypto.randomUUID() : String(Math.random()).slice(2);

function toast(msg) {
  document.querySelectorAll(".toast").forEach((t) => t.remove());
  const el = document.createElement("div");
  el.className = "toast";
  el.setAttribute("role", "status");
  el.textContent = msg;
  document.body.append(el);
  setTimeout(() => el.remove(), 3000);
}

// ---------------------------------------------------------------- API
async function api(method, path, body, headers = {}) {
  const r = await fetch(path, {
    method,
    headers: { Authorization: "Bearer " + S.token, "Content-Type": "application/json", ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* non-JSON */ }
  if (r.status === 401) { showLogin("登录已失效，请重新登录"); throw new Error("unauthorized"); }
  if (!r.ok) {
    const err = new Error(data?.error?.message || `HTTP ${r.status}`);
    err.code = data?.error?.code;
    err.details = data?.error?.details || {};
    throw err;
  }
  return data;
}

// ---------------------------------------------------------------- local cache
// The console keeps what it has seen in IndexedDB (V0.6): the entities with
// their change-feed cursor, and each opened conversation with its own
// cursor. A reload renders from the cache at once and then fetches only what
// changed since. The cache belongs to one user on one hub (hub_id) and is
// wiped on logout or when either differs: conversations can be sensitive.
const CACHE_VERSION = 3; // V0.8: agent profiles, secrets (names only)
const CONV_KEEP = 200; // conversations kept, most recently opened first
let dbp = null;
function idb() {
  if (!("indexedDB" in window)) return Promise.reject(new Error("no IndexedDB"));
  return dbp ??= new Promise((resolve, reject) => {
    const req = indexedDB.open("agent-fleet", 1);
    req.onupgradeneeded = () => {
      req.result.createObjectStore("kv");
      req.result.createObjectStore("conv");
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}
async function idbDo(store, mode, fn) {
  const db = await idb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(store, mode);
    const req = fn(tx.objectStore(store));
    tx.oncomplete = () => resolve(req?.result);
    tx.onerror = tx.onabort = () => reject(tx.error);
  });
}
const cacheGet = (store, key) => idbDo(store, "readonly", (os) => os.get(key)).catch(() => undefined);
const cachePut = (store, key, val) => idbDo(store, "readwrite", (os) => os.put(val, key)).catch(() => {});
async function cacheClear() {
  await idbDo("kv", "readwrite", (os) => os.clear()).catch(() => {});
  await idbDo("conv", "readwrite", (os) => os.clear()).catch(() => {});
}

let saveTimer = null;
function saveSoon() {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(() => cachePut("kv", "state", {
    v: CACHE_VERSION, owner: S.user, hubId: S.hubId, cursor: S.cursor, emergency: S.emergency, savedAt: Date.now(),
    nodes: [...S.nodes.values()], mgroups: [...S.mgroups.values()], goals: [...S.goals.values()],
    projects: [...S.projects.values()], sessions: [...S.sessions.values()], approvals: [...S.approvals.values()],
    profiles: [...S.profiles.values()], secrets: [...S.secrets.values()],
  }), 800);
}

// restoreCache fills S from IndexedDB; false when there is nothing usable.
async function restoreCache() {
  const c = await cacheGet("kv", "state");
  if (!c || c.v !== CACHE_VERSION || c.owner !== S.user || !c.hubId) return false;
  upsert(S.nodes, c.nodes); upsert(S.mgroups, c.mgroups); upsert(S.goals, c.goals);
  upsert(S.projects, c.projects); upsert(S.sessions, c.sessions); upsert(S.approvals, c.approvals);
  upsert(S.profiles, c.profiles);
  upsertBy(S.secrets, c.secrets, "name");
  S.emergency = c.emergency;
  S.cursor = c.cursor;
  S.hubId = c.hubId;
  return true;
}

async function saveConversation(id, data) {
  await cachePut("conv", id, { ...data, hubId: S.hubId, openedAt: Date.now() });
  // Keep the most recently opened conversations only.
  const all = await idbDo("conv", "readonly", (os) => os.getAllKeys()).catch(() => []);
  if (all.length <= CONV_KEEP) return;
  const metas = await Promise.all(all.map(async (k) => [k, (await cacheGet("conv", k))?.openedAt || 0]));
  metas.sort((a, b) => b[1] - a[1]);
  await idbDo("conv", "readwrite", (os) => { for (const [k] of metas.slice(CONV_KEEP)) os.delete(k); });
}

// ---------------------------------------------------------------- sync
function upsert(map, list) { map.clear(); for (const x of list || []) map.set(x.id, x); }
function upsertBy(map, list, key) { map.clear(); for (const x of list || []) map.set(x[key], x); }

async function loadSnapshot() {
  const snap = await api("GET", "/v1/api/snapshot");
  if (S.hubId && snap.hub_id !== S.hubId) await cacheClear(); // another or a reset hub
  upsert(S.nodes, snap.nodes); upsert(S.mgroups, snap.machine_groups); upsert(S.goals, snap.goal_groups);
  upsert(S.projects, snap.projects); upsert(S.sessions, snap.sessions); upsert(S.approvals, snap.approvals);
  upsert(S.profiles, snap.profiles);
  upsertBy(S.secrets, snap.secrets, "name");
  S.emergency = snap.emergency;
  S.cursor = snap.hub_seq;
  S.hubId = snap.hub_id;
  saveSoon();
}

// catchUp replays the change feed after the cached cursor. It throws
// "stale" when the cache cannot be resumed (another hub, or expired).
async function catchUp() {
  for (;;) {
    let page;
    try {
      page = await api("GET", `/v1/api/sync?after=${S.cursor}&limit=2000`);
    } catch (e) {
      if (/HTTP 410|cursor/.test(e.message)) throw new Error("stale");
      throw e;
    }
    if (page.hub_id && page.hub_id !== S.hubId) throw new Error("stale");
    applyChanges(page, true);
    if (!page.has_more) break;
  }
  render();
}

const ENTITY_MAP = { node: "nodes", machine_group: "mgroups", goal_group: "goals", project: "projects", session: "sessions", profile: "profiles", secret: "secrets" };

function applyChanges(resp, quiet = false) {
  let touchedSelected = false;
  for (const c of resp.changes) {
    S.cursor = Math.max(S.cursor, c.hub_seq);
    const key = ENTITY_MAP[c.entity];
    if (key) {
      if (c.op === "delete") S[key].delete(c.entity_id); else S[key].set(c.entity_id, c.data);
    } else if (c.entity === "approval") {
      if (c.data?.state === "pending") S.approvals.set(c.entity_id, c.data); else S.approvals.delete(c.entity_id);
    } else if (c.entity === "setting" && c.entity_id === "emergency_stop") {
      S.emergency = c.data;
    }
    if (S.selected && (c.entity_id === S.selected || c.data?.session_id === S.selected)) touchedSelected = true;
  }
  if (resp.changes.length) saveSoon();
  if (quiet) return;
  render();
  if (touchedSelected) refreshStreamSoon();
}

// The long-lived token never goes into a URL: we trade it for a single-use
// ticket first (POST /v1/api/ws-ticket, protocol.md §5.3).
// One generation per connect attempt: a stale attempt (superseded, or the
// user logged out) neither reconnects nor replaces the live socket.
let streamGen = 0, streamTimer = null;
function stopStream() {
  streamGen++;
  clearTimeout(streamTimer);
  if (S.ws) { const old = S.ws; S.ws = null; old.close(); }
}
async function connectStream() {
  stopStream();
  const gen = streamGen;
  const retry = () => {
    if (gen !== streamGen || !S.token) return;
    setConn("down");
    const delay = Math.min(30000, 1000 * 2 ** S.wsRetry++);
    streamTimer = setTimeout(connectStream, delay);
  };
  let ticket;
  try { ticket = (await api("POST", "/v1/api/ws-ticket")).ticket; } catch { return retry(); }
  if (gen !== streamGen) return;
  const proto = location.protocol === "https:" ? "wss" : "ws";
  const ws = new WebSocket(`${proto}://${location.host}/v1/api/stream?after=${S.cursor}&ticket=${encodeURIComponent(ticket)}`);
  S.ws = ws;
  ws.onopen = () => { S.wsRetry = 0; setConn("live"); };
  ws.onmessage = (ev) => applyChanges(JSON.parse(ev.data));
  ws.onclose = () => { if (S.ws === ws) retry(); };
}

function setConn(state) {
  const el = $("#conn");
  el.className = "conn " + state;
  el.textContent = state === "live" ? "已同步" : "重新连接中…";
  el.title = state === "live" ? `实时同步（游标 ${S.cursor}）` : "与 Hub 的连接已断开，正在自动重连";
}

// ---------------------------------------------------------------- filters
const RECENT_OBSERVED_MS = 24 * 3600 * 1000;

function matches(s) {
  const f = S.filter;
  if (f.status === "attention" && !["waiting", "error"].includes(attention(s.state))) return false;
  if (f.status === "running" && attention(s.state) !== "running") return false;
  if (f.status === "completed" && attention(s.state) !== "completed") return false;
  // Archived sessions only show under their own tab.
  if ((f.status === "archived") !== !!s.archived) return false;
  if (f.goal && s.goal_group_id !== f.goal) return false;
  if (f.mgrp && !(S.mgroups.get(f.mgrp)?.node_ids || []).includes(s.node_id)) return false;
  if (S.machine && s.node_id !== S.machine) return false;
  if (f.agent && s.agent_kind !== f.agent) return false;
  if (f.project && s.project_id !== f.project) return false;
  if (f.q) {
    const hay = `${s.title} ${s.summary || ""} ${nodeName(s.node_id)} ${projectName(s.project_id)} ${s.workdir || ""}`.toLowerCase();
    if (!hay.includes(f.q)) return false;
  }
  // Observed sessions: all of them under 来源 → 本机观测; otherwise only
  // those active in the last day, so a node with hundreds of local
  // transcripts does not flood the list.
  if (f.origin === "observed") return isObserved(s);
  if (f.origin === "managed") return !isObserved(s);
  // With one machine chosen, all of its sessions are shown.
  return !isObserved(s) || !!S.machine || Date.now() - new Date(s.updated_at) < RECENT_OBSERVED_MS || !!f.q;
}

const visible = () => [...S.sessions.values()].filter((s) => !(s.state === "stopped" && !s.unread) || s.id === S.selected);

function agentKinds() {
  const agents = new Set([...S.sessions.values()].map((s) => s.agent_kind));
  for (const n of S.nodes.values()) for (const a of n.agents || []) agents.add(a.kind);
  return [...agents].filter(Boolean).sort();
}

// Dropdowns are rebuilt only when their options change, so an open select
// is not yanked away by an unrelated update.
let filtersKey = "";
function renderFilters() {
  const f = S.filter;
  const selects = [
    ["origin", "全部来源", [["managed", "托管任务"], ["observed", "本机观测"]]],
    ["agent", "全部智能体", agentKinds().map((a) => [a, agentName(a)])],
    ["project", "全部项目", [...S.projects.values()].map((p) => [p.id, p.name])],
    ["goal", "全部目标组", [...S.goals.values()].map((g) => [g.id, g.name])],
    ["mgrp", "全部机器组", S.machine ? [] : [...S.mgroups.values()].map((g) => [g.id, g.name])],
  ].filter(([, , opts]) => opts.length);
  const key = JSON.stringify([f, selects, S.machine]);
  if (key === filtersKey) return;
  filtersKey = key;
  const any = selects.some(([k]) => f[k]);
  $("#filters").innerHTML = `
    <div class="segmented" role="tablist" aria-label="状态">${STATUS_TABS.map(([k, label]) =>
      `<button role="tab" aria-selected="${f.status === k}" class="${f.status === k ? "on" : ""}" data-status="${k}">${label}</button>`).join("")}</div>
    ${selects.map(([k, all, opts]) => `<select data-filter="${k}" class="${f[k] ? "on" : ""}" aria-label="${all}">
      <option value="">${all}</option>${opts.map(([v, l]) => `<option value="${esc(v)}" ${f[k] === v ? "selected" : ""}>${esc(l)}</option>`).join("")}</select>`).join("")}
    ${any ? `<button class="clear" data-action="clear-filter">清除</button>` : ""}`;
}

// ---------------------------------------------------------------- machines
// The sidebar is scoped to one machine or to all of them. The choice is
// remembered on this device; a machine that disappears resets it.
const liveMachines = () => [...S.nodes.values()].filter((n) => n.admin_state !== "revoked")
  .sort((a, b) => (a.presence === "online" ? 0 : 1) - (b.presence === "online" ? 0 : 1) || a.name.localeCompare(b.name));
const machineAgents = (n) => (n?.agents || []).map((a) => agentName(a.kind) + (a.logged_in === false ? "（未登录）" : "")).join("、");

// Agent login (V0.7.1). The daemon reports logged_in from the agent CLI's own
// status command; false means every task on that machine will fail to start.
const LOGIN_CMD = { claude_code: "claude auth login", codex: "codex login", opencode: "opencode auth login", gemini_cli: "gemini", pi: "pi" };
const LOGIN_THEN = { gemini_cli: "，按提示登录", pi: "，在其中输入 /login 登录" };
// Agents that take an API key rather than a login command.
const LOGIN_TEXT = { aider: "为运行控制端的账户设置模型的 API key 环境变量（如 ANTHROPIC_API_KEY 或 OPENAI_API_KEY）" };
const loginCmd = (kind) => LOGIN_CMD[kind] || "登录命令";
// loginHow says what to do, as plain text ("执行 claude auth login").
const loginHow = (kind) => LOGIN_TEXT[kind] || `执行 ${loginCmd(kind)}${LOGIN_THEN[kind] || ""}`;
const loggedOut = (n, kind) => (n?.agents || []).some((a) => a.kind === kind && a.logged_in === false);

// Agent capabilities (V0.8). caps is null for older daemons: nothing is
// hidden then, matching the hub, which only refuses what an agent declared.
const agentOn = (nodeId, kind) => (S.nodes.get(nodeId)?.agents || []).find((a) => a.kind === kind);
const lacks = (a, cap) => Array.isArray(a?.caps) && !a.caps.includes(cap);
// full_auto only: the agent cannot pause for approvals, so "gated" is refused.
const autoOnly = (a) => a?.max_autonomy === "full_auto";
// For several machines: only when every machine that has the agent says so.
const autoOnlyAll = (kind, nodeIds) => {
  const list = nodeIds.map((id) => agentOn(id, kind)).filter(Boolean);
  return list.length > 0 && list.every(autoOnly);
};
const AUTO_ONLY_HINT = (kind) => `${agentName(kind)} 不支持中途审批，只能全自动运行`;
const CAP_COLS = [["resume", "续接"], ["interrupt", "中断"], ["approvals", "审批"], ["plan", "计划"], ["usage", "用量"], ["observe", "本机观测"]];
const DRIVER_LABEL = { native: "原生", acp: "ACP", cli: "命令行", pi: "原生（pi RPC）" };
// Errors an agent prints when its login is missing or expired.
const AUTH_ERROR = /failed to authenticate|oauth (session|token)|not logged in|please run \/?login|invalid api key|authentication_error|401 unauthorized/i;

function setMachine(id) {
  S.machine = id || "";
  localStorage.setItem("fleet.machine", S.machine);
  closeMachinePicker();
  if (S.view === "new") openNewTask(); else render();
}

function renderMachineSwitch() {
  if (S.machine && !S.nodes.get(S.machine) && S.nodes.size) { S.machine = ""; localStorage.removeItem("fleet.machine"); }
  const n = S.nodes.get(S.machine);
  $("#machine-btn").innerHTML = n
    ? `<span class="sd ${n.presence === "online" ? "completed" : ""}"></span><span class="ms-name">${esc(n.name)}</span>${icon("chevron")}`
    : `${icon("node")}<span class="ms-name">全部机器</span>${icon("chevron")}`;
  $("#machine-btn").title = n ? `${n.name} · ${n.presence === "online" ? "在线" : "离线"}${machineAgents(n) ? " · " + machineAgents(n) : ""}` : "显示所有机器上的对话";
}

function openMachinePicker() {
  const pop = $("#machine-pop");
  pop.classList.remove("hidden");
  $("#machine-btn").setAttribute("aria-expanded", "true");
  pop.innerHTML = `<input id="machine-q" type="search" placeholder="搜索机器" autocomplete="off" spellcheck="false"><div id="machine-opts" role="listbox"></div>`;
  renderMachineOptions("");
  $("#machine-q").focus();
}
function closeMachinePicker() {
  $("#machine-pop")?.classList.add("hidden");
  $("#machine-btn")?.setAttribute("aria-expanded", "false");
}
function renderMachineOptions(q) {
  const opt = (id, dot, name, sub) => `<button class="mopt ${S.machine === id ? "on" : ""}" role="option" aria-selected="${S.machine === id}" data-pick="${esc(id)}">
      ${dot}<span class="mn">${esc(name)}</span>${S.machine === id ? icon("check") : "<span></span>"}${sub ? `<span class="msub">${esc(sub)}</span>` : ""}</button>`;
  const hay = (n) => `${n.name} ${n.hostname || ""} ${Object.entries(n.labels || {}).map(([k, v]) => `${k} ${v}`).join(" ")} ${groupNames(n).join(" ")} ${machineAgents(n)}`.toLowerCase();
  const list = liveMachines().filter((n) => !q || hay(n).includes(q));
  const running = (n) => [...S.sessions.values()].filter((s) => s.node_id === n.id && isActive(s)).length;
  // Grouped by what the operator is usually looking for: busy, idle, away.
  const sections = [["忙碌", "busy"], ["空闲", "idle"], ["离线", "offline"], ["已隔离", "cordoned"]].map(([label, st]) => [label,
    list.filter((n) => machineStatus(n) === st).map((n) => opt(n.id, `<span class="sd ${STATUS_DOT[st]}"></span>`, n.name,
      [running(n) ? `${running(n)} 个任务` : "", machineAgents(n), groupNames(n).join("、")].filter(Boolean).join(" · ")))]);
  $("#machine-opts").innerHTML = (q ? "" : opt("", icon("node"), "全部机器", `${list.length} 台`))
    + sections.filter(([, items]) => items.length).map(([label, items]) => `<div class="ptitle">${label}</div>${items.join("")}`).join("")
    || `<div class="list-empty">没有匹配的机器</div>`;
  $("#machine-opts .mopt")?.classList.add("kb");
}

// ---------------------------------------------------------------- fleet
// With dozens of machines the first questions are "where am I needed?" and
// "what is everything doing?" (V0.7). The overview answers the second with
// one card per machine; the attention view answers the first across the
// whole fleet, with the actions right there.

// A session needs the operator when it waits for an approval or input, or
// when it failed or was lost and nobody has looked at it yet.
const needsMe = (s) => !isObserved(s) && !s.archived && !superseded.has(s.id) && (attention(s.state) === "waiting" || (attention(s.state) === "error" && s.unread));
// A batch retried on a machine leaves the earlier attempt behind; only the
// latest attempt per (batch, machine) can need the operator.
let superseded = new Set();
function computeSuperseded() {
  const latest = new Map();
  superseded = new Set();
  for (const s of S.sessions.values()) {
    if (!s.dispatch_id) continue;
    const k = s.dispatch_id + "|" + s.node_id, prev = latest.get(k);
    if (!prev) { latest.set(k, s); continue; }
    const [older, newer] = new Date(s.created_at) > new Date(prev.created_at) ? [prev, s] : [s, prev];
    superseded.add(older.id);
    latest.set(k, newer);
  }
}
const isActive = (s) => !isObserved(s) && ["running", "waiting"].includes(attention(s.state));
// Live managed work cannot be archived (the hub refuses it too).
const canArchive = (s) => isObserved(s) || ["idle", "failed", "lost", "stopped"].includes(s.state);
const groupNames = (n) => [...S.mgroups.values()].filter((g) => (g.node_ids || []).includes(n.id)).map((g) => g.name);

function machineStatus(n) {
  if (n.admin_state === "cordoned") return "cordoned";
  if (n.presence !== "online") return "offline";
  return [...S.sessions.values()].some((s) => s.node_id === n.id && isActive(s)) ? "busy" : "idle";
}
const STATUS_LABEL = { busy: "忙碌", idle: "空闲", offline: "离线", cordoned: "已隔离" };
const STATUS_DOT = { busy: "running", idle: "completed", offline: "", cordoned: "waiting" };

function lastActivity(n) {
  let t = n.last_seen_at ? new Date(n.last_seen_at) : null;
  for (const s of S.sessions.values()) if (s.node_id === n.id && (!t || new Date(s.updated_at) > t)) t = new Date(s.updated_at);
  return t;
}

S.fleet = { status: "all", q: "" };

// fleetHealth lists what will bite later (V0.7): machines gone for a day,
// machines that cannot run anything, daemons older than the hub, agents at
// different versions across the fleet, names nobody can recognise.
const DEFAULT_HOSTNAME = /^(EC2AMAZ-|DESKTOP-|WIN-|LAPTOP-|ip-\d|localhost)/i;
function fleetHealth() {
  const items = [];
  const machines = liveMachines();
  for (const n of machines) {
    const last = n.last_seen_at ? new Date(n.last_seen_at) : null;
    if (n.presence !== "online" && (!last || Date.now() - last > 86400000)) items.push({ n, tone: "error", text: last ? `已离线 ${ago(last)}` : "纳管后从未上线" });
    if (n.presence === "online" && !(n.agents || []).length) items.push({ n, tone: "waiting", text: "没有检测到智能体：需要在这台机器上安装并登录 Claude Code 或 Codex" });
    for (const a of n.agents || []) if (a.logged_in === false)
      items.push({ n, tone: "error", login: a.kind, text: `${agentName(a.kind)} 未登录，派到这台机器的任务会失败：${canLogin(n, a.kind) ? "点「登录」在这里完成" : `在这台机器上用运行控制端的账户${loginHow(a.kind)}`}` });
    if (S.hubVersion && n.daemon_version && ![S.hubVersion, n.daemon_version].some((v) => v.startsWith("dev")) && n.daemon_version !== S.hubVersion)
      items.push({ n, tone: "waiting", text: `控制端版本 ${n.daemon_version}，服务端 ${S.hubVersion}：建议升级控制端` });
    if (n.admin_state === "cordoned") items.push({ n, tone: "", text: "已隔离，不接收新任务" });
    if (n.name === n.hostname && DEFAULT_HOSTNAME.test(n.name)) items.push({ n, tone: "", text: "名字是系统生成的主机名，起个好认的名字更容易管理", fix: "name" });
  }
  const byKind = {};
  for (const n of machines) for (const a of n.agents || []) ((byKind[a.kind] ??= {})[a.version || "?"] ??= []).push(n.name);
  for (const [kind, versions] of Object.entries(byKind)) {
    const list = Object.entries(versions);
    if (list.length > 1) items.push({ tone: "", text: `${agentName(kind)} 在各机器上有 ${list.length} 个版本：${list.sort((a, b) => b[1].length - a[1].length).map(([v, ns]) => `${v}（${ns.length} 台）`).join("、")}` });
  }
  return items;
}

function renderFleet() {
  if (!$("#fleet-page")) {
    $("#main").innerHTML = `<div class="page" id="fleet-page">
      <header class="page-head"><div class="ph-title"><h1>总览</h1><p class="sub" id="fleet-sub"></p></div>
        <div class="segmented" role="tablist" id="fleet-seg">${[["all", "全部"], ["busy", "忙碌"], ["idle", "空闲"], ["offline", "离线"]].map(([k, l]) =>
          `<button role="tab" data-fleet-status="${k}" class="${S.fleet.status === k ? "on" : ""}">${l}</button>`).join("")}</div>
        <label class="search page-search"><span class="search-icon">${icon("search")}</span><input id="fleet-q" type="search" placeholder="搜索机器、标签、机器组" value="${esc(S.fleet.q)}"></label>
      </header>
      <div class="stats" id="fleet-stats"></div>
      <div id="fleet-health"></div>
      <div id="fleet-grid"></div>
    </div>`;
  }
  const machines = liveMachines();
  const sessions = [...S.sessions.values()];
  const online = machines.filter((n) => n.presence === "online").length;
  const busy = machines.filter((n) => machineStatus(n) === "busy").length;
  const running = sessions.filter(isActive).length;
  const needs = sessions.filter(needsMe).length;
  const startOfDay = new Date(); startOfDay.setHours(0, 0, 0, 0);
  const doneToday = sessions.filter((s) => !isObserved(s) && attention(s.state) === "completed" && new Date(s.updated_at) >= startOfDay).length;
  $("#fleet-sub").textContent = `${machines.length} 台机器 · ${S.projects.size} 个项目 · ${S.goals.size} 个目标组`;
  $("#fleet-stats").innerHTML = [
    ["在线", `${online}<small>/${machines.length}</small>`, "", "all"],
    ["忙碌", busy, "busy", "busy"],
    ["运行中的任务", running, "running", ""],
    ["需要处理", needs, needs ? "waiting" : "", "attention"],
    ["今天完成", doneToday, "completed", ""],
  ].map(([label, value, tone, target]) => `<button class="stat ${tone}" ${target === "attention" ? `data-view="attention"` : target ? `data-fleet-status="${target}"` : "disabled"}>
      <span class="v">${value}</span><span class="l">${label}</span></button>`).join("");
  // One row per machine (its issues joined), then fleet-wide items.
  const health = [];
  const perNode = new Map();
  for (const h of fleetHealth()) {
    if (!h.n) { health.push(h); continue; }
    const row = perNode.get(h.n.id);
    if (!row) { const r = { ...h, texts: [h.text] }; perNode.set(h.n.id, r); health.push(r); continue; }
    row.texts.push(h.text);
    if (h.fix) row.fix = h.fix;
    if (h.login) row.login = h.login;
    if (h.tone === "error" || (h.tone === "waiting" && row.tone !== "error")) row.tone = h.tone;
  }
  const open = $("#fleet-health details")?.open ?? health.some((h) => h.tone === "error");
  $("#fleet-health").innerHTML = health.length ? `<details class="health" ${open ? "open" : ""}><summary>${icon("bell")}需要关注 <span class="muted">${health.length} 项</span></summary>
    <ul>${health.map((h) => `<li><span class="sd ${h.tone}"></span>${h.n ? `<button class="link small" data-machine-card="${h.n.id}">${esc(h.n.name)}</button>` : ""}<span>${esc((h.texts || [h.text]).join("；"))}</span>
      ${h.n ? `${h.login && canLogin(h.n, h.login) ? loginBtn(h.n, h.login) : ""}${h.fix === "name" ? `<button class="quiet" data-node-rename="${h.n.id}">改名</button>` : ""}<button class="quiet" data-node-labels="${h.n.id}">标签</button>` : ""}</li>`).join("")}</ul></details>` : "";
  const q = S.fleet.q.toLowerCase();
  const shown = machines.filter((n) => {
    const st = machineStatus(n);
    if (S.fleet.status !== "all" && !(S.fleet.status === st || (S.fleet.status === "offline" && st === "cordoned"))) return false;
    if (!q) return true;
    return `${n.name} ${n.hostname} ${n.os} ${Object.entries(n.labels || {}).map(([k, v]) => `${k}=${v} ${v}`).join(" ")} ${groupNames(n).join(" ")} ${machineAgents(n)}`.toLowerCase().includes(q);
  });
  const card = (n) => {
    const st = machineStatus(n);
    const active = sessions.filter((s) => s.node_id === n.id && isActive(s)).sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at));
    const waiting = active.filter((s) => attention(s.state) === "waiting").length;
    const r = n.resources;
    const meta = [`${n.os}/${n.arch}`, machineAgents(n) || "未检测到智能体", r?.cpus ? `负载 ${r.load1?.toFixed(1) ?? "?"}/${r.cpus}` : ""].filter(Boolean);
    const labels = Object.entries(n.labels || {}).map(([k, v]) => `<span class="tag">${esc(v ? `${k}:${v}` : k)}</span>`).join("");
    const last = lastActivity(n);
    return `<div class="mcard st-${st}" data-machine-card="${n.id}" tabindex="0" title="切换到这台机器">
      <div class="mc-head"><span class="sd ${STATUS_DOT[st]}"></span><b>${esc(n.name)}</b>
        <span class="mc-state">${STATUS_LABEL[st]}${active.length ? ` · ${active.length} 个任务` : ""}${waiting ? ` · <em>${waiting} 个等你</em>` : ""}</span></div>
      <div class="mc-meta">${esc(meta.join(" · "))}</div>
      ${labels || groupNames(n).length ? `<div class="mc-tags">${groupNames(n).map((g) => `<span class="tag grp">${esc(g)}</span>`).join("")}${labels}</div>` : ""}
      ${active.length ? `<ul class="mc-sessions">${active.slice(0, 3).map((s) => `<li data-session="${s.id}"><span class="sd ${attention(s.state)}"></span><span>${esc(s.title || "(无标题)")}</span></li>`).join("")}
        ${active.length > 3 ? `<li class="more">还有 ${active.length - 3} 个…</li>` : ""}</ul>` : ""}
      <div class="mc-foot"><span>${last ? `${esc(ago(last))}${ago(last) === "刚刚" ? "" : "前"}活动` : "从未活动"}</span>
        ${n.admin_state === "active" ? `<button class="quiet" data-new-on="${n.id}">${icon("plus")}新任务</button>` : ""}</div>
    </div>`;
  };
  // With machine groups, machines are shown per group (one may be in several).
  let html = "";
  if (S.mgroups.size) {
    const seen = new Set();
    for (const g of [...S.mgroups.values()].sort((a, b) => a.name.localeCompare(b.name))) {
      const members = shown.filter((n) => (g.node_ids || []).includes(n.id));
      members.forEach((n) => seen.add(n.id));
      if (members.length) html += `<section class="mgroup"><h3>${esc(g.name)}</h3><div class="mgrid">${members.map(card).join("")}</div></section>`;
    }
    const rest = shown.filter((n) => !seen.has(n.id));
    if (rest.length) html += `<section class="mgroup"><h3>未分组</h3><div class="mgrid">${rest.map(card).join("")}</div></section>`;
  } else {
    html = `<div class="mgrid">${shown.map(card).join("")}</div>`;
  }
  $("#fleet-grid").innerHTML = html || `<div class="list-empty">${machines.length ? "没有符合条件的机器" : "还没有纳管机器：右侧「纳管新机器」生成令牌"}</div>`;
  document.querySelectorAll("#fleet-seg button").forEach((b) => b.classList.toggle("on", b.dataset.fleetStatus === S.fleet.status));
}

// ---- attention: everything waiting for the operator, across machines
function renderAttention() {
  const scoped = (s) => !S.machine || s.node_id === S.machine;
  const approvals = [...S.approvals.values()].filter((a) => { const s = S.sessions.get(a.session_id); return s && scoped(s); })
    .sort((a, b) => new Date(a.created_at) - new Date(b.created_at));
  const withApproval = new Set(approvals.map((a) => a.session_id));
  const sessions = [...S.sessions.values()].filter((s) => scoped(s) && needsMe(s) && !withApproval.has(s.id))
    .sort((a, b) => new Date(a.updated_at) - new Date(b.updated_at));
  const where = (s) => [nodeName(s.node_id), agentName(s.agent_kind), s.project_id ? projectName(s.project_id) : ""].filter(Boolean).join(" · ");
  const head = (s, pill) => `<div class="att-head"><span class="pill ${attention(s.state)}">${pill}</span>
      <button class="link" data-session="${s.id}">${esc(s.title || "(无标题)")}</button><span class="att-when">${esc(ago(s.updated_at))}</span></div>
      <div class="att-where">${esc(where(s))}</div>`;
  const groups = [
    ["待审批", approvals.map((a) => { const s = S.sessions.get(a.session_id); return `<div class="att-item">
      ${head(s, "待审批")}
      <div class="att-body"><b class="mono">${esc(a.tool)}</b> 请求执行：${esc(a.summary)}${a.detail ? `<div class="mono att-detail">${esc(a.detail)}</div>` : ""}</div>
      <div class="att-actions"><button class="danger" data-action="deny" data-id="${a.id}">拒绝</button><button class="primary" data-action="approve" data-id="${a.id}">批准</button></div></div>`; })],
    ["等待输入", sessions.filter((s) => s.state === "awaiting_input").map((s) => `<div class="att-item">${head(s, "待输入")}
      ${s.summary ? `<div class="att-body">${esc(s.summary)}</div>` : ""}<div class="att-actions"><button class="primary" data-session="${s.id}">去回复</button></div></div>`)],
    ["失败与中断", sessions.filter((s) => attention(s.state) === "error").map((s) => `<div class="att-item">${head(s, STATE_LABEL[s.state])}
      ${s.summary ? `<div class="att-body">${esc(s.summary)}</div>` : ""}
      <div class="att-actions"><button class="quiet" data-ack="${s.id}" title="标记为已处理，从这里移除">知道了</button>
        ${s.state === "lost" ? `<button data-resume="${s.id}">${icon("play")}恢复</button>` : ""}
        <button data-session="${s.id}">查看</button></div></div>`)],
  ].filter(([, items]) => items.length);
  const m = S.nodes.get(S.machine);
  $("#main").innerHTML = `<div class="page"><header class="page-head"><div class="ph-title"><h1>需要处理</h1>
      <p class="sub">${m ? `仅 ${esc(m.name)} · ` : "全部机器 · "}待审批、等待输入、失败与中断的任务都在这里，可以直接处理</p></div></header>
    ${groups.map(([label, items]) => `<section class="att-group"><h3>${label}</h3>${items.join("")}</section>`).join("")
      || `<div class="empty-state"><h2>都处理完了</h2><p class="muted">没有等你的任务。</p></div>`}</div>`;
}

const hasAttention = () => S.approvals.size > 0 || [...S.sessions.values()].some(needsMe);

function setView(v) {
  S.view = v;
  S.selected = null;
  if (["fleet", "projects"].includes(v)) $("#main").innerHTML = "";
  render();
}

// ---------------------------------------------------------------- projects
// A repository is the other axis an operator thinks in (V0.7): where is it
// checked out, what is happening in it, and "do X in every checkout".
// Discovery registers one project per machine, so same-named projects are
// offered for merging.

S.projQ = "";
const projSessions = (pid) => [...S.sessions.values()].filter((s) => s.project_id === pid);
const sameName = (p) => [...S.projects.values()].filter((o) => o.id !== p.id && o.name.toLowerCase() === p.name.toLowerCase());

function renderProjects() {
  if (!$("#projects-page")) {
    $("#main").innerHTML = `<div class="page" id="projects-page">
      <header class="page-head"><div class="ph-title"><h1>项目</h1><p class="sub" id="projects-sub"></p></div>
        <label class="search page-search"><span class="search-icon">${icon("search")}</span><input id="proj-q" type="search" placeholder="搜索项目、远端、路径" value="${esc(S.projQ)}"></label>
        <button data-admin="projects">${icon("plus")}登记项目</button></header>
      <div id="dup-banner"></div><div id="projects-list" class="plist"></div></div>`;
  }
  const q = S.projQ.toLowerCase();
  const list = [...S.projects.values()].filter((p) => !q || `${p.name} ${p.vcs_remote || ""} ${(p.locations || []).map((l) => l.path).join(" ")}`.toLowerCase().includes(q))
    .map((p) => {
      const ss = projSessions(p.id);
      const last = ss.reduce((t, s) => (new Date(s.updated_at) > t ? new Date(s.updated_at) : t), new Date(0));
      return { p, ss, last };
    }).sort((a, b) => b.last - a.last);
  const dupNames = new Set([...S.projects.values()].filter((p) => sameName(p).length).map((p) => p.name.toLowerCase()));
  $("#projects-sub").textContent = `${S.projects.size} 个项目 · 按最近活动排序`;
  $("#dup-banner").innerHTML = dupNames.size ? `<div class="banner">${icon("folder")}<span>有 ${dupNames.size} 组同名项目，可能是同一个仓库在不同机器上被分别发现。打开其中一个即可合并。</span></div>` : "";
  $("#projects-list").innerHTML = list.map(({ p, ss, last }) => {
    const locs = p.locations || [];
    const online = locs.filter((l) => S.nodes.get(l.node_id)?.presence === "online").length;
    const active = ss.filter(isActive).length, needs = ss.filter(needsMe).length;
    return `<button class="prow" data-project="${p.id}">
      <span class="pr-name">${icon("folder")}<b>${esc(p.name)}</b>${dupNames.has(p.name.toLowerCase()) ? `<span class="tag warn-tag">同名</span>` : ""}</span>
      <span class="pr-meta">${locs.length} 台机器${locs.length ? `（${online} 在线）` : ""}${p.vcs_remote ? ` · ${esc(p.vcs_remote)}` : ""}</span>
      <span class="pr-state">${active ? `<span class="pill running">${active} 进行中</span>` : ""}${needs ? `<span class="pill waiting">${needs} 需要处理</span>` : ""}</span>
      <span class="pr-when">${last.getTime() ? esc(ago(last)) : "—"}</span></button>`;
  }).join("") || `<div class="list-empty">没有项目</div>`;
}

function openProject(id) {
  S.view = "project";
  S.projectId = id;
  S.selected = null;
  $("#main").innerHTML = "";
  render();
}

function renderProject() {
  const p = S.projects.get(S.projectId);
  if (!p) { S.view = "projects"; return renderProjects(); }
  const locs = p.locations || [];
  const ss = projSessions(p.id).sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at));
  const dups = sameName(p);
  const nodesHere = locs.map((l) => S.nodes.get(l.node_id)).filter(Boolean);
  // Build the page once; afterwards refresh the parts without inputs.
  if ($("#project-page")?.dataset.id !== p.id) {
    const agents = [...new Set(nodesHere.flatMap((n) => (n.agents || []).map((a) => a.kind)))];
    $("#main").innerHTML = `<div class="page" id="project-page" data-id="${esc(p.id)}">
      <header class="page-head"><div class="ph-title"><p class="crumb"><a href="#" data-view="projects">项目</a> ›</p>
        <h1 id="proj-title"></h1><p class="sub" id="proj-sub"></p></div>
        <button data-proj-rename>重命名</button></header>
      <div id="proj-dups"></div>
      <details class="psec instr-sec" ${p.instructions ? "open" : ""}><summary><h3>给智能体的说明</h3></summary>
        <p class="muted">派到这个项目的每个任务都会带上，排在配置档的说明之后。仓库里的 AGENTS.md / CLAUDE.md 仍由智能体自己读取。</p>
        <textarea id="proj-instr" rows="3" placeholder="例如：测试在 ./e2e，提交前运行 go test ./...">${esc(p.instructions || "")}</textarea>
        <div class="row"><button data-proj-instr>保存说明</button></div></details>
      <section class="psec"><h3>在全部检出位置派发</h3>
        <form id="fanout-form" class="composer fanout">
          <textarea name="instruction" rows="2" placeholder="例如：把依赖升级到最新补丁版本并跑测试（每台机器各开一个会话）"></textarea>
          <div class="qrow"><div class="qchips" id="fanout-nodes"></div>
            <select name="agent" class="agent-sel">${agents.map((a) => `<option value="${esc(a)}">${esc(agentName(a))}</option>`).join("") || `<option value="">无可用智能体</option>`}</select>
            <button class="primary send" type="submit" title="派发" aria-label="派发">${icon("send")}</button></div>
          <p class="error" id="fanout-msg"></p>
        </form></section>
      <section class="psec"><h3>检出位置</h3><div id="proj-locs"></div>
        <details class="addlocs"><summary>${icon("plus")}添加到更多机器</summary>
          <form id="addlocs-form">
            <label class="field">路径（每台机器上相同的路径）<input name="path" required spellcheck="false" placeholder="/home/me/src/${esc(p.name)}"></label>
            ${S.mgroups.size ? `<label class="field">按机器组选择<select name="grp"><option value="">—</option>${[...S.mgroups.values()].map((g) => `<option value="${g.id}">${esc(g.name)}</option>`).join("")}</select></label>` : ""}
            <div class="chips" id="addlocs-nodes"></div>
            <div class="row"><p class="error" id="addlocs-msg"></p><button class="primary">添加</button></div>
          </form></details></section>
      <section class="psec"><h3>最近的对话</h3><div id="proj-sessions" class="plist"></div></section>
    </div>`;
    mountProject(p);
  }
  $("#proj-title").innerHTML = `${esc(p.name)}`;
  $("#proj-sub").textContent = [p.vcs_remote, `${locs.length} 个检出位置`, `${ss.length} 个对话`].filter(Boolean).join(" · ");
  $("#proj-dups").innerHTML = dups.length ? `<div class="banner">${icon("folder")}<span>还有 ${dups.length} 个同名项目「${esc(p.name)}」（${dups.map((d) => (d.locations || []).map((l) => nodeName(l.node_id)).join("、") || "无检出").map(esc).join("；")}），可能是同一个仓库。</span>
      <button class="primary" data-merge="${esc(dups.map((d) => d.id).join(","))}">合并到这里</button></div>` : "";
  $("#proj-locs").innerHTML = locs.length ? `<table><tr><th>机器</th><th>路径</th><th>对话</th><th>最近活动</th></tr>${locs.map((l) => {
    const n = S.nodes.get(l.node_id);
    const here = ss.filter((s) => s.node_id === l.node_id);
    const last = here[0];
    return `<tr><td><span class="dot ${n?.presence === "online" ? "online" : ""}"></span>${esc(nodeName(l.node_id))}</td>
      <td class="mono">${esc(l.path)}${l.discovered ? ` <span class="tag">自动发现</span>` : ""}</td><td>${here.length || "—"}</td>
      <td>${last ? esc(ago(last.updated_at)) : "—"}</td></tr>`;
  }).join("")}</table>` : `<p class="muted">还没有检出位置。</p>`;
  $("#proj-sessions").innerHTML = ss.slice(0, 30).map((s) => `<button class="prow" data-session="${s.id}">
      <span class="pr-name"><span class="sd ${isObserved(s) && attention(s.state) !== "waiting" ? "observed" : attention(s.state)}"></span><b>${esc(s.title || "(无标题)")}</b></span>
      <span class="pr-meta">${esc(nodeName(s.node_id))} · ${esc(agentName(s.agent_kind))}</span><span class="pr-state">${statePill(s)}</span>
      <span class="pr-when">${esc(ago(s.updated_at))}</span></button>`).join("") || `<p class="muted">还没有对话。</p>`;
  // Fan-out targets: every active checkout, online ones preselected.
  const box = $("#fanout-nodes");
  const picked = new Set([...box.querySelectorAll("input:checked")].map((i) => i.value));
  const first = !box.dataset.ready;
  box.innerHTML = nodesHere.filter((n) => n.admin_state === "active").map((n) => `<label class="chip"><input type="checkbox" name="node" value="${n.id}"
      ${first ? (n.presence === "online" ? "checked" : "") : picked.has(n.id) ? "checked" : ""}><span class="sd ${n.presence === "online" ? "completed" : ""}"></span>${esc(n.name)}</label>`).join("")
    || `<span class="muted">没有可派发的检出位置</span>`;
  box.dataset.ready = "1";
  const addBox = $("#addlocs-nodes");
  const addPicked = new Set([...addBox.querySelectorAll("input:checked")].map((i) => i.value));
  addBox.innerHTML = liveMachines().filter((n) => n.admin_state === "active" && !locs.some((l) => l.node_id === n.id)).map((n) =>
    `<label class="chip"><input type="checkbox" name="node" value="${n.id}" ${addPicked.has(n.id) ? "checked" : ""}><span class="sd ${n.presence === "online" ? "completed" : ""}"></span>${esc(n.name)}</label>`).join("")
    || `<span class="muted">所有机器都已有检出位置</span>`;
}

function mountProject(p) {
  $("#fanout-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const f = new FormData(ev.target);
    const nodes = f.getAll("node"), msg = $("#fanout-msg");
    msg.textContent = "";
    if (!f.get("instruction").trim()) { msg.textContent = "写下要做的事"; return; }
    if (!nodes.length) { msg.textContent = "至少选择一台机器"; return; }
    if (S.emergency?.engaged) { msg.textContent = "急停已启用，解除后才能派发。"; return; }
    try {
      const r = await api("POST", "/v1/api/dispatches", { instruction: f.get("instruction").trim(),
        target: { agent_kind: f.get("agent"), project_id: p.id, node_ids: nodes } }, { "Idempotency-Key": uuid() });
      ev.target.reset();
      toast(`已派发到 ${r.sessions.length} 台机器` + (r.skipped?.length ? `，跳过 ${r.skipped.length} 台：${r.skipped.map((s) => s.reason).join("；")}` : ""));
      $("#fanout-nodes").dataset.ready = "";
      render();
    } catch (e) { msg.textContent = e.message; }
  });
  $("#fanout-form textarea").addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing && ev.keyCode !== 229) { ev.preventDefault(); ev.target.form.requestSubmit(); }
  });
  const grp = $("#addlocs-form select[name=grp]");
  grp?.addEventListener("change", () => {
    const members = new Set(S.mgroups.get(grp.value)?.node_ids || []);
    document.querySelectorAll("#addlocs-nodes input").forEach((i) => { i.checked = members.has(i.value); });
  });
  $("#addlocs-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const f = new FormData(ev.target), path = f.get("path").trim(), nodes = f.getAll("node");
    if (!nodes.length) { $("#addlocs-msg").textContent = "至少选择一台机器"; return; }
    try {
      await api("POST", `/v1/api/projects/${p.id}/locations`, { locations: nodes.map((n) => ({ node_id: n, path })) });
      toast(`已添加到 ${nodes.length} 台机器`);
      ev.target.reset();
      ev.target.closest("details").open = false;
    } catch (e) { $("#addlocs-msg").textContent = e.message; }
  });
}

async function mergeProjects(ids) {
  const p = S.projects.get(S.projectId);
  if (!confirm(`把 ${ids.length} 个同名项目合并到「${p.name}」？它们的检出位置和对话会移过来，原项目删除。`)) return;
  try {
    await api("POST", `/v1/api/projects/${p.id}/merge`, { project_ids: ids });
    toast("已合并");
  } catch (e) { toast("合并失败：" + e.message); }
}

async function renameProject() {
  const p = S.projects.get(S.projectId);
  const name = prompt("项目名称", p.name);
  if (name === null || !name.trim() || name.trim() === p.name) return;
  try { await api("PATCH", `/v1/api/projects/${p.id}`, { name: name.trim() }); } catch (e) { toast("重命名失败：" + e.message); }
}

// ---------------------------------------------------------------- goals
// A goal groups work across machines and repositories (V0.7). Its page
// answers "how far along is it, what is stuck, who is on it".

S.showArchived = false;
const goalSessions = (gid) => [...S.sessions.values()].filter((s) => s.goal_group_id === gid);
function goalStats(ss) {
  const done = ss.filter((s) => attention(s.state) === "completed").length;
  const running = ss.filter((s) => attention(s.state) === "running").length;
  const needs = ss.filter(needsMe).length;
  const failed = ss.filter((s) => attention(s.state) === "error").length;
  return { total: ss.length, done, running, needs, failed };
}
const progressBar = (st) => {
  const pct = (n) => (st.total ? (n / st.total) * 100 : 0);
  return `<div class="progress" title="完成 ${st.done} / ${st.total}"><span class="p-done" style="width:${pct(st.done)}%"></span><span class="p-run" style="width:${pct(st.running)}%"></span><span class="p-fail" style="width:${pct(st.failed)}%"></span></div>`;
};

function renderGoals() {
  const goals = [...S.goals.values()].filter((g) => S.showArchived || !g.archived);
  const rows = goals.map((g) => ({ g, ss: goalSessions(g.id) })).map(({ g, ss }) => ({ g, ss, st: goalStats(ss),
    last: ss.reduce((t, s) => (new Date(s.updated_at) > t ? new Date(s.updated_at) : t), new Date(0)) }))
    .sort((a, b) => b.last - a.last);
  const archivedCount = [...S.goals.values()].filter((g) => g.archived).length;
  $("#main").innerHTML = `<div class="page"><header class="page-head"><div class="ph-title"><h1>目标</h1>
      <p class="sub">${S.goals.size - archivedCount} 个进行中的目标${archivedCount ? ` · ${archivedCount} 个已归档` : ""}</p></div>
      ${archivedCount ? `<label class="toggle"><input type="checkbox" id="show-archived" ${S.showArchived ? "checked" : ""}>显示已归档</label>` : ""}
      <button class="primary" data-goal-new>${icon("plus")}新建目标</button></header>
    <div class="ggrid">${rows.map(({ g, ss, st, last }) => {
      const machines = new Set(ss.map((s) => s.node_id)).size, projects = new Set(ss.map((s) => s.project_id)).size;
      return `<button class="gcard ${g.archived ? "archived" : ""}" data-goal="${g.id}">
        <div class="gc-head"><b>${esc(g.name)}</b>${g.archived ? `<span class="tag">已归档</span>` : ""}<span class="gc-pct">${st.total ? Math.round((st.done / st.total) * 100) : 0}%</span></div>
        ${g.description ? `<div class="gc-desc">${esc(g.description)}</div>` : ""}
        ${progressBar(st)}
        <div class="gc-meta">完成 ${st.done}/${st.total}${st.running ? ` · ${st.running} 进行中` : ""}${st.needs ? ` · <em>${st.needs} 需要处理</em>` : ""}${st.failed ? ` · ${st.failed} 失败` : ""}</div>
        <div class="gc-foot">${machines} 台机器 · ${projects} 个项目<span>${last.getTime() ? esc(ago(last)) : "尚无任务"}</span></div></button>`;
    }).join("") || `<div class="list-empty">还没有目标。目标把多台机器、多个仓库上的任务归到一起，便于看进度。</div>`}</div></div>`;
}

function openGoal(id) {
  S.view = "goal";
  if (S.goalId !== id) S.goalInstrDraft = null;
  S.goalId = id;
  S.selected = null;
  render();
}

function renderGoal() {
  const g = S.goals.get(S.goalId);
  if (!g) { S.view = "goals"; return renderGoals(); }
  const ss = goalSessions(g.id).sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at));
  const st = goalStats(ss);
  const row = (s) => `<button class="prow" data-session="${s.id}">
      <span class="pr-name"><span class="sd ${attention(s.state)}"></span><b>${esc(s.title || "(无标题)")}</b></span>
      <span class="pr-meta">${esc(nodeName(s.node_id))} · ${esc(projectName(s.project_id))}</span><span class="pr-state">${statePill(s)}</span>
      <span class="pr-when">${esc(ago(s.updated_at))}</span></button>`;
  const sections = [
    ["需要处理", ss.filter(needsMe)],
    ["进行中", ss.filter((s) => attention(s.state) === "running")],
    ["失败与中断", ss.filter((s) => attention(s.state) === "error" && !needsMe(s))],
    ["已完成", ss.filter((s) => attention(s.state) === "completed")],
  ].filter(([, list]) => list.length);
  const byMachine = {};
  for (const s of ss) byMachine[s.node_id] = (byMachine[s.node_id] || 0) + 1;
  $("#main").innerHTML = `<div class="page"><header class="page-head"><div class="ph-title"><p class="crumb"><a href="#" data-view="goals">目标</a> ›</p>
      <h1>${esc(g.name)}${g.archived ? ` <span class="tag">已归档</span>` : ""}</h1><p class="sub">${esc(g.description || "")}</p></div>
      <button data-goal-edit>编辑</button><button data-goal-archive>${g.archived ? "取消归档" : "归档"}</button>
      ${g.archived ? "" : `<button class="primary" data-goal-task>${icon("plus")}在这个目标下新建任务</button>`}</header>
    <details class="psec instr-sec" ${g.instructions || S.goalInstrDraft != null ? "open" : ""}><summary><h3>给智能体的说明</h3></summary>
      <p class="muted">这个目标下的每个任务都会带上，排在项目说明之后。</p>
      <textarea id="goal-instr" rows="3" placeholder="例如：这一轮只修稳定性问题，不做重构">${esc(S.goalInstrDraft ?? g.instructions ?? "")}</textarea>
      <div class="row"><button data-goal-instr>保存说明</button></div></details>
    <div class="goal-summary">${progressBar(st)}<div class="gs-nums">
      <span><b>${st.total ? Math.round((st.done / st.total) * 100) : 0}%</b> 完成</span><span><b>${st.done}</b>/${st.total} 个任务</span>
      <span><b>${st.running}</b> 进行中</span><span class="${st.needs ? "warn" : ""}"><b>${st.needs}</b> 需要处理</span><span><b>${st.failed}</b> 失败</span>
      <span><b>${Object.keys(byMachine).length}</b> 台机器</span></div></div>
    ${sections.map(([label, list]) => `<section class="psec"><h3>${label}</h3><div class="plist">${list.map(row).join("")}</div></section>`).join("")
      || `<div class="empty-state"><h2>还没有任务</h2><p class="muted">在这个目标下新建任务，或在对话右侧把已有对话归入这个目标。</p></div>`}</div>`;
}

// saveInstructions stores the project's or goal's instructions (V0.8 §7.1).
async function saveInstructions(kind) {
  const isProject = kind === "project";
  const el = $(isProject ? "#proj-instr" : "#goal-instr");
  const id = isProject ? S.projectId : S.goalId;
  if (!el || !id) return;
  try {
    await api("PATCH", isProject ? `/v1/api/projects/${id}` : `/v1/api/goal-groups/${id}`, { instructions: el.value.trim() });
    if (!isProject) S.goalInstrDraft = null;
    toast("已保存，下一个回合起生效");
  } catch (e) { toast("保存失败：" + e.message); }
}

async function goalAction(kind) {
  const g = S.goals.get(S.goalId);
  try {
    if (kind === "new") {
      const name = prompt("目标名称（例如：Q1 稳定性、迁移到新 CI）");
      if (!name?.trim()) return;
      const desc = prompt("一句话说明（可留空）") || "";
      const created = await api("POST", "/v1/api/goal-groups", { name: name.trim(), description: desc.trim() }, { "Idempotency-Key": uuid() });
      S.goals.set(created.id, created);
      return openGoal(created.id);
    }
    if (kind === "edit") {
      const name = prompt("目标名称", g.name);
      if (name === null || !name.trim()) return;
      const desc = prompt("一句话说明", g.description || "");
      await api("PATCH", `/v1/api/goal-groups/${g.id}`, { name: name.trim(), description: (desc ?? g.description ?? "").trim() });
    }
    if (kind === "archive") await api("PATCH", `/v1/api/goal-groups/${g.id}`, { archived: !g.archived });
    if (kind === "task") return openQuick({ goal: g.id });
  } catch (e) { toast("操作失败：" + e.message); }
}

// ---------------------------------------------------------------- batches
// One dispatch to many machines is one batch (V0.7): compare what each
// machine did, and retry only where it failed.
function openBatch(id) {
  S.view = "batch";
  S.dispatchId = id;
  S.selected = null;
  render();
}

function renderBatch() {
  const all = [...S.sessions.values()].filter((s) => s.dispatch_id === S.dispatchId)
    .sort((a, b) => new Date(a.created_at) - new Date(b.created_at));
  if (!all.length) { S.view = "fleet"; return render(); }
  // Latest attempt per machine; earlier attempts are history.
  const latest = new Map(), attempts = {};
  for (const s of all) { latest.set(s.node_id, s); attempts[s.node_id] = (attempts[s.node_id] || 0) + 1; }
  const rows = [...latest.values()].sort((a, b) => nodeName(a.node_id).localeCompare(nodeName(b.node_id)));
  const st = goalStats(rows);
  const retryable = rows.filter((s) => s.state === "failed" || s.state === "lost").length;
  const live = rows.filter((s) => !["stopped", "stopping", "idle", "failed", "lost"].includes(s.state)).length;
  const first = all[0];
  $("#main").innerHTML = `<div class="page"><header class="page-head"><div class="ph-title"><p class="crumb">批次 ›</p>
      <h1>${esc(first.title || "(无标题)")}</h1>
      <p class="sub">${rows.length} 台机器 · ${esc(projectName(first.project_id))} · ${esc(agentName(first.agent_kind))}${first.goal_group_id ? ` · 目标 <a href="#" data-goal="${esc(first.goal_group_id)}">${esc(S.goals.get(first.goal_group_id)?.name || "")}</a>` : ""} · ${esc(new Date(first.created_at).toLocaleString())}</p></div>
      ${live ? `<button class="danger" data-action="stop-dispatch" data-id="${esc(S.dispatchId)}">${icon("stop")}停止整批</button>` : ""}
      ${retryable ? `<button class="primary" data-retry="${esc(S.dispatchId)}">${icon("play")}重试失败的（${retryable}）</button>` : ""}</header>
    <div class="goal-summary">${progressBar(st)}<div class="gs-nums"><span><b>${st.done}</b>/${st.total} 完成</span><span><b>${st.running}</b> 进行中</span>
      <span class="${st.needs ? "warn" : ""}"><b>${st.needs}</b> 需要处理</span><span><b>${st.failed}</b> 失败</span></div></div>
    <table class="batch"><tr><th>机器</th><th>状态</th><th>结果</th><th>尝试</th><th>更新</th></tr>
      ${rows.map((s) => `<tr data-session="${s.id}" class="clickable"><td><span class="dot ${S.nodes.get(s.node_id)?.presence === "online" ? "online" : ""}"></span>${esc(nodeName(s.node_id))}</td>
        <td>${statePill(s)}</td><td class="b-sum">${esc(s.summary || "—")}</td><td>${attempts[s.node_id] > 1 ? `第 ${attempts[s.node_id]} 次` : "1"}</td>
        <td class="nowrap">${esc(ago(s.updated_at))}</td></tr>`).join("")}</table></div>`;
}

async function retryBatch(id) {
  try {
    const r = await api("POST", `/v1/api/dispatches/${id}/retry`, {}, { "Idempotency-Key": uuid() });
    toast(`已在 ${r.sessions.length} 台机器上重试` + (r.skipped?.length ? `，跳过 ${r.skipped.length} 台` : ""));
  } catch (e) { toast("重试失败：" + e.message); }
}

// ---------------------------------------------------------------- list
function renderList() {
  const list = visible().filter(matches)
    .sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at));
  const startOfDay = new Date(); startOfDay.setHours(0, 0, 0, 0);
  const groups = [["需要处理", []], ["进行中", []], ["今天", []], ["更早", []]];
  for (const s of list) {
    const a = attention(s.state);
    if (needsMe(s)) groups[0][1].push(s);
    else if (a === "running" && !isObserved(s)) groups[1][1].push(s);
    else if (new Date(s.updated_at) >= startOfDay) groups[2][1].push(s);
    else groups[3][1].push(s);
  }
  const item = (s) => {
    const dot = isObserved(s) && attention(s.state) !== "waiting" ? "observed" : attention(s.state);
    const meta = [nodeName(s.node_id), agentName(s.agent_kind)];
    if (s.project_id) meta.push(projectName(s.project_id));
    return `<div class="item ${S.selected === s.id ? "sel" : ""} ${s.unread ? "unread" : ""}" role="listitem" data-session="${s.id}"
        title="${esc(STATE_LABEL[s.state] || s.state)}${isObserved(s) ? " · 本机观测（只读）" : ""}">
      <span class="sd ${dot}"></span>
      <span class="t">${esc(s.title || "(无标题)")}</span>
      <span class="when">${esc(ago(s.updated_at))}</span>
      <span class="m">${esc(meta.join(" · "))}</span>
    </div>`;
  };
  // Content matches from the hub, for sessions the title filter missed.
  const shownIds = new Set(list.map((s) => s.id));
  const WHERE = { title: "标题", input: "指令", reply: "回复", transcript: "对话" };
  const hits = S.filter.q.length >= 2 ? (S.searchHits || []).filter((h) => S.sessions.has(h.session_id) && !shownIds.has(h.session_id)
    && (!S.machine || S.sessions.get(h.session_id).node_id === S.machine)) : [];
  const hitHtml = hits.length ? `<div class="group">内容匹配</div>${hits.map((h) => {
    const s = S.sessions.get(h.session_id);
    return `<div class="item hit ${S.selected === s.id ? "sel" : ""}" role="listitem" data-session="${s.id}">
      <span class="sd ${attention(s.state)}"></span><span class="t">${esc(s.title || "(无标题)")}</span><span class="when">${esc(ago(s.updated_at))}</span>
      <span class="m"><b>${WHERE[h.where] || ""}</b> ${esc(h.snippet)}</span></div>`;
  }).join("")}` : "";
  const archivable = (items) => items.filter(canArchive).length;
  const html = groups.filter(([, items]) => items.length)
    .map(([label, items]) => `<div class="group">${label}${S.filter.status !== "archived" && ["今天", "更早"].includes(label) && archivable(items) > 1
      ? `<button class="quiet group-act" data-archive-group="${label}" title="把这一组中已结束的对话归档">全部归档</button>` : ""}</div>${items.map(item).join("")}`).join("");
  S.listGroups = Object.fromEntries(groups.map(([label, items]) => [label, items.map((x) => x.id)]));
  $("#list").innerHTML = hitHtml + html || `<div class="list-empty">${S.filter.status === "archived" ? "没有已归档的对话" : S.sessions.size ? "没有符合筛选条件的对话" : "还没有对话<br>点击上方「新任务」开始"}</div>`;
}

// ---------------------------------------------------------------- main
function render() {
  computeSuperseded();
  renderMachineSwitch();
  renderFilters();
  renderList();
  renderRail();
  renderEmergency();
  if (S.view === "session") { renderConvoHead(); renderDock(); }
  if (S.view === "empty") renderEmpty();
  if (S.view === "fleet") renderFleet();
  if (S.view === "attention") renderAttention();
  if (S.view === "projects") renderProjects();
  if (S.view === "project") renderProject();
  if (S.view === "goals") renderGoals();
  if (S.view === "goal") renderGoal();
  if (S.view === "batch") renderBatch();
  document.querySelectorAll("[data-view]").forEach((b) => b.classList.toggle("on", b.dataset.view === S.view || (S.view === "project" && b.dataset.view === "projects") || (S.view === "goal" && b.dataset.view === "goals")));
  $("#nav-attention")?.classList.toggle("has", hasAttention());
  if (S.view === "new" && $("#quick-form")) renderQuickChips();
  $("#btn-new").classList.toggle("on", S.view === "new");
  $("#app").classList.toggle("list-open", S.view === "empty");
}

// The empty view is the quick composer, so starting work needs no click.
// It is built once and then only its chips follow updates, so typing is
// never interrupted.
function renderEmpty() {
  if ($("#quick-form") && $("#main .empty")?.dataset.machine === S.machine) return renderQuickChips();
  if (!S.nodes.size) {
    $("#main").innerHTML = `<div class="empty"><h2>欢迎使用 agent-fleet</h2>
      <p>先纳管一台机器：在右侧「纳管新机器」生成令牌，在目标机器上执行给出的命令。</p>
      <div class="buttons"><button class="primary" data-admin="enroll">${icon("key")}纳管新机器</button></div></div>`;
    return;
  }
  const m = S.nodes.get(S.machine);
  $("#main").innerHTML = `<div class="empty" data-machine="${esc(S.machine)}"><div class="empty-inner">
    <h2>${m ? esc(m.name) : "今天要做什么？"}</h2>
    <p>${m ? `${m.presence === "online" ? "在线" : "离线，任务会排队"}${machineAgents(m) ? ` · ${esc(machineAgents(m))}` : ""}` : "直接写下任务，或从左侧打开一个对话。按 N 随时新建。"}</p>
    ${quickComposer(QUICK_PLACEHOLDER)}
  </div></div>`;
  mountQuick();
  if (matchMedia("(max-width: 760px)").matches) $("#quick-form textarea").blur();
}

let streamData = { turns: [], events: [], transcript: null };
let streamTimerId = null;
const refreshStreamSoon = () => { clearTimeout(streamTimerId); streamTimerId = setTimeout(loadStream, 250); };

async function openSession(id) {
  S.selected = id;
  S.view = "session";
  streamData = { turns: [], events: [], transcript: null };
  dockKey = "";
  $("#main").innerHTML = `<header class="convo-head" id="ch"></header>
    <div class="stream" id="stream"><div class="stream-inner"><p class="notice">加载中…</p></div></div>
    <div class="dock"><div class="dock-inner" id="dock"></div></div>`;
  render();
  const cached = await cacheGet("conv", id);
  if (S.selected !== id) return;
  if (cached && cached.hubId === S.hubId) {
    streamData = { turns: cached.turns || [], events: cached.events || [], transcript: cached.transcript || null };
    renderStream();
    renderRail();
  }
  await loadStream();
  const s = S.sessions.get(id);
  if (s?.unread) api("POST", `/v1/api/sessions/${id}/read`).catch(() => {});
}

function closeSession() {
  S.selected = null;
  S.view = "empty";
  render();
}

async function loadStream() {
  const id = S.selected;
  if (!id || S.view !== "session") return;
  try {
    if (isObserved(S.sessions.get(id) || {})) {
      // First load: the newest lines. Afterwards only what was appended.
      const prev = streamData.transcript;
      const after = prev?.length ? prev[prev.length - 1].offset : -1;
      const t = await api("GET", `/v1/api/sessions/${id}/transcript?limit=2000&after=${after}`);
      if (S.selected !== id) return;
      if (prev && !t.length) return;
      streamData = { turns: [], events: [], transcript: (prev || []).concat(t).slice(-2000) };
      saveConversation(id, streamData);
      return renderStream();
    }
    // Turns are few and change state, so they are always refetched; events
    // only ever append, so only those after the last cached one are fetched.
    const turnsP = api("GET", `/v1/api/sessions/${id}/turns`);
    let events = streamData.events || [];
    if (events.length) {
      try {
        for (;;) {
          const more = await api("GET", `/v1/api/sessions/${id}/messages?limit=1000&after_event=${encodeURIComponent(events[events.length - 1].event_id)}`);
          events = events.concat(more);
          if (more.length < 1000) break;
        }
      } catch (e) {
        if (!/after_event|HTTP 410/.test(e.message)) throw e;
        events = await api("GET", `/v1/api/sessions/${id}/messages?limit=1000`);
      }
    } else {
      events = await api("GET", `/v1/api/sessions/${id}/messages?limit=1000`);
    }
    const turns = await turnsP;
    if (S.selected !== id) return;
    streamData = { turns, events: events.slice(-1000), transcript: null };
    saveConversation(id, streamData);
    renderStream();
    renderRail();
  } catch (e) {
    const el = $("#stream .stream-inner");
    if (el) el.innerHTML = `<p class="error">${esc(e.message)}</p>`;
  }
}

function caps(s) {
  const st = s.state, managed = !isObserved(s), a = agentOn(s.node_id, s.agent_kind);
  return {
    managed,
    interrupt: managed && ["running", "awaiting_approval", "awaiting_input"].includes(st) && !lacks(a, "interrupt"),
    stop: managed && !["stopped", "stopping"].includes(st),
    resume: managed && st === "lost",
    send: managed && ["idle", "awaiting_input", "failed"].includes(st) && !lacks(a, "resume"),
    noResume: managed && lacks(a, "resume"),
  };
}

function statePill(s) {
  if (isObserved(s)) return `<span class="pill observed">本机观测 · 只读</span>`;
  return `<span class="pill ${attention(s.state)}">${esc(STATE_LABEL[s.state] || s.state)}</span>`;
}

function renderConvoHead() {
  const s = S.sessions.get(S.selected);
  const el = $("#ch");
  if (!s || !el) return;
  const c = caps(s);
  const sub = [nodeName(s.node_id), agentName(s.agent_kind), s.project_id ? projectName(s.project_id) : s.workdir].filter(Boolean);
  el.innerHTML = `
    <button class="icon-btn back-btn" data-action="close" title="返回对话列表" aria-label="返回">${icon("back")}</button>
    <div class="titles"><h1 title="${esc(s.title)}">${esc(s.title || "(无标题)")}</h1>
      <div class="sub">${statePill(s)}&nbsp; ${esc([nodeName(s.node_id), agentName(s.agent_kind)].join(" · "))}${s.project_id ? ` · <a href="#" data-project="${esc(s.project_id)}">${esc(projectName(s.project_id))}</a>` : s.workdir ? ` · ${esc(s.workdir)}` : ""}</div></div>
    <div class="actions">
      <button data-action="new-here" title="在同一台机器和目录新建任务">${icon("plus")}新建</button>
      ${s.project_id ? `<button data-action="handoff" title="换一台机器或换一个智能体，带着这个对话的摘要继续">${icon("batch")}交接</button>` : ""}
      ${s.archived ? `<button data-unarchive="${s.id}" title="放回对话列表">取消归档</button>`
        : canArchive(s) ? `<button data-archive="${s.id}" title="从列表中隐藏；有新动态时会自动回来">${icon("archive")}归档</button>` : ""}
    </div>
    ${c.managed ? `<div class="actions">
      ${c.interrupt ? `<button data-action="interrupt" title="中断当前回合，会话保留">${icon("pause")}中断</button>` : ""}
      ${c.resume ? `<button data-action="resume" title="在原会话上继续">${icon("play")}恢复</button>` : ""}
      ${c.stop ? `<button class="danger" data-action="stop" title="结束这个会话">${icon("stop")}停止</button>` : ""}
    </div>` : ""}`;
}

// ---------------------------------------------------------------- conversation
// Rendered like desktop agent apps (Codex): the person's messages are tinted
// bubbles on the right, the agent's replies are full-width Markdown under its
// name on the left, and a run of tool calls folds into one line that says
// what was done. Everything is escaped before any Markdown is applied.

const AGENT_MARK = { claude_code: "C", codex: "X", zcode: "Z", deepseek_harness: "D", pty: ">", fake: "F" };

// inline formats one line of Markdown: `code`, **bold**, *italic*, links.
function inline(text) {
  const codes = [];
  let t = esc(text).replace(/`([^`\n]+)`/g, (_, c) => { codes.push(c); return `\u0000${codes.length - 1}\u0000`; });
  t = t.replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>")
    .replace(/(^|[^*\w])\*([^*\n]+)\*(?!\w)/g, "$1<em>$2</em>")
    .replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label, url) => `<a href="${url}" target="_blank" rel="noopener noreferrer">${label}</a>`)
    .replace(/(^|[\s(])(https?:\/\/[^\s<)]+)/g, (_, pre, url) => `${pre}<a href="${url}" target="_blank" rel="noopener noreferrer">${url}</a>`);
  return t.replace(/\u0000(\d+)\u0000/g, (_, i) => `<code>${codes[i]}</code>`);
}

// markdown renders the block structure agents actually emit: fenced code,
// headings, lists, quotes, tables, rules and paragraphs.
function markdown(src) {
  const lines = String(src ?? "").replace(/\r\n?/g, "\n").split("\n");
  const out = [];
  const isBlockStart = (l) => /^\s*(```|#{1,6}\s|>|[-*+]\s|\d+[.)]\s|\|)/.test(l) || /^\s*(-{3,}|\*{3,}|_{3,})\s*$/.test(l);
  for (let i = 0; i < lines.length;) {
    const l = lines[i];
    const fence = l.match(/^\s*```\s*([\w+-]*)/);
    if (fence) {
      const buf = [];
      for (i++; i < lines.length && !/^\s*```/.test(lines[i]); i++) buf.push(lines[i]);
      i++;
      out.push(`<div class="code"><div class="code-head"><span>${esc(fence[1] || "")}</span><button class="quiet copy" data-action="copy" title="复制">复制</button></div><pre><code>${esc(buf.join("\n"))}</code></pre></div>`);
      continue;
    }
    const h = l.match(/^\s*(#{1,6})\s+(.*)$/);
    if (h) { const lv = Math.min(h[1].length + 2, 6); out.push(`<h${lv}>${inline(h[2])}</h${lv}>`); i++; continue; }
    if (/^\s*(-{3,}|\*{3,}|_{3,})\s*$/.test(l)) { out.push("<hr>"); i++; continue; }
    if (/^\s*\|.*\|\s*$/.test(l) && /^\s*\|?\s*:?-{2,}/.test(lines[i + 1] || "")) {
      const cells = (row) => row.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
      const head = cells(l);
      const rows = [];
      for (i += 2; i < lines.length && /^\s*\|.*\|\s*$/.test(lines[i]); i++) rows.push(cells(lines[i]));
      out.push(`<div class="table"><table><thead><tr>${head.map((c) => `<th>${inline(c)}</th>`).join("")}</tr></thead><tbody>${rows.map((r) =>
        `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`);
      continue;
    }
    if (/^\s*>/.test(l)) {
      const buf = [];
      for (; i < lines.length && /^\s*>/.test(lines[i]); i++) buf.push(lines[i].replace(/^\s*>\s?/, ""));
      out.push(`<blockquote>${markdown(buf.join("\n"))}</blockquote>`);
      continue;
    }
    const li = l.match(/^(\s*)([-*+]|\d+[.)])\s+(.*)$/);
    if (li) {
      const items = [];
      for (; i < lines.length; i++) {
        const m = lines[i].match(/^(\s*)([-*+]|\d+[.)])\s+(.*)$/);
        if (m) { items.push({ indent: m[1].length, ordered: /\d/.test(m[2]), text: m[3] }); continue; }
        if (/^\s{2,}\S/.test(lines[i]) && items.length) { items[items.length - 1].text += " " + lines[i].trim(); continue; }
        break;
      }
      // Nest by indentation: deeper items become a list inside the item above.
      const build = (from, indent) => {
        const tag = items[from].ordered ? "ol" : "ul";
        let html = `<${tag}>`, k = from;
        while (k < items.length && items[k].indent >= indent) {
          if (items[k].indent > indent) { const [sub, next] = build(k, items[k].indent); html = html.replace(/<\/li>$/, sub + "</li>"); k = next; continue; }
          html += `<li>${inline(items[k].text)}</li>`;
          k++;
        }
        return [html + `</${tag}>`, k];
      };
      for (let k = 0; k < items.length;) { const [html, next] = build(k, items[k].indent); out.push(html); k = next; }
      continue;
    }
    if (!l.trim()) { i++; continue; }
    const para = [];
    for (; i < lines.length && lines[i].trim() && !(para.length && isBlockStart(lines[i])); i++) para.push(lines[i]);
    out.push(`<p>${para.map(inline).join("<br>")}</p>`);
  }
  return out.join("");
}

// What a tool call did, in words, for the folded summary line.
const TOOL_KIND = [
  [/^(bash|shell|exec|run|powershell|command|local_shell)/i, "cmd"],
  [/^(edit|write|multiedit|notebookedit|apply_patch|patch|create|str_replace|delete|move)/i, "edit"],
  [/^(read|view|cat|open)/i, "read"],
  [/^(grep|glob|search|find|ls|list)/i, "search"],
  [/^(webfetch|websearch|fetch|browse|web)/i, "web"],
  [/^think$/i, "skip"], // ACP "think" steps are not actions
  [/^(task|agent)/i, "agent"],
  [/^(todowrite|todo|update_plan|plan)/i, "plan"],
];
const TOOL_WORDS = { cmd: ["运行了", "条命令"], edit: ["编辑了", "个文件"], read: ["查看了", "个文件"], search: ["搜索了", "次"], web: ["访问了", "个网页"], agent: ["启动了", "个子任务"], plan: ["更新了", "次计划"], other: ["调用了", "次工具"] };
const toolKind = (name) => (TOOL_KIND.find(([re]) => re.test(name || "")) || [null, "other"])[1];

function toolRun(tools) {
  const counts = {};
  // Results belong to the call before them; they are not calls of their own.
  for (const t of tools) if (t.tool !== "result" && toolKind(t.tool) !== "skip") counts[toolKind(t.tool)] = (counts[toolKind(t.tool)] || 0) + 1;
  const summary = Object.entries(counts).map(([k, n]) => `${TOOL_WORDS[k][0]} ${n} ${TOOL_WORDS[k][1]}`).join("，") || `${TOOL_WORDS.other[0]} ${tools.length} ${TOOL_WORDS.other[1]}`;
  const last = tools[tools.length - 1];
  return `<details class="toolrun"><summary><span class="tr-icon">${icon("tools")}</span><span class="tr-sum">${esc(summary)}</span>
      <span class="tr-last">${esc(last.text?.split("\n")[0] || last.tool || "")}</span></summary>
    <ol>${tools.map((t) => `<li><b>${esc(t.tool || "tool")}</b><code>${esc(t.text || "")}</code></li>`).join("")}</ol></details>`;
}

const LONG_USER = 900; // characters before a person's message folds
function userBlock(text, at) {
  const long = String(text).length > LONG_USER || String(text).split("\n").length > 14;
  return `<div class="ex-user">
      <div class="who-line">${at ? `<span class="t">${esc(new Date(at).toLocaleString())}</span>` : ""}<span>你</span></div>
      <div class="bubble ${long ? "folded" : ""}">${esc(text)}${long ? `<button class="quiet more" data-action="unfold">展开全文</button>` : ""}</div>
    </div>`;
}

function aiBlock(agent, parts, at) {
  if (!parts.length) return "";
  return `<div class="ex-ai">
      <div class="who-line"><span class="avatar a-${esc(agent)}">${esc(AGENT_MARK[agent] || "A")}</span><span class="name">${esc(agentName(agent))}</span>${at ? `<span class="t">${esc(new Date(at).toLocaleString())}</span>` : ""}</div>
      <div class="ai-body">${parts.join("")}</div>
    </div>`;
}

// exchange turns a flat message list into user + agent blocks, folding
// consecutive tool calls into runs.
function exchanges(items, agent) {
  const html = [];
  let parts = [], tools = [], firstAt = null;
  const flushTools = () => { if (tools.length) { parts.push(toolRun(tools)); tools = []; } };
  const flushAI = () => { flushTools(); html.push(aiBlock(agent, parts, firstAt)); parts = []; firstAt = null; };
  for (const m of items) {
    if (m.role === "user") { flushAI(); html.push(userBlock(m.text, m.at)); continue; }
    if (!firstAt) firstAt = m.at;
    if (m.role === "tool") { tools.push(m); continue; }
    flushTools();
    parts.push(`<div class="md">${markdown(m.text)}${m.truncated ? `<p class="muted">…（内容过长，已截断）</p>` : ""}</div>`);
  }
  flushAI();
  return html.join("");
}

function renderStream() {
  const box = $("#stream");
  if (!box) return;
  const s = S.sessions.get(S.selected) || {};
  const atBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 80 || !box.dataset.loaded;
  let html = "";
  if (streamData.transcript) {
    html = streamData.transcript.length ? exchanges(streamData.transcript, s.agent_kind)
      : `<p class="notice">还没有同步到对话内容，节点每 15 秒扫描一次。</p>`;
  } else {
    const { turns, events } = streamData;
    const byTurn = new Map();
    for (const e of events) {
      if (e.kind !== "session.message") continue;
      const t = e.body.turn_id || "";
      if (!byTurn.has(t)) byTurn.set(t, []);
      byTurn.get(t).push({ ...e.body, at: e.at });
    }
    const ended = ["failed", "stopped", "lost"].includes(s.state);
    html = turns.map((t, ti) => {
      const last = ti === turns.length - 1;
      const msgs = (byTurn.get(t.id) || []).filter((m) => m.role !== "user");
      const lastText = [...msgs].reverse().find((m) => m.role === "assistant")?.text?.trim();
      const items = [];
      if (t.input) items.push({ role: "user", text: t.input, at: t.created_at || t.started_at });
      items.push(...msgs);
      // The turn summary is usually the final reply: show it only when it adds something.
      if (t.ended_at && t.summary && t.summary.trim() !== lastText) items.push({ role: "assistant", text: t.summary, at: t.ended_at });
      const outcome = t.outcome === "success" ? "" : t.outcome === "interrupted" ? "已中断" : t.outcome ? "出错" : "";
      const running = !t.ended_at && ["running", "starting", "awaiting_approval", "awaiting_input"].includes(s.state);
      // A turn the node refused or that died never ends on its own: say why.
      const failedHere = last && ended && !t.ended_at;
      return `${turns.length > 1 ? `<div class="turn-sep">第 ${t.index} 回合${outcome ? ` · ${outcome}` : ""}</div>` : ""}
        ${exchanges(items, s.agent_kind)}
        ${running ? `<div class="working"><span class="sd running"></span>${s.state === "awaiting_approval" ? "等待审批" : s.state === "awaiting_input" ? "等待输入" : "正在执行…"}</div>` : ""}
        ${failedHere ? `<div class="failed-note" role="status"><b>${esc(STATE_LABEL[s.state] || s.state)}</b>${s.summary ? `<span>${esc(s.summary)}</span>` : ""}</div>`
          : !t.started_at ? `<div class="working"><span class="sd"></span>等待节点认领</div>` : ""}`;
    }).join("") || `<p class="notice">任务已派发，等待节点认领。</p>`;
    // The agent could not authenticate: say what to run, and where.
    const lastTurn = turns[turns.length - 1];
    if (s.state === "failed" && AUTH_ERROR.test(`${s.summary || ""}\n${lastTurn?.summary || ""}`)) {
      const node = S.nodes.get(s.node_id);
      html += `<div class="failed-note auth-note" role="status"><b>${esc(agentName(s.agent_kind))} 未登录或登录已过期</b>
        <span>在 ${esc(node?.name || "这台机器")} 上，用运行控制端的账户${LOGIN_TEXT[s.agent_kind] ? esc(LOGIN_TEXT[s.agent_kind])
          : `执行 <code>${esc(loginCmd(s.agent_kind))}</code>${esc(LOGIN_THEN[s.agent_kind] || "")}`}，完成后点右上角「新建」重新派发。</span></div>`;
    }
  }
  // Content only appends, so what the reader opened is kept by position.
  const sameSession = box.dataset.session === S.selected;
  const opened = sameSession ? [...box.querySelectorAll("details.toolrun")].map((d) => d.open) : [];
  const unfolded = sameSession ? [...box.querySelectorAll(".bubble")].map((b) => !b.classList.contains("folded")) : [];
  box.innerHTML = `<div class="stream-inner">${html}</div>`;
  box.querySelectorAll("details.toolrun").forEach((d, i) => { if (opened[i]) d.open = true; });
  box.querySelectorAll(".bubble").forEach((b, i) => { if (unfolded[i] && b.classList.contains("folded")) { b.classList.remove("folded"); b.querySelector(".more")?.remove(); } });
  box.dataset.session = S.selected;
  box.dataset.loaded = "1";
  if (atBottom) box.scrollTop = box.scrollHeight;
}

// The dock (approvals + composer) is rebuilt only when what it offers
// changes, so typing is never interrupted by an update.
let dockKey = "";
function renderDock() {
  const s = S.sessions.get(S.selected);
  const el = $("#dock");
  if (!s || !el) return;
  const c = caps(s);
  const pending = [...S.approvals.values()].filter((a) => a.session_id === s.id);
  const key = JSON.stringify([s.id, c, pending.map((a) => a.id), !!S.emergency?.engaged]);
  if (key === dockKey) return;
  dockKey = key;
  const draft = $("#followup")?.value || "";
  const approvals = pending.map((a) => `<div class="approval" role="alert">
      <div class="head"><b>${esc(a.tool)}</b><span>请求执行：${esc(a.summary)}</span></div>
      ${a.detail ? `<div class="mono">${esc(a.detail)}</div>` : ""}
      <div class="actions"><button class="danger" data-action="deny" data-id="${a.id}">拒绝</button><button class="primary" data-action="approve" data-id="${a.id}">批准</button></div>
    </div>`).join("");
  if (!c.managed) {
    el.innerHTML = approvals + `<div class="readonly-note">这是节点上已有的会话，agent-fleet 只读同步，不会改动它。</div>`;
    return;
  }
  const blocked = S.emergency?.engaged;
  const hint = blocked ? "急停已启用，暂停追加指令" : c.send ? "⌘/Ctrl + Enter 发送 · 节点离线时排队"
    : c.noResume ? `${agentName(s.agent_kind)} 不能接着这个对话继续；点「新建」在同一位置开始新任务` : "当前状态不能追加指令";
  el.innerHTML = approvals + `<div class="composer">
      <textarea id="followup" rows="2" placeholder="${c.send ? "继续这个任务…" : c.noResume ? "不支持继续对话" : esc(STATE_LABEL[s.state] || "")}" ${c.send && !blocked ? "" : "disabled"}></textarea>
      <div class="row"><span class="hint">${hint}</span>
        <button class="primary send" data-action="send" title="发送" aria-label="发送" ${c.send && !blocked ? "" : "disabled"}>${icon("send")}</button></div>
    </div>`;
  if (draft && $("#followup")) $("#followup").value = draft;
}

async function sessionAction(action) {
  const id = S.selected;
  try {
    if (action === "stop" && !confirm("停止这个会话？正在执行的回合会被中断。")) return;
    await api("POST", `/v1/api/sessions/${id}/${action}`);
    toast({ interrupt: "已发送中断", resume: "已请求恢复", stop: "已请求停止" }[action]);
  } catch (e) { toast("操作失败：" + e.message); }
}

async function sendFollowUp() {
  const box = $("#followup");
  const text = box?.value.trim();
  if (!text || box.disabled) return;
  try {
    await api("POST", `/v1/api/sessions/${S.selected}/messages`, { text }, { "Idempotency-Key": uuid() });
    box.value = "";
    toast("已发送，节点在线后立即执行");
    refreshStreamSoon();
  } catch (e) { toast("发送失败：" + e.message); }
}

async function decide(id, decision) {
  try {
    await api("POST", `/v1/api/approvals/${id}/decision`, { decision });
    S.approvals.delete(id);
    renderDock();
    if (S.view === "attention") renderAttention();
    toast(decision === "approve" ? "已批准" : "已拒绝");
  } catch (e) { toast("审批失败：" + e.message); }
}

// ---------------------------------------------------------------- rail
function renderRail() {
  const e = S.emergency || {};
  const features = [
    ["node", "nodes", "节点"], ["group", "mgroups", "机器组"], ["target", "goals", "目标组"],
    ["folder", "projects", "项目"], ["key", "enroll", "纳管新机器"],
  ];
  let html = `<section><h3>功能</h3><div class="features">
    <button class="feature" data-action="new">${icon("plus")}新任务</button>
    ${features.map(([ic, tab, label]) => `<button class="feature" data-admin="${tab}">${icon(ic)}${label}</button>`).join("")}
    <button class="feature danger ${e.engaged ? "engaged" : ""}" data-action="estop" title="停止全部进行中的托管会话并暂停派发">${icon("power")}${e.engaged ? "解除急停" : "急停"}</button>
  </div></section>`;
  const s = S.view === "session" ? S.sessions.get(S.selected) : null;
  if (s) {
    const g = s.git_summary;
    const goal = s.goal_group_id ? S.goals.get(s.goal_group_id)?.name : "";
    const node = S.nodes.get(s.node_id);
    const rows = [
      ["状态", STATE_LABEL[s.state] || s.state],
      ["节点", `${nodeName(s.node_id)} · ${node?.presence === "online" ? "在线" : "离线"}`],
      ["智能体", `${agentName(s.agent_kind)}${isObserved(s) ? "" : s.autonomy === "full_auto" ? " · 全自动" : " · 关键节点审批"}`],
      s.profile && ["配置档", s.profile],
      s.handoff_from && ["交接自", S.sessions.get(s.handoff_from)?.title || s.handoff_from],
      ...[...S.sessions.values()].filter((x) => x.handoff_from === s.id).map((x) => ["已交接到", `${x.title} · ${nodeName(x.node_id)} · ${agentName(x.agent_kind)}`]),
      ["项目", projectName(s.project_id)],
      ["目录", s.workdir, true],

      s.usage && ["用量", `${s.usage.input_tokens} 入 / ${s.usage.output_tokens} 出${s.usage.cost_usd ? ` · $${s.usage.cost_usd.toFixed(4)}` : ""}`],
      g && ["Git", [g.branch || "?", g.dirty_files?.length ? `${g.dirty_files.length} 个改动` : "", g.insertions || g.deletions ? `+${g.insertions}/−${g.deletions}` : "", g.ahead ? `领先 ${g.ahead}` : "", g.behind ? `落后 ${g.behind}` : ""].filter(Boolean).join(" · ")],
      s.native_session_id && ["会话 ID", s.native_session_id, true],
      ["更新", new Date(s.updated_at).toLocaleString()],
    ].filter(Boolean);
    html += `<section><h3>详情</h3><div class="card"><dl class="kv">${rows.map(([k, v, mono]) =>
      `<dt>${k}</dt><dd class="${mono ? "mono" : ""}">${esc(v)}</dd>`).join("")}
      <dt>目标</dt><dd><select id="goal-pick" class="inline-sel" aria-label="归入目标"><option value="">不归入目标</option>${[...S.goals.values()].filter((x) => !x.archived || x.id === s.goal_group_id).map((x) =>
        `<option value="${x.id}" ${x.id === s.goal_group_id ? "selected" : ""}>${esc(x.name)}</option>`).join("")}</select></dd></dl></div>
      ${isObserved(s) ? "" : `<div class="features"><button class="feature" data-rename>${icon("edit")}重命名</button></div>`}</section>`;
    const plan = [...(streamData.events || [])].reverse().find((ev) => ev.kind === "plan.update");
    if (plan) {
      html += `<section><h3>进度</h3><div class="card"><ul class="plan">${plan.body.items.map((i) =>
        `<li class="${esc(i.status)}">${esc(i.text)}</li>`).join("")}</ul></div></section>`;
    }
    const batch = s.dispatch_id ? [...S.sessions.values()].filter((x) => x.dispatch_id === s.dispatch_id).length : 0;
    if (batch > 1) {
      html += `<section><h3>同批任务</h3><div class="features"><button class="feature" data-batch="${esc(s.dispatch_id)}">${icon("batch")}查看整批（${new Set([...S.sessions.values()].filter((x) => x.dispatch_id === s.dispatch_id).map((x) => x.node_id)).size} 台机器）</button></div></section>`;
    }
  } else if (S.nodes.get(S.machine)) {
    const n = S.nodes.get(S.machine);
    const rows = [
      ["状态", `${n.presence === "online" ? "在线" : "离线"} · ${{ active: "正常", cordoned: "已隔离" }[n.admin_state] || n.admin_state}`],
      ["系统", `${n.os}/${n.arch}`],
      n.hostname && n.hostname !== n.name && ["主机名", n.hostname, true],
      ["智能体", (n.agents || []).map((a) => `${agentName(a.kind)} ${a.version || ""}`.trim() + (a.logged_in === false ? "（未登录）" : "")).join("、") || "未检测到"],
      ["Daemon", n.daemon_version, true],
      n.last_seen_at && ["最近在线", new Date(n.last_seen_at).toLocaleString()],
    ].filter(Boolean);
    html += `<section><h3>这台机器</h3><div class="card"><dl class="kv">${rows.map(([k, v, mono]) =>
      `<dt>${k}</dt><dd class="${mono ? "mono" : ""}">${esc(v)}</dd>`).join("")}
      <dt>标签</dt><dd>${Object.entries(n.labels || {}).map(([k, v]) => `<span class="tag">${esc(v ? `${k}:${v}` : k)}</span>`).join(" ") || "—"}</dd></dl></div>
      <div class="features"><button class="feature" data-node-rename="${n.id}">${icon("edit")}改名</button><button class="feature" data-node-labels="${n.id}">${icon("edit")}编辑标签</button>
        ${(n.agents || []).filter((a) => a.logged_in === false && canLogin(n, a.kind)).map((a) =>
          `<button class="feature" data-login-node="${n.id}" data-login-agent="${esc(a.kind)}">${icon("play")}登录 ${esc(agentName(a.kind))}</button>`).join("")}
        ${nodeCan(n, "term.attach") ? `<button class="feature" data-term-node="${n.id}" ${n.presence === "online" ? "" : "disabled title=\"机器离线\""}>${icon("keyboard")}终端</button>` : ""}
        ${nodeCan(n, "term.attach") || nodeCan(n, "term.login") ? `<button class="feature" data-term-history="${n.id}">${icon("archive")}终端记录</button>` : ""}
        ${nodeCan(n, "rpc.fs_edit") ? `<button class="feature" data-file-node="${n.id}" ${n.presence === "online" ? "" : "disabled"}>${icon("edit")}文件</button>` : ""}</div></section>`;
  } else {
    const online = [...S.nodes.values()].filter((n) => n.presence === "online" && n.admin_state !== "revoked");
    html += `<section><h3>在线机器</h3>${online.length
      ? `<div class="machines">${online.map((n) => `<button class="machine feature" data-pick="${n.id}" title="切换到这台机器">
          <span class="sd"></span><span>${esc(n.name)}</span><span class="a">${esc(machineAgents(n) || "未检测到智能体")}</span></button>`).join("")}</div>`
      : `<p class="rail-note">暂无在线机器</p>`}</section>`;
  }
  $("#rail").innerHTML = html;
}

// ---------------------------------------------------------------- new task
function openNewTask(multi = false) {
  if (!multi) return openQuick();
  S.view = "new";
  S.selected = null;
  const agents = new Set(["claude_code", "codex", ...agentKinds()]);
  const chips = (items, name) => items.length ? `<div class="chips">${items.map(([id, label, dot]) =>
    `<label class="chip"><input type="checkbox" name="${name}" value="${esc(id)}" ${S.filter[name] === id ? "checked" : ""}>${dot ? `<span class="sd ${dot}"></span>` : ""}${esc(label)}</label>`).join("")}</div>` : `<span class="muted">暂无</span>`;
  const liveNodes = [...S.nodes.values()].filter((n) => n.admin_state === "active");
  $("#main").innerHTML = `<div class="newtask"><form class="newtask-inner" id="dispatch-form">
    <h2>新任务</h2>
    <p class="lede">写下要做的事，选择项目与机器。离线的机器上线后会自动认领。</p>
    <div class="composer"><textarea name="instruction" required placeholder="例如：修复 CI 中失败的单元测试，并总结改动"></textarea></div>
    <div class="opts">
      <label class="field">项目<select name="project" required>${[...S.projects.values()].map((p) =>
        `<option value="${p.id}" ${S.filter.project === p.id ? "selected" : ""}>${esc(p.name)}（${p.locations.length} 个检出位置）</option>`).join("")}</select></label>
      <label class="field">智能体<select name="agent">${[...agents].map((a) =>
        `<option value="${a}" ${S.filter.agent === a ? "selected" : ""}>${esc(agentName(a))}</option>`).join("")}</select></label>
      <label class="field">自治档位<select name="autonomy"><option value="">继承（会话 › 目标组 › 项目 › 默认）</option>
        <option value="full_auto">全自动直跑</option><option value="gated">关键节点暂停审批</option></select>
        <span class="muted" id="dispatch-autonomy-note"></span></label>
      <label class="field">目标组<select name="goal"><option value="">不归入目标组</option>${[...S.goals.values()].map((g) =>
        `<option value="${g.id}" ${S.filter.goal === g.id ? "selected" : ""}>${esc(g.name)}</option>`).join("")}</select></label>
    </div>
    <label class="field">机器${chips(liveNodes.map((n) => [n.id, n.name, n.presence === "online" ? "completed" : ""]), "node")}</label>
    ${S.mgroups.size ? `<label class="field">机器组（与机器同时选时取交集）${chips([...S.mgroups.values()].map((g) => [g.id, g.name]), "mgrp")}</label>` : ""}
    <label class="field" style="max-width:280px">离线排队有效期（小时，留空一直等待）<input name="ttl" type="number" min="1" step="1"></label>
    <div id="dispatch-preview"></div>
    <div class="form-foot"><p id="dispatch-msg" class="error"></p>
      <button type="button" class="quiet" data-action="close">取消</button>
      <button class="primary" id="dispatch-submit">预览目标</button></div>
  </form></div>`;
  render();
  if (!S.projects.size) $("#dispatch-msg").textContent = "请先在右侧「项目」中登记项目及其在机器上的路径。";
  $("#dispatch-form textarea").focus();
  // Two steps (protocol.md §5.1): preview what the selector resolves to,
  // then confirm. Any edit sends the form back to the preview step.
  let previewed = null;
  const form = $("#dispatch-form");
  const lockForm = () => {
    const f = new FormData(form);
    const picked = [...f.getAll("node"), ...f.getAll("mgrp").flatMap((g) => S.mgroups.get(g)?.node_ids || [])];
    const ids = picked.length ? picked : liveNodes.map((n) => n.id);
    const locked = lockAutonomy(form.querySelector("select[name=autonomy]"), f.get("agent"), ids, "");
    $("#dispatch-autonomy-note").textContent = locked ? AUTO_ONLY_HINT(f.get("agent")) : "";
  };
  lockForm();
  form.addEventListener("change", lockForm);
  form.addEventListener("input", () => {
    previewed = null;
    $("#dispatch-preview").innerHTML = "";
    $("#dispatch-submit").textContent = "预览目标";
    $("#dispatch-submit").disabled = false;
  });
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (S.emergency?.engaged) { $("#dispatch-msg").textContent = "急停已启用，解除后才能派发。"; return; }
    const f = new FormData(form);
    const body = {
      instruction: f.get("instruction"), autonomy: f.get("autonomy") || undefined, goal_group_id: f.get("goal") || undefined,
      ttl_sec: f.get("ttl") ? Number(f.get("ttl")) * 3600 : undefined,
      target: { agent_kind: f.get("agent"), project_id: f.get("project"), machine_group_ids: f.getAll("mgrp"), node_ids: f.getAll("node") },
    };
    $("#dispatch-msg").textContent = "";
    $("#dispatch-submit").disabled = true;
    try {
      if (!previewed) {
        previewed = await api("POST", "/v1/api/dispatches/preview", body);
        renderPreview(previewed);
        $("#dispatch-submit").textContent = previewed.targets.length ? `派发到 ${previewed.targets.length} 台机器` : "没有可派发的机器";
        $("#dispatch-submit").disabled = !previewed.targets.length;
        return;
      }
      const r = await api("POST", "/v1/api/dispatches", body, { "Idempotency-Key": uuid() });
      toast(`已派发 ${r.sessions.length} 个会话` + (r.skipped?.length ? `，跳过 ${r.skipped.length} 台机器` : ""));
      if (r.sessions[0]) openSession(r.sessions[0].id); else closeSession();
    } catch (e) {
      $("#dispatch-msg").textContent = e.message;
      $("#dispatch-submit").disabled = false;
    }
  });
}

// ---------------------------------------------------------------- quick task
// A new task is one sentence in a composer (V0.6, after Codex): machine,
// working directory and agent are chips under the text that default to the
// last choice, so most tasks are "type, Enter". Rare options live behind
// 更多; batch dispatch to many machines stays one click away. In the text,
// @machine and #project pick those chips directly.
const normPath = (p) => String(p || "").replace(/\\/g, "/").replace(/\/+$/, "").toLowerCase();
const baseName = (p) => String(p || "").replace(/[\\/]+$/, "").split(/[\\/]/).pop() || "project";

const Q = { node: "", dir: "", agent: "", autonomy: "", goal: "", ttl: "", autoNode: true };
try { Object.assign(Q, JSON.parse(localStorage.getItem("fleet.quick") || "{}")); } catch { /* ignore */ }
const saveQuick = () => localStorage.setItem("fleet.quick", JSON.stringify({ node: Q.node, dir: Q.dir, agent: Q.agent, autonomy: Q.autonomy, autoNode: false }));

const activeMachines = () => liveMachines().filter((n) => n.admin_state === "active");
// Directories offered on a machine: projects checked out there, then
// directories earlier sessions on it used.
function dirsOn(nodeId) {
  const projects = [];
  for (const p of S.projects.values()) for (const l of p.locations || []) if (l.node_id === nodeId) projects.push({ value: "p:" + p.id, label: p.name, path: l.path });
  const known = new Set(projects.map((d) => normPath(d.path)));
  const used = new Map();
  for (const s of [...S.sessions.values()].sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at))) {
    if (s.node_id !== nodeId || !s.workdir || known.has(normPath(s.workdir)) || used.has(normPath(s.workdir))) continue;
    used.set(normPath(s.workdir), { value: "d:" + s.workdir, label: baseName(s.workdir), path: s.workdir });
  }
  return { projects, used: [...used.values()].slice(0, 12) };
}

// settleQuick makes the remembered choice valid for what exists now.
function settleQuick() {
  const machines = activeMachines();
  if (S.machine && machines.some((n) => n.id === S.machine)) { Q.node = S.machine; Q.autoNode = false; }
  // Until someone picks a machine, follow the first online one (machines
  // connect a moment after the page loads).
  if (Q.autoNode || !machines.some((n) => n.id === Q.node)) {
    const pick = (machines.find((n) => n.presence === "online") || machines[0])?.id || "";
    if (pick !== Q.node) { Q.node = pick; Q.dir = ""; }
    Q.autoNode = true;
  }
  const node = S.nodes.get(Q.node);
  const { projects, used } = dirsOn(Q.node);
  const all = [...projects, ...used];
  if (Q.dir.startsWith("p:") && !projects.some((d) => d.value === Q.dir)) Q.dir = "";
  if (Q.dir.startsWith("d:") && !Q.dir.slice(2).trim()) Q.dir = "";
  if (!Q.dir && all.length) Q.dir = all[0].value;
  const agents = (node?.agents || []).map((a) => a.kind);
  if (!agents.includes(Q.agent)) Q.agent = agents[0] || "";
}

const dirLabel = () => {
  if (Q.dir.startsWith("p:")) return S.projects.get(Q.dir.slice(2))?.name || "项目";
  if (Q.dir.startsWith("d:")) return baseName(Q.dir.slice(2));
  return "选择目录";
};

function renderQuickChips() {
  const row = $("#quick-chips");
  if (!row) return;
  settleQuick();
  const n = S.nodes.get(Q.node);
  row.innerHTML = n ? `
    <button type="button" class="qchip" data-chip="node" title="机器"><span class="sd ${n.presence === "online" ? "completed" : ""}"></span>${esc(n.name)}${icon("chevron")}</button>
    <button type="button" class="qchip ${Q.dir ? "" : "warn"}" data-chip="dir" title="${esc(Q.dir.slice(2) && Q.dir.startsWith("d:") ? Q.dir.slice(2) : "工作目录")}">${icon("folder")}${esc(dirLabel())}${icon("chevron")}</button>
    <button type="button" class="qchip ${Q.agent ? "" : "warn"}" data-chip="agent" title="智能体">${esc(Q.agent ? agentName(Q.agent) : "无可用智能体")}${icon("chevron")}</button>
    <button type="button" class="qchip quiet-chip" data-chip="more" aria-expanded="${!$("#quick-more")?.hidden}">更多</button>`
    : `<span class="muted">还没有可用的机器：先在右侧「纳管新机器」接入一台</span>`;
  const send = $("#quick-send");
  if (send) send.disabled = !n || !Q.agent || !Q.dir;
  const locked = lockAutonomy($("#quick-form select[name=autonomy]"), Q.agent, n ? [n.id] : [], Q.autonomy);
  const hint = $("#quick-hint");
  if (hint && n) hint.textContent = loggedOut(n, Q.agent)
    ? `这台机器上的 ${agentName(Q.agent)} 未登录，任务会失败：先在这台机器上${loginHow(Q.agent)}`
    : n.presence !== "online" ? "这台机器离线，任务会排队，上线后开始"
    : locked ? AUTO_ONLY_HINT(Q.agent) + "，本次按全自动派发" : "";
}

// An agent that cannot pause for approvals runs full_auto only (V0.8): the
// select is pinned to it instead of letting the hub refuse the dispatch.
// restore is the operator's own choice, put back when the lock goes away.
function lockAutonomy(sel, kind, nodeIds, restore) {
  if (!sel) return false;
  const lock = !!kind && autoOnlyAll(kind, nodeIds);
  for (const o of sel.options) o.disabled = lock && o.value !== "full_auto";
  if (lock) sel.value = "full_auto";
  else if (sel.dataset.locked && restore !== undefined) sel.value = restore;
  if (lock) sel.dataset.locked = "1"; else delete sel.dataset.locked;
  sel.title = lock ? AUTO_ONLY_HINT(kind) : "";
  return lock;
}

function quickComposer(placeholder) {
  return `<form class="composer quick" id="quick-form" autocomplete="off">
    <textarea name="instruction" rows="3" placeholder="${esc(placeholder)}"></textarea>
    <div class="qrow"><div class="qchips" id="quick-chips"></div>
      <button class="primary send" id="quick-send" type="submit" title="发送（Enter）" aria-label="发送">${icon("send")}</button></div>
    <div class="qmore" id="quick-more" hidden>
      <label class="field">自治档位<select name="autonomy"><option value="">继承（会话 › 目标组 › 项目 › 默认）</option>
        <option value="full_auto" ${Q.autonomy === "full_auto" ? "selected" : ""}>全自动直跑</option><option value="gated" ${Q.autonomy === "gated" ? "selected" : ""}>关键节点暂停审批</option></select></label>
      <label class="field">目标组<select name="goal"><option value="">不归入目标组</option>${[...S.goals.values()].map((g) =>
        `<option value="${g.id}" ${Q.goal === g.id ? "selected" : ""}>${esc(g.name)}</option>`).join("")}</select></label>
      <label class="field">离线排队有效期（小时，留空一直等待）<input name="ttl" type="number" min="1" step="1"></label>
      <div class="field"><span>&nbsp;</span><a href="#" data-action="multi-task">改为多台机器批量派发</a></div>
    </div>
    <div class="popover hidden" id="chip-pop"></div>
    <div class="popover hidden" id="mention-pop"></div>
    <p class="error" id="quick-msg"></p><p class="qhint" id="quick-hint"></p>
  </form>`;
}

const QUICK_PLACEHOLDER = "要做什么？Enter 发送，Shift+Enter 换行；输入 @机器 或 #项目 直接指定";

// openQuick shows the composer in the main area; prefill pins machine,
// directory and agent (e.g. from the conversation being read).
function openQuick(prefill) {
  if (prefill) Object.assign(Q, prefill);
  S.view = "new";
  S.selected = null;
  const from = prefill?.from;
  $("#main").innerHTML = `<div class="newtask"><div class="newtask-inner">
    <h2>新任务</h2>
    <p class="lede">${from ? `与「${esc(from)}」在同一台机器和目录。` : prefill?.goal ? `归入目标「${esc(S.goals.get(prefill.goal)?.name || "")}」。` : "写一句话就能开始；机器、目录和智能体沿用上次的选择。"}</p>
    ${quickComposer(QUICK_PLACEHOLDER)}
  </div></div>`;
  mountQuick();
  if (prefill?.goal) $("#quick-more").hidden = false;
  render();
}

function mountQuick() {
  const form = $("#quick-form");
  renderQuickChips();
  const ta = form.elements.instruction;
  ta.focus();
  form.addEventListener("submit", (ev) => { ev.preventDefault(); submitQuick(); });
  ta.addEventListener("keydown", (ev) => {
    const pop = $("#mention-pop");
    if (!pop.classList.contains("hidden")) {
      const opts = [...pop.querySelectorAll(".mopt")];
      let i = opts.findIndex((o) => o.classList.contains("on"));
      if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
        ev.preventDefault();
        opts[i]?.classList.remove("on");
        i = (i + (ev.key === "ArrowDown" ? 1 : opts.length - 1)) % opts.length;
        opts[i]?.classList.add("on");
        return;
      }
      if ((ev.key === "Enter" || ev.key === "Tab") && !ev.isComposing && opts[i]) { ev.preventDefault(); opts[i].click(); return; }
      if (ev.key === "Escape") { ev.preventDefault(); pop.classList.add("hidden"); return; }
    }
    // Enter sends; Shift+Enter is a new line; never while an IME is composing.
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing && ev.keyCode !== 229) { ev.preventDefault(); submitQuick(); }
  });
  ta.addEventListener("input", () => { mentionSuggest(ta); });
}

// ---- @machine / #project
function mentionToken(ta) {
  const before = ta.value.slice(0, ta.selectionStart);
  const m = before.match(/(?:^|\s)([@#＃])([^\s@#＃]*)$/);
  return m ? { kind: m[1] === "@" ? "node" : "project", q: m[2].toLowerCase(), start: before.length - m[2].length - 1 } : null;
}

function mentionSuggest(ta) {
  const pop = $("#mention-pop");
  const tok = mentionToken(ta);
  if (!tok) { pop.classList.add("hidden"); return; }
  let opts = [];
  if (tok.kind === "node") {
    opts = activeMachines().filter((n) => n.name.toLowerCase().includes(tok.q))
      .map((n) => ({ key: "n:" + n.id, label: n.name, sub: [n.presence === "online" ? "在线" : "离线", machineAgents(n)].filter(Boolean).join(" · "), dot: n.presence === "online" ? "completed" : "" }));
  } else {
    for (const p of S.projects.values()) {
      if (!p.name.toLowerCase().includes(tok.q)) continue;
      const locs = (p.locations || []).filter((l) => S.nodes.get(l.node_id)?.admin_state === "active");
      if (locs.length) opts.push({ key: "p:" + p.id, label: p.name, sub: locs.map((l) => nodeName(l.node_id)).join("、") });
    }
  }
  if (!opts.length) { pop.classList.add("hidden"); return; }
  pop.innerHTML = `<div class="ptitle">${tok.kind === "node" ? "选择机器" : "选择项目"}</div>` + opts.slice(0, 8).map((o, i) =>
    `<button type="button" class="mopt ${i === 0 ? "on" : ""}" data-mention="${esc(o.key)}">${o.dot !== undefined ? `<span class="sd ${o.dot}"></span>` : icon("folder")}<span class="mn">${esc(o.label)}</span><span></span><span class="msub">${esc(o.sub)}</span></button>`).join("");
  pop.classList.remove("hidden");
}

// applyMention sets the chip and removes the typed token from the text.
function applyMention(key) {
  const ta = $("#quick-form").elements.instruction;
  const tok = mentionToken(ta);
  if (tok) {
    const end = ta.selectionStart;
    ta.value = ta.value.slice(0, tok.start) + ta.value.slice(end).replace(/^\s/, "");
    ta.selectionStart = ta.selectionEnd = tok.start;
  }
  pickChoice(key);
  $("#mention-pop").classList.add("hidden");
  ta.focus();
}

function pickChoice(key) {
  const [kind, id] = [key.slice(0, 1), key.slice(2)];
  if (kind === "n") { if (Q.node !== id) { Q.node = id; Q.dir = ""; } Q.autoNode = false; }
  if (kind === "p") {
    const p = S.projects.get(id);
    const loc = (p?.locations || []).find((l) => l.node_id === Q.node) || (p?.locations || []).find((l) => S.nodes.get(l.node_id)?.admin_state === "active");
    if (loc) { Q.node = loc.node_id; Q.dir = "p:" + id; Q.autoNode = false; }
  }
  if (kind === "d") Q.dir = key;
  if (kind === "a") Q.agent = id;
  renderQuickChips();
}

// Typed @name / #name that exactly match are applied on send as well, and
// removed from the instruction.
function takeMentions(text) {
  return text.replace(/(^|\s)([@#＃])([^\s@#＃]+)/g, (all, pre, sign, name) => {
    const lower = name.toLowerCase();
    if (sign === "@") {
      const n = activeMachines().find((x) => x.name.toLowerCase() === lower);
      if (n) { pickChoice("n:" + n.id); return pre; }
    } else {
      const p = [...S.projects.values()].find((x) => x.name.toLowerCase() === lower);
      if (p) { pickChoice("p:" + p.id); return pre; }
    }
    return all;
  }).replace(/\s{2,}/g, " ").trim();
}

// ---- chip menus
function openChip(kind, anchor) {
  const pop = $("#chip-pop");
  if (kind === "more") {
    const more = $("#quick-more");
    more.hidden = !more.hidden;
    anchor.setAttribute("aria-expanded", String(!more.hidden));
    return;
  }
  if (!pop.classList.contains("hidden") && pop.dataset.kind === kind) { pop.classList.add("hidden"); return; }
  const opt = (key, on, lead, label, sub) => `<button type="button" class="mopt ${on ? "on" : ""}" data-choice="${esc(key)}">${lead}<span class="mn">${esc(label)}</span>${on ? icon("check") : "<span></span>"}${sub ? `<span class="msub">${esc(sub)}</span>` : ""}</button>`;
  let html = "";
  if (kind === "node") {
    html = activeMachines().map((n) => opt("n:" + n.id, n.id === Q.node, `<span class="sd ${n.presence === "online" ? "completed" : ""}"></span>`, n.name,
      [n.presence === "online" ? "在线" : "离线", machineAgents(n)].filter(Boolean).join(" · "))).join("");
  } else if (kind === "dir") {
    const { projects, used } = dirsOn(Q.node);
    const node = S.nodes.get(Q.node);
    html = (projects.length ? `<div class="ptitle">项目</div>` + projects.map((d) => opt(d.value, d.value === Q.dir, icon("folder"), d.label, d.path)).join("") : "")
      + (used.length ? `<div class="ptitle">这台机器上用过的目录</div>` + used.map((d) => opt(d.value, d.value === Q.dir, icon("folder"), d.label, d.path)).join("") : "")
      + `<div class="ptitle">其他目录（发送时登记为项目）</div><input id="dir-input" placeholder="${node?.os === "windows" ? "C:\\src\\app" : "/home/me/src/app"}" spellcheck="false">`;
  } else if (kind === "agent") {
    const agents = S.nodes.get(Q.node)?.agents || [];
    html = agents.map((a) => opt("a:" + a.kind, a.kind === Q.agent, "<span></span>", agentName(a.kind),
      [a.version, a.logged_in === false && "未登录", autoOnly(a) && "仅全自动"].filter(Boolean).join(" · "))).join("")
      || `<div class="list-empty">这台机器上没有检测到智能体</div>`;
  }
  pop.innerHTML = html;
  pop.dataset.kind = kind;
  pop.style.left = `${anchor.offsetLeft}px`;
  pop.classList.remove("hidden");
  $("#dir-input")?.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && !ev.isComposing && ev.target.value.trim()) {
      ev.preventDefault();
      pickChoice("d:" + ev.target.value.trim());
      pop.classList.add("hidden");
      $("#quick-form").elements.instruction.focus();
    }
  });
}

async function submitQuick() {
  const form = $("#quick-form");
  const msg = $("#quick-msg");
  if (!form || form.dataset.busy) return;
  msg.textContent = "";
  const instruction = takeMentions(form.elements.instruction.value);
  settleQuick();
  const n = S.nodes.get(Q.node);
  if (!instruction) { msg.textContent = "写下要做的事"; return; }
  if (S.emergency?.engaged) { msg.textContent = "急停已启用，解除后才能派发。"; return; }
  if (!n) { msg.textContent = "没有可用的机器"; return; }
  if (!Q.agent) { msg.textContent = "这台机器上没有检测到智能体，需要先在机器上安装并登录 Claude Code 或 Codex"; return; }
  if (!Q.dir) { msg.textContent = "选择工作目录（点目录标签，可直接输入路径）"; return; }
  form.dataset.busy = "1";
  $("#quick-send").disabled = true;
  try {
    let projectId = "";
    if (Q.dir.startsWith("p:")) projectId = Q.dir.slice(2);
    else {
      const path = Q.dir.slice(2).trim();
      const existing = [...S.projects.values()].find((p) => (p.locations || []).some((l) => l.node_id === n.id && normPath(l.path) === normPath(path)));
      projectId = existing?.id || (await api("POST", "/v1/api/projects", { name: baseName(path), locations: [{ node_id: n.id, path }] }, { "Idempotency-Key": uuid() })).id;
      Q.dir = "p:" + projectId;
    }
    const f = new FormData(form);
    const autonomy = f.get("autonomy") || "";
    if (!form.querySelector("select[name=autonomy]")?.dataset.locked) Q.autonomy = autonomy;
    const r = await api("POST", "/v1/api/dispatches", {
      instruction, autonomy: autonomy || undefined, goal_group_id: f.get("goal") || undefined,
      ttl_sec: f.get("ttl") ? Number(f.get("ttl")) * 3600 : undefined,
      target: { agent_kind: Q.agent, project_id: projectId, node_ids: [n.id] },
    }, { "Idempotency-Key": uuid() });
    if (!r.sessions.length) throw new Error(r.skipped?.[0]?.reason ? `这台机器不能执行：${r.skipped[0].reason}` : "没有创建会话");
    saveQuick();
    Q.goal = "";
    toast(n.presence === "online" ? "任务已开始" : "已排队，机器上线后开始");
    openSession(r.sessions[0].id);
  } catch (e) {
    msg.textContent = e.message;
  } finally {
    delete form.dataset.busy;
    renderQuickChips();
  }
}

// sameDirPrefill starts a task where an existing conversation ran.
function sameDirPrefill(s) {
  const p = s.project_id && S.projects.get(s.project_id);
  const onNode = p && (p.locations || []).some((l) => l.node_id === s.node_id);
  return { node: s.node_id, dir: onNode ? "p:" + p.id : s.workdir ? "d:" + s.workdir : "", agent: s.agent_kind, autoNode: false, from: s.title || "" };
}

function renderPreview(p) {
  const online = p.targets.filter((t) => t.presence === "online").length;
  const auto = p.autonomy === "full_auto" ? "全自动直跑" : "关键节点暂停审批";
  $("#dispatch-preview").innerHTML = `<div class="preview">
    <div><b>将创建 ${p.targets.length} 个会话</b> <span class="muted">· ${online} 台在线立即执行 · ${p.targets.length - online} 台离线排队 · ${auto}</span></div>
    <ul>${p.targets.map((t) => `<li>${esc(t.node_name)} <span class="muted">${t.presence === "online" ? "在线" : "离线排队"} · <span class="mono">${esc(t.workdir)}</span>${t.profile ? ` · 配置档 ${esc(t.profile)}` : ""}</span>${t.profile_note ? `<div class="error">${esc(t.profile_note)}</div>` : ""}</li>`).join("")}</ul>
    ${p.truncated ? `<div class="muted">另有 ${p.truncated} 台机器超出 max_nodes，不会派发</div>` : ""}
    ${p.skipped?.length ? `<div class="muted">跳过：${p.skipped.map((s) => `${esc(nodeName(s.node_id))}（${esc(s.reason)}）`).join("、")}</div>` : ""}
  </div>`;
}

// ---------------------------------------------------------------- emergency stop
function renderEmergency() {
  const e = S.emergency || {};
  const bar = $("#estop-bar");
  bar.classList.toggle("hidden", !e.engaged);
  if (e.engaged) bar.textContent = `急停已启用（${e.by || ""} · ${e.at ? ago(e.at) + "前" : ""}）${e.reason ? "：" + e.reason : ""}，派发与追加指令已暂停`;
}

async function toggleEmergency() {
  const engaged = !S.emergency?.engaged;
  let reason = "";
  if (engaged) {
    reason = prompt("急停会立即停止所有进行中的托管会话，并暂停新的派发与追加指令。\n请输入原因：", "");
    if (reason === null) return;
  } else if (!confirm("解除急停？之后可以重新派发任务。")) return;
  try {
    S.emergency = await api("POST", "/v1/api/emergency-stop", { engaged, reason });
    dockKey = "";
    render();
    toast(engaged ? `急停已启用，已停止 ${S.emergency.stopped || 0} 个会话` : "急停已解除");
  } catch (e) { toast("操作失败：" + e.message); }
}

async function stopDispatch(id) {
  if (!confirm("停止这次派发产生的全部会话？")) return;
  try {
    const r = await api("POST", `/v1/api/dispatches/${id}/stop`);
    toast(`已对 ${r.stopping.length} 个会话发出停止`);
  } catch (e) { toast("操作失败：" + e.message); }
}

// ---------------------------------------------------------------- admin sheet
let adminTab = "nodes";
const ADMIN_TABS = { nodes: "节点", agents: "智能体", profiles: "配置档", secrets: "凭据", mgroups: "机器组", goals: "目标组", projects: "项目", enroll: "纳管新机器" };

function openAdmin(tab) {
  if (tab) adminTab = tab;
  const dlg = $("#dlg-admin");
  dlg.innerHTML = `<div class="sheet-head"><h2>${ADMIN_TABS[adminTab]}</h2><button class="quiet" data-action="close-admin">完成</button></div>
    <div class="sheet-tabs"><div class="segmented" role="tablist">${Object.entries(ADMIN_TABS).map(([k, v]) =>
      `<button role="tab" aria-selected="${adminTab === k}" data-tab="${k}" class="${adminTab === k ? "on" : ""}">${v}</button>`).join("")}</div></div>
    <div class="sheet-body" id="admin-body">${adminBody()}</div>`;
  if (!dlg.open) dlg.showModal();
}

const nodeChips = (name) => {
  const nodes = [...S.nodes.values()].filter((n) => n.admin_state !== "revoked");
  return nodes.length ? `<div class="chips">${nodes.map((n) =>
    `<label class="chip"><input type="checkbox" name="${name}" value="${n.id}">${esc(n.name)}</label>`).join("")}</div>` : `<span class="muted">暂无节点</span>`;
};

// Capability matrix (V0.8): one row per agent per machine, as the node
// reported it. "—" means the daemon is too old to report capabilities.
function agentMatrix() {
  const rows = [];
  for (const n of [...S.nodes.values()].filter((x) => x.admin_state !== "revoked").sort((a, b) => a.name.localeCompare(b.name)))
    for (const a of n.agents || []) rows.push([n, a]);
  const mark = (a, cap) => !Array.isArray(a.caps) ? `<span class="muted">—</span>`
    : a.caps.includes(cap) ? `<span class="cap-yes" aria-label="支持">✓</span>` : `<span class="cap-no" aria-label="不支持">✗</span>`;
  return `<table class="cap-matrix"><tr><th>机器</th><th>智能体</th><th>驱动</th><th>版本</th><th>登录</th>${CAP_COLS.map(([, l]) => `<th>${l}</th>`).join("")}<th>自治上限</th></tr>
    ${rows.map(([n, a]) => `<tr>
      <td><span class="dot ${n.presence}"></span>${esc(n.name)}</td>
      <td>${esc(agentName(a.kind))}${agentName(a.kind) !== a.kind ? ` <span class="muted mono">${esc(a.kind)}</span>` : ""}</td>
      <td>${esc(DRIVER_LABEL[a.driver] || a.driver || "—")}</td>
      <td class="mono">${esc(a.version || "")}</td>
      <td>${a.logged_in === true ? "已登录" : a.logged_in === false ? `<span class="tag warn-tag" title="${esc(loginHow(a.kind))}">未登录</span>${canLogin(n, a.kind) ? " " + loginBtn(n, a.kind) : ""}` : `<span class="muted">未知</span>`}</td>
      ${CAP_COLS.map(([c]) => `<td>${mark(a, c)}</td>`).join("")}
      <td>${autoOnly(a) ? `<span title="${esc(AUTO_ONLY_HINT(a.kind))}">仅全自动</span>` : Array.isArray(a.caps) ? "可审批" : `<span class="muted">—</span>`}</td>
    </tr>`).join("") || `<tr><td colspan="${6 + CAP_COLS.length}" class="muted">还没有机器上报智能体。</td></tr>`}</table>
    <p class="muted" style="margin:0;font-size:12px">由各机器检测上报，约 10 分钟刷新一次，任务结束时也会刷新。不支持的操作在对话里不显示；仅全自动的智能体不能以「关键节点暂停审批」派发。</p>`;
}

// ---------------------------------------------------------------- terminals
// Login wizard and remote terminal (V0.8 design §5.3–5.4). Both need a
// second login within 5 minutes. The login wizard runs only the agent's own
// login command; the terminal is the machine user's full shell, offered only
// where the machine's policy.json allows it.
const nodeCan = (n, cap) => (n?.capabilities || []).includes(cap);
const canLogin = (n, kind) => n?.presence === "online" && nodeCan(n, "term.login") && !!agentOn(n.id, kind)?.can_login;
const loginBtn = (n, kind) => `<button class="quiet" data-login-node="${n.id}" data-login-agent="${esc(kind)}">登录</button>`;
S.stepUpUntil = 0;
let TERM = null;

// stepUp asks for the password (console account) or the operator token
// again; resolves true once the hub accepted it.
async function stepUp(why) {
  let me = { kind: S.user ? "user" : "token", username: S.user };
  try { me = await api("GET", "/v1/api/whoami"); } catch { /* fall back to the saved login */ }
  return new Promise((resolve) => {
    const dlg = $("#dlg-stepup");
    const byPassword = me.kind === "user";
    const user = me.username || S.user;
    dlg.innerHTML = `<form method="dialog" class="stepup"><h3>再验证一次登录</h3>
      <p class="muted">${esc(why)}需要在 5 分钟内重新验证身份。</p>
      ${byPassword ? `<label class="field">${esc(user)} 的密码<input type="password" name="secret" autocomplete="current-password" required></label>`
        : `<label class="field">操作员令牌<input type="password" name="secret" autocomplete="off" required></label>`}
      <p class="error" id="stepup-msg"></p>
      <div class="row"><button type="button" class="quiet" data-stepup-cancel>取消</button><button class="primary" type="submit">验证</button></div></form>`;
    const done = (ok) => { dlg.close(); resolve(ok); };
    dlg.querySelector("[data-stepup-cancel]").onclick = () => done(false);
    dlg.oncancel = () => resolve(false);
    dlg.querySelector("form").onsubmit = async (ev) => {
      ev.preventDefault();
      const secret = ev.target.secret.value;
      const btn = ev.target.querySelector("button[type=submit]");
      btn.disabled = true;
      try {
        let r;
        if (byPassword) {
          const p = await scramProof(user, secret);
          r = await api("POST", "/v1/api/step-up", { challenge_id: p.challenge_id, client_proof: p.client_proof });
          p.check(r.server_signature);
        } else {
          r = await api("POST", "/v1/api/step-up", { token: secret });
        }
        S.stepUpUntil = Date.parse(r.valid_until);
        done(true);
      } catch (e) {
        $("#stepup-msg").textContent = e.message;
        btn.disabled = false;
      }
    };
    dlg.showModal();
    dlg.querySelector("input").focus();
  });
}

async function openTerminal(nodeId, kind, agentKind) {
  const n = S.nodes.get(nodeId);
  if (!n) return;
  if (TERM) { toast("已经开着一个终端窗口"); return; }
  const what = kind === "login" ? `在 ${n.name} 上登录 ${agentName(agentKind)}` : `打开 ${n.name} 的终端`;
  if (Date.now() > S.stepUpUntil - 10000 && !(await stepUp(what + "，"))) return;
  const dlg = $("#dlg-term");
  dlg.innerHTML = `<div class="sheet-head"><h2>${esc(kind === "login" ? `登录 ${agentName(agentKind)} · ${n.name}` : `终端 · ${n.name}`)}</h2>
      <span class="term-status" id="term-status">正在连接…</span><button class="quiet" data-action="term-close">关闭</button></div>
    <p class="term-note">${kind === "login"
      ? "这里运行的是这台机器上的登录命令。打开它给出的链接，在你自己的浏览器里完成登录；需要验证码时直接粘贴到下面。"
      : `这是 ${esc(n.name)} 上运行 daemon 的账户的完整权限，不限于某个目录。空闲 15 分钟自动断开；输出会录制并在服务端保留 30 天。`}</p>
    <div class="term-links ${kind === "login" ? "reserve" : ""}" id="term-links"></div>
    <div class="term-host" id="term-host"></div>`;
  dlg.oncancel = (ev) => ev.preventDefault(); // Esc belongs to the terminal
  dlg.showModal();
  const status = (s, tone = "") => { const el = $("#term-status"); if (el) { el.textContent = s; el.className = "term-status " + tone; } };
  const send = (m) => { if (TERM?.ws?.readyState === 1) TERM.ws.send(JSON.stringify(m)); };
  const term = new Terminal($("#term-host"), { onData: (d) => send({ type: "input", data: d }), onResize: (cols, rows) => send({ type: "resize", cols, rows }) });
  TERM = { term, nodeId, kind, agentKind };
  term.fit();
  let r;
  try {
    r = await api("POST", `/v1/api/nodes/${nodeId}/terminals`, { kind, agent_kind: agentKind || undefined, cols: term.cols, rows: term.rows });
  } catch (e) {
    if (e.details?.reason === "step_up_required") { S.stepUpUntil = 0; closeTerminal(); return openTerminal(nodeId, kind, agentKind); }
    status(e.message, "error");
    return;
  }
  const proto = location.protocol === "https:" ? "wss" : "ws";
  const ws = new WebSocket(`${proto}://${location.host}/v1/api/terminals/${r.term_id}/ws?ticket=${encodeURIComponent(r.ticket)}`);
  TERM.ws = ws;
  let ended = false;
  // The login wizard lifts sign-in links out of the output as buttons.
  const seen = new Set(), dec = new TextDecoder();
  let tail = "";
  const findLinks = (bytes) => {
    if (kind !== "login") return;
    tail = (tail + dec.decode(bytes, { stream: true })).replace(/\x1b\[[0-9;?]*[ -\/]*[@-~]|\x1b\][^\x07]*\x07/g, "").slice(-8192);
    for (const u of tail.match(/https?:\/\/[^\s"'<>\x1b]+/g) || []) {
      if (seen.has(u) || u.length < 12) continue;
      seen.add(u);
      const a = document.createElement("a");
      a.href = u; a.target = "_blank"; a.rel = "noopener noreferrer"; a.className = "term-link";
      a.textContent = "在新标签页打开登录链接 · " + new URL(u).host;
      $("#term-links")?.appendChild(a);
    }
  };
  ws.onmessage = (ev) => {
    const m = JSON.parse(ev.data);
    if (m.type === "opened") { status("已连接", "ok"); term.focus(); }
    else if (m.type === "output") { const b = unb64(m.data); term.write(b); findLinks(b); }
    else if (m.type === "closed") {
      ended = true;
      const okLogin = kind === "login" && m.exit_code === 0;
      status(okLogin ? "登录命令已完成，正在确认登录状态…" : `已结束：${m.reason || ""}`, okLogin ? "ok" : m.exit_code ? "error" : "");
      if (okLogin) watchLogin(nodeId, agentKind);
    }
  };
  ws.onclose = () => { if (!ended) status("连接已断开", "error"); };
}

// watchLogin closes the wizard once the machine reports the agent logged in.
function watchLogin(nodeId, kind) {
  const started = Date.now();
  const tick = () => {
    if (!TERM) return;
    const a = (S.nodes.get(nodeId)?.agents || []).find((x) => x.kind === kind);
    if (a?.logged_in) {
      const el = $("#term-status");
      if (el) { el.textContent = "已登录 ✓"; el.className = "term-status ok"; }
      toast(`${agentName(kind)} 已登录`);
      setTimeout(closeTerminal, 1500);
      return;
    }
    if (Date.now() - started > 60000) {
      const el = $("#term-status");
      if (el) { el.textContent = "登录命令已结束，但机器还没报告已登录；可稍后在能力矩阵里确认"; el.className = "term-status"; }
      return;
    }
    setTimeout(tick, 1000);
  };
  tick();
}

function closeTerminal() {
  if (!TERM) return;
  try { if (TERM.ws?.readyState === 1) TERM.ws.send(JSON.stringify({ type: "close" })); } catch { /* closing anyway */ }
  try { TERM.ws?.close(); } catch { /* closing anyway */ }
  TERM.term.dispose();
  TERM = null;
  $("#dlg-term").close();
}

// terminalHistory lists a machine's terminal and login-wizard runs.
async function terminalHistory(nodeId) {
  const n = S.nodes.get(nodeId);
  const dlg = $("#dlg-term");
  if (TERM) { toast("先关闭正在使用的终端"); return; }
  let list = [];
  try { list = await api("GET", `/v1/api/terminals?node=${encodeURIComponent(nodeId)}`); } catch (e) { toast("读取失败：" + e.message); return; }
  const who = (a) => esc(String(a).replace(/^operator:(user:)?/, ""));
  dlg.innerHTML = `<div class="sheet-head"><h2>终端记录 · ${esc(n?.name || nodeId)}</h2><button class="quiet" data-action="term-close">关闭</button></div>
    <div class="sheet-body"><table><tr><th>开始</th><th>类型</th><th>操作者</th><th>时长</th><th>结束原因</th><th></th></tr>
    ${list.map((x) => `<tr><td>${esc(new Date(x.started_at).toLocaleString())}</td><td>${x.kind === "login" ? `登录 ${esc(agentName(x.agent_kind))}` : "终端"}</td>
      <td>${who(x.operator)}</td><td>${Math.max(1, Math.round((new Date(x.ended_at) - new Date(x.started_at)) / 1000))} 秒</td><td>${esc(x.reason || "")}</td>
      <td>${x.recorded ? `<button class="quiet" data-action="cast" data-id="${esc(x.id)}">下载录制</button>` : `<span class="muted">${x.kind === "login" ? "不录制" : "—"}</span>`}</td></tr>`).join("")
      || `<tr><td colspan="6" class="muted">还没有记录。</td></tr>`}</table>
    <p class="muted" style="font-size:12px">录制为 asciicast 格式（可用 asciinema 播放），保留 30 天；登录向导的输出含登录链接，不录制。</p></div>`;
  dlg.oncancel = null;
  dlg.showModal();
}

async function downloadCast(id) {
  try {
    const r = await fetch(`/v1/api/terminals/${id}/cast`, { headers: { Authorization: "Bearer " + S.token } });
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    const url = URL.createObjectURL(await r.blob());
    const a = document.createElement("a");
    a.href = url; a.download = `${id}.cast`; a.click();
    setTimeout(() => URL.revokeObjectURL(url), 5000);
  } catch (e) { toast("下载失败：" + e.message); }
}

// ---------------------------------------------------------------- handoff
// Continue a session elsewhere (V0.8 design §7.3): another machine with the
// same project, and/or another agent. The new session starts with a
// summary package of this one.
function openHandoff() {
  const s = S.sessions.get(S.selected);
  if (!s) return;
  const p = S.projects.get(s.project_id);
  const nodes = (p?.locations || []).map((l) => S.nodes.get(l.node_id)).filter((n) => n && n.admin_state === "active");
  const dlg = $("#dlg-stepup");
  const agentsOn = (n) => (n.agents || []).map((a) => a.kind);
  dlg.innerHTML = `<form class="stepup" id="handoff-form"><h3>交接这个对话</h3>
    <p class="muted">在另一台机器或用另一个智能体继续。新会话会先拿到交接包：原始任务、各回合摘要、最近的对话和 Git 状态；原机器上没推送的改动不会过去。</p>
    <label class="field">机器<select name="node">${nodes.map((n) => `<option value="${n.id}" ${n.id === s.node_id ? "selected" : ""}>${esc(n.name)}${n.id === s.node_id ? "（当前）" : ""}${n.presence === "online" ? "" : "（离线）"}</option>`).join("")}</select></label>
    <label class="field">智能体<select name="agent"></select></label>
    <label class="field">接下来要做什么<textarea name="instruction" rows="3" required placeholder="例如：在这台机器上跑完整测试并修复失败的用例"></textarea></label>
    <p class="error" id="handoff-msg"></p>
    <div class="row"><button type="button" class="quiet" data-stepup-cancel>取消</button><button class="primary" type="submit">交接</button></div></form>`;
  const form = $("#handoff-form");
  const fillAgents = () => {
    const n = S.nodes.get(form.node.value);
    form.agent.innerHTML = (n ? agentsOn(n) : []).map((k) => `<option value="${esc(k)}" ${k === s.agent_kind ? "selected" : ""}>${esc(agentName(k))}</option>`).join("");
  };
  fillAgents();
  form.node.onchange = fillAgents;
  dlg.querySelector("[data-stepup-cancel]").onclick = () => dlg.close();
  form.onsubmit = async (ev) => {
    ev.preventDefault();
    const agent = form.agent.value;
    try {
      const r = await api("POST", `/v1/api/sessions/${s.id}/handoff`, { node_id: form.node.value, agent_kind: agent, instruction: form.instruction.value,
        autonomy: autoOnly(agentOn(form.node.value, agent)) ? "full_auto" : undefined }, { "Idempotency-Key": uuid() });
      dlg.close();
      toast("已交接");
      if (r.sessions?.[0]) { S.sessions.set(r.sessions[0].id, r.sessions[0]); openSession(r.sessions[0].id); }
    } catch (e) { $("#handoff-msg").textContent = e.message; }
  };
  dlg.showModal();
}

// ---------------------------------------------------------------- files
// File panel (V0.8 design §5.4): agent configuration and project notes on a
// machine whose policy allows it; credential files are never opened.
let FILE = null; // {nodeId, path, mod_time, exists}

async function openFiles(nodeId) {
  const n = S.nodes.get(nodeId);
  if (!n) return;
  if (Date.now() > S.stepUpUntil - 10000 && !(await stepUp(`编辑 ${n.name} 上的文件，`))) return;
  const home = n.os === "windows" ? "C:\\Users\\<用户>" : "~";
  const sep = n.os === "windows" ? "\\" : "/";
  const picks = [];
  for (const p of S.projects.values()) for (const l of p.locations || []) if (l.node_id === nodeId) {
    picks.push([`${p.name} · AGENTS.md`, l.path + sep + "AGENTS.md"], [`${p.name} · CLAUDE.md`, l.path + sep + "CLAUDE.md"]);
  }
  const dlg = $("#dlg-term");
  dlg.innerHTML = `<div class="sheet-head"><h2>文件 · ${esc(n.name)}</h2><button class="quiet" data-action="term-close">关闭</button></div>
    <div class="sheet-body file-panel">
      <p class="muted">只能打开这台机器 policy.json 里 allowed_project_roots 下的文件，以及智能体的配置目录（如 ${esc(home)}${sep}.claude）；凭据类文件一律不打开。保存时如果文件在机器上被改过，会提示先重新载入。</p>
      ${picks.length ? `<div class="chips">${picks.slice(0, 12).map(([label, path]) => `<button type="button" class="chip" data-file-pick="${esc(path)}">${esc(label)}</button>`).join("")}</div>` : ""}
      <div class="row"><input id="file-path" placeholder="绝对路径" spellcheck="false" style="flex:1"><button data-action="file-load">打开</button></div>
      <textarea id="file-body" rows="18" spellcheck="false" disabled></textarea>
      <div class="row"><span class="muted" id="file-status"></span><span style="flex:1"></span><button class="primary" data-action="file-save" disabled id="file-save">保存</button></div>
    </div>`;
  dlg.oncancel = null;
  FILE = { nodeId };
  dlg.showModal();
}

async function fileLoad() {
  const path = $("#file-path")?.value.trim();
  if (!path || !FILE) return;
  const st = $("#file-status");
  try {
    const f = await api("GET", `/v1/api/nodes/${FILE.nodeId}/files?path=${encodeURIComponent(path)}`);
    FILE = { nodeId: FILE.nodeId, path, mod_time: f.exists ? f.mod_time : null };
    $("#file-body").value = f.content || "";
    $("#file-body").disabled = false;
    $("#file-save").disabled = false;
    st.textContent = f.exists ? `${f.size} 字节 · ${new Date(f.mod_time).toLocaleString()}` : "文件不存在，保存时创建";
  } catch (e) {
    if (e.details?.reason === "step_up_required") { S.stepUpUntil = 0; if (await stepUp("")) return fileLoad(); return; }
    st.textContent = e.message;
    $("#file-body").disabled = true;
    $("#file-save").disabled = true;
  }
}

async function fileSave() {
  if (!FILE?.path) return;
  const st = $("#file-status");
  try {
    const f = await api("PUT", `/v1/api/nodes/${FILE.nodeId}/files`, { path: FILE.path, content: $("#file-body").value, expect_mod_time: FILE.mod_time || undefined });
    FILE.mod_time = f.mod_time;
    st.textContent = `已保存 · ${f.size} 字节`;
    toast("已保存");
  } catch (e) { st.textContent = e.message; }
}

// ---------------------------------------------------------------- profiles
// Agent profiles (V0.8 design §5.2): edit once, apply by default, machine
// group, project or goal. The hub merges the layers for each turn; drivers
// turn them into launch arguments and never touch the machine's own
// agent configuration. A saved edit is a new version, used from the next turn.
let profileEdit = null; // profile id being edited, "new", or null

const SCOPE_LABEL = { default: "全部会话", machine_group: "机器组", project: "项目", goal_group: "目标" };
const scopeName = (a) => a.scope === "default" ? "全部会话"
  : `${SCOPE_LABEL[a.scope]}：${{ machine_group: S.mgroups, project: S.projects, goal_group: S.goals }[a.scope]?.get(a.scope_id)?.name || a.scope_id}`;

function profileList() {
  const list = [...S.profiles.values()].sort((a, b) => (a.archived - b.archived) || a.name.localeCompare(b.name));
  return `<table><tr><th>配置档</th><th>智能体</th><th>版本</th><th>套用到</th><th></th></tr>${list.map((p) => `<tr class="${p.archived ? "muted" : ""}">
      <td>${esc(p.name)}${p.archived ? ` <span class="tag">已停用</span>` : ""}<div class="muted">${esc(profileSummary(p.body))}</div></td>
      <td>${p.agent_kind ? esc(agentName(p.agent_kind)) : "全部"}</td><td class="mono">v${p.version}</td>
      <td>${(p.assignments || []).map((a) => esc(scopeName(a))).join("<br>") || `<span class="muted">未套用</span>`}</td>
      <td style="white-space:nowrap"><button class="quiet" data-profile-edit="${p.id}">编辑</button>
        <button class="quiet" data-profile-archive="${p.id}">${p.archived ? "启用" : "停用"}</button></td></tr>`).join("")
    || `<tr><td colspan="5" class="muted">还没有配置档。配置档把模型、统一说明、MCP 服务器和环境变量集中在这里维护，套用到机器组、项目或目标后，下一个回合起生效。</td></tr>`}</table>
    ${profileEdit ? profileForm(profileEdit === "new" ? null : S.profiles.get(profileEdit))
      : `<div class="row"><button class="primary" data-profile-edit="new">${icon("plus")}新建配置档</button></div>`}
    <p class="muted" style="margin:0;font-size:12px">生效顺序：全部会话 › 机器组 › 项目 › 目标，后面的覆盖前面的；说明按顺序拼接，项目和目标自己的说明也会加上。凭据不放在配置档里。</p>`;
}

function profileSummary(b) {
  const parts = [];
  if (b.model) parts.push("模型 " + b.model);
  if (b.instructions) parts.push("说明 " + b.instructions.split("\n")[0].slice(0, 40));
  const mcp = Object.keys(b.mcp_servers || {});
  if (mcp.length) parts.push("MCP " + mcp.join("、"));
  const env = Object.keys(b.env || {});
  if (env.length) parts.push("环境变量 " + env.join("、"));
  if (b.isolate_user_config) parts.push("隔离本机配置");
  if ((b.secrets || []).length) parts.push("凭据 " + b.secrets.join("、"));
  return parts.join(" · ") || "（空）";
}

function profileForm(p) {
  const b = p?.body || {};
  const has = (scope, id) => (p?.assignments || []).some((a) => a.scope === scope && (a.scope_id || "") === (id || ""));
  const chipsOf = (scope, items) => items.length ? `<div class="chips">${items.map((x) =>
    `<label class="chip"><input type="checkbox" name="as_${scope}" value="${esc(x.id)}" ${has(scope, x.id) ? "checked" : ""}>${esc(x.name)}</label>`).join("")}</div>` : `<span class="muted">暂无</span>`;
  const kinds = new Set([...agentKinds(), ...(p?.agent_kind ? [p.agent_kind] : [])]);
  return `<form data-form="profile" data-id="${p ? esc(p.id) : ""}"><h4>${p ? `编辑「${esc(p.name)}」（保存后为 v${p.version + 1}，下一个回合起生效）` : "新建配置档"}</h4>
    <div class="opts"><label class="field">名称<input name="name" required value="${esc(p?.name || "")}"></label>
      <label class="field">适用的智能体<select name="agent_kind"><option value="">全部智能体</option>${[...kinds].sort().map((k) =>
        `<option value="${esc(k)}" ${p?.agent_kind === k ? "selected" : ""}>${esc(agentName(k))}</option>`).join("")}</select></label>
      <label class="field">模型（留空用智能体自己的默认）<input name="model" value="${esc(b.model || "")}" placeholder="例如 claude-opus-5-5" spellcheck="false"></label></div>
    <label class="field">统一说明（追加到系统提示；不支持的智能体放在首条指令前）<textarea name="instructions" rows="3" placeholder="例如：所有提交使用 Conventional Commits；改动前先跑测试">${esc(b.instructions || "")}</textarea></label>
    <div class="opts"><label class="field">环境变量（每行 KEY=VALUE；节点的 env_deny 仍然生效）<textarea name="env" rows="3" spellcheck="false" placeholder="HTTP_PROXY=http://proxy:3128">${esc(Object.entries(b.env || {}).map(([k, v]) => `${k}=${v}`).join("\n"))}</textarea></label>
      <label class="field">MCP 服务器（JSON）<textarea name="mcp" rows="3" spellcheck="false" placeholder='{"issues": {"command": "issues-mcp", "args": []}}'>${esc(Object.keys(b.mcp_servers || {}).length ? JSON.stringify(b.mcp_servers, null, 1) : "")}</textarea></label></div>
    <label class="field">插件目录（每行一个，机器上的路径；Claude Code）<textarea name="plugins" rows="2" spellcheck="false">${esc((b.plugins || []).join("\n"))}</textarea></label>
    <label class="field">凭据（每回合开始时在线下发给智能体，作为同名环境变量）${S.secrets.size ? `<div class="chips">${[...S.secrets.values()].map((s) =>
      `<label class="chip"><input type="checkbox" name="secret" value="${esc(s.name)}" ${(b.secrets || []).includes(s.name) ? "checked" : ""}>${esc(s.name)}</label>`).join("")}</div>`
      : `<span class="muted">还没有凭据，先在「凭据」页添加</span>`}</label>
    <label class="toggle"><input type="checkbox" name="isolate" ${b.isolate_user_config ? "checked" : ""}>忽略机器上用户自己的全局配置，只用配置档（适合专用构建机，让每台机器行为一致）</label>
    <h4>套用到</h4>
    <label class="toggle"><input type="checkbox" name="as_default" ${has("default", "") ? "checked" : ""}>全部会话（默认）</label>
    <label class="field">机器组${chipsOf("machine_group", [...S.mgroups.values()])}</label>
    <label class="field">项目${chipsOf("project", [...S.projects.values()])}</label>
    <label class="field">目标${chipsOf("goal_group", [...S.goals.values()].filter((g) => !g.archived || has("goal_group", g.id)))}</label>
    <div class="row"><button type="button" class="quiet" data-profile-edit="">取消</button><button class="primary">${p ? "保存为新版本" : "创建"}</button></div></form>`;
}

// profileBody reads the form; throws with a readable message.
function profileBody(f) {
  const env = {};
  for (const line of String(f.get("env") || "").split("\n")) {
    const s = line.trim();
    if (!s) continue;
    const i = s.indexOf("=");
    if (i <= 0) throw new Error(`环境变量这一行看不懂：${s}（应为 KEY=VALUE）`);
    env[s.slice(0, i).trim()] = s.slice(i + 1);
  }
  let mcp = {};
  const raw = String(f.get("mcp") || "").trim();
  if (raw) {
    try { mcp = JSON.parse(raw); } catch { throw new Error("MCP 服务器不是有效的 JSON"); }
    if (typeof mcp !== "object" || Array.isArray(mcp)) throw new Error('MCP 服务器应为 {"名称": {"command": ...}}');
  }
  return {
    model: String(f.get("model") || "").trim() || undefined,
    instructions: String(f.get("instructions") || "").trim() || undefined,
    env: Object.keys(env).length ? env : undefined,
    mcp_servers: Object.keys(mcp).length ? mcp : undefined,
    plugins: String(f.get("plugins") || "").split("\n").map((x) => x.trim()).filter(Boolean),
    isolate_user_config: !!f.get("isolate") || undefined,
    secrets: f.getAll("secret"),
  };
}

function profileAssignments(f) {
  const out = f.get("as_default") ? [{ scope: "default" }] : [];
  for (const scope of ["machine_group", "project", "goal_group"]) for (const id of f.getAll("as_" + scope)) out.push({ scope, scope_id: id });
  return out;
}

async function toggleProfile(id) {
  const p = S.profiles.get(id);
  if (!p) return;
  try {
    await api("PATCH", `/v1/api/profiles/${id}`, { archived: !p.archived });
    setTimeout(() => openAdmin(), 150);
  } catch (e) { toast("操作失败：" + e.message); }
}

// Secrets (V0.8 design §5.3): write-only; a profile names the ones its
// agents get, and only machines with accept_secrets receive them.
function secretList() {
  const used = (name) => [...S.profiles.values()].filter((p) => !p.archived && (p.body.secrets || []).includes(name)).map((p) => p.name);
  return `<table><tr><th>名称</th><th>最后更新</th><th>使用它的配置档</th><th></th></tr>${[...S.secrets.values()].sort((a, b) => a.name.localeCompare(b.name)).map((s) =>
    `<tr><td class="mono">${esc(s.name)}</td><td>${esc(new Date(s.updated_at).toLocaleString())} <span class="muted">${esc(String(s.updated_by || "").replace(/^operator:(user:)?/, ""))}</span></td>
      <td>${esc(used(s.name).join("、")) || `<span class="muted">未使用</span>`}</td>
      <td><button class="danger" data-action="secret-delete" data-name="${esc(s.name)}">删除</button></td></tr>`).join("")
    || `<tr><td colspan="4" class="muted">还没有凭据。</td></tr>`}</table>
    <form data-form="secret" autocomplete="off"><h4>设置凭据（已有同名的会被替换）</h4>
      <div class="opts"><label class="field">名称（即智能体看到的环境变量名）<input name="name" required placeholder="ANTHROPIC_API_KEY" spellcheck="false"></label>
        <label class="field">值（保存后无法再查看）<input name="value" type="password" required autocomplete="new-password"></label></div>
      <div class="row"><button class="primary">保存</button></div></form>
    <p class="muted" style="margin:0;font-size:12px">凭据在服务端加密保存，界面只能写、不能读回。在配置档里选择要用的凭据后，每个回合开始时由机器在线取用，只放进智能体进程的环境变量，不写磁盘、不进日志和对话。机器需要在 policy.json 里设置 <code>"accept_secrets": true</code> 才会接收。</p>`;
}

function adminBody() {
  switch (adminTab) {
    case "agents":
      return agentMatrix();
    case "profiles":
      return profileList();
    case "secrets":
      return secretList();
    case "nodes":
      return `<table><tr><th>节点</th><th>系统</th><th>状态</th><th>智能体</th><th>版本</th><th></th></tr>
        ${[...S.nodes.values()].filter((n) => n.admin_state !== "revoked").map((n) => `<tr>
          <td><span class="dot ${n.presence}"></span>${esc(n.name)}${n.hostname && n.hostname !== n.name ? ` <span class="muted">（${esc(n.hostname)}）</span>` : ""}
            <div class="mc-tags">${Object.entries(n.labels || {}).map(([k, v]) => `<span class="tag">${esc(v ? `${k}:${v}` : k)}</span>`).join("")}</div></td>
          <td>${esc(n.os)}/${esc(n.arch)}</td>
          <td>${n.presence === "online" ? "在线" : "离线"} · ${{ active: "正常", cordoned: "已隔离", revoked: "已吊销" }[n.admin_state]}</td>
          <td>${(n.agents || []).map((a) => `${esc(agentName(a.kind))} <span class="muted">${esc(a.version)}</span>${a.logged_in === false ? ` <span class="tag warn-tag" title="${esc(loginHow(a.kind))}">未登录</span>` : ""}`).join("<br>") || "—"}</td>
          <td class="mono">${esc(n.daemon_version)}</td>
          <td style="white-space:nowrap"><button class="quiet" data-node-rename="${n.id}">改名</button><button class="quiet" data-node-labels="${n.id}">标签</button>${n.admin_state === "active" ? `<button class="quiet" data-action="node-admin" data-id="${n.id}" data-to="cordoned">隔离</button>` : ""}
              ${n.admin_state === "cordoned" ? `<button class="quiet" data-action="node-admin" data-id="${n.id}" data-to="active">恢复</button>` : ""}
              <button class="danger" data-action="node-admin" data-id="${n.id}" data-to="revoked">吊销</button></td>
        </tr>`).join("") || `<tr><td colspan="6" class="muted">尚未纳管节点，去「纳管新机器」生成令牌。</td></tr>`}</table>
        <p class="muted" style="margin:0;font-size:12px">隔离：不再接收新会话，已有会话继续。吊销：拒绝该节点连接，不可撤销。</p>`;
    case "mgroups":
      return `<table><tr><th>机器组</th><th>成员</th></tr>${[...S.mgroups.values()].map((g) =>
        `<tr><td>${esc(g.name)}<div class="muted">${esc(g.description)}</div></td><td>${g.node_ids.map((id) => esc(nodeName(id))).join("、") || "—"}</td></tr>`).join("")
        || `<tr><td colspan="2" class="muted">还没有机器组</td></tr>`}</table>
        <form data-form="mgroup"><h4>新建机器组</h4>
          <div class="opts"><label class="field">名称<input name="name" required></label><label class="field">说明<input name="description"></label></div>
          <label class="field">成员${nodeChips("nodes")}</label><div class="row"><button class="primary">创建</button></div></form>`;
    case "goals":
      return `<table><tr><th>目标组</th><th>默认自治档位</th></tr>${[...S.goals.values()].map((g) =>
        `<tr><td>${esc(g.name)}<div class="muted">${esc(g.description)}</div></td><td>${{ full_auto: "全自动", gated: "审批" }[g.default_autonomy] || "继承"}</td></tr>`).join("")
        || `<tr><td colspan="2" class="muted">还没有目标组</td></tr>`}</table>
        <form data-form="goal"><h4>新建目标组</h4>
          <div class="opts"><label class="field">名称<input name="name" required></label><label class="field">默认自治档位
          <select name="default_autonomy"><option value="">继承</option><option value="full_auto">全自动直跑</option><option value="gated">关键节点审批</option></select></label></div>
          <label class="field">说明<input name="description"></label><div class="row"><button class="primary">创建</button></div></form>`;
    case "projects": {
      const nodesOpt = [...S.nodes.values()].filter((n) => n.admin_state !== "revoked").map((n) => `<option value="${n.id}">${esc(n.name)}</option>`).join("");
      return `<table><tr><th>项目</th><th>检出位置（节点 → 路径）</th></tr>${[...S.projects.values()].map((p) =>
        `<tr><td>${esc(p.name)}<div class="mono">${esc(p.vcs_remote)}</div></td><td>${p.locations.map((l) =>
          `${esc(nodeName(l.node_id))} → <span class="mono">${esc(l.path)}</span>`).join("<br>") || "—"}</td></tr>`).join("")
        || `<tr><td colspan="2" class="muted">还没有项目</td></tr>`}</table>
        <form data-form="project"><h4>登记项目</h4>
          <div class="opts"><label class="field">名称<input name="name" required></label><label class="field">Git 远端（可选）<input name="vcs_remote"></label>
          <label class="field">首个检出节点<select name="node"><option value="">—</option>${nodesOpt}</select></label><label class="field">该节点上的路径<input name="path" placeholder="/home/me/src/app"></label></div>
          <div class="row"><button class="primary">登记</button></div></form>
        ${S.projects.size ? `<form data-form="location"><h4>为已有项目添加检出位置</h4>
          <div class="opts"><label class="field">项目<select name="project">${[...S.projects.values()].map((p) => `<option value="${p.id}">${esc(p.name)}</option>`).join("")}</select></label>
          <label class="field">节点<select name="node">${nodesOpt}</select></label></div>
          <label class="field">路径<input name="path" required></label><div class="row"><button class="primary">添加</button></div></form>` : ""}
        <p class="muted" style="margin:0;font-size:12px">agent-fleet 不会在项目目录里写入任何文件，路径只保存在 Hub。</p>`;
    }
    case "enroll":
      return `<form data-form="enroll"><h4>生成纳管令牌</h4>
          <p class="muted" style="margin:0;font-size:13px">在要管理的机器上执行生成的命令即可接入，并安装为开机（登录）自启的服务。一次接入多台机器时，把可用次数设为机器数。</p>
          <div class="opts"><label class="field">可用次数（台）<input name="uses" type="number" min="1" max="1000" value="1"></label>
            <label class="field">有效期（小时）<input name="ttl" type="number" min="1" max="720" value="1"></label></div>
          <label class="toggle"><input type="checkbox" name="observe">同时同步这些机器上已有的 Claude 对话（只读，会把对话内容传到服务端）</label>
          <label class="field">自动加上的标签（可选，例如 role=build, gpu=a100）<input name="labels" placeholder="key=value, key=value" spellcheck="false"></label>
          ${S.mgroups.size ? `<label class="field">自动加入的机器组<div class="chips">${[...S.mgroups.values()].map((g) =>
            `<label class="chip"><input type="checkbox" name="mgrp" value="${g.id}">${esc(g.name)}</label>`).join("")}</div></label>` : ""}
          <div class="row"><button class="primary">生成令牌</button></div></form><div id="enroll-out"></div>`;
  }
  return "";
}

async function submitAdminForm(form) {
  const f = new FormData(form);
  try {
    switch (form.dataset.form) {
      case "secret": {
        const name = String(f.get("name")).trim();
        await api("PUT", `/v1/api/secrets/${encodeURIComponent(name)}`, { value: f.get("value") });
        break;
      }
      case "profile": {
        const body = { name: String(f.get("name")).trim(), agent_kind: f.get("agent_kind") || "", body: profileBody(f), assignments: profileAssignments(f) };
        if (form.dataset.id) await api("PATCH", `/v1/api/profiles/${form.dataset.id}`, body);
        else await api("POST", "/v1/api/profiles", body, { "Idempotency-Key": uuid() });
        profileEdit = null;
        break;
      }
      case "mgroup":
        await api("POST", "/v1/api/machine-groups", { name: f.get("name"), description: f.get("description"), node_ids: f.getAll("nodes") });
        break;
      case "goal":
        await api("POST", "/v1/api/goal-groups", { name: f.get("name"), description: f.get("description"), default_autonomy: f.get("default_autonomy") || undefined });
        break;
      case "project": {
        const loc = f.get("node") && f.get("path") ? [{ node_id: f.get("node"), path: f.get("path") }] : [];
        await api("POST", "/v1/api/projects", { name: f.get("name"), vcs_remote: f.get("vcs_remote") || undefined, locations: loc });
        break;
      }
      case "location":
        await api("POST", `/v1/api/projects/${f.get("project")}/locations`, { node_id: f.get("node"), path: f.get("path") });
        break;
      case "enroll": {
        const r = await api("POST", "/v1/api/enroll-tokens", { machine_group_ids: f.getAll("mgrp"),
          max_uses: Number(f.get("uses")) || 1, ttl_sec: (Number(f.get("ttl")) || 1) * 3600, labels: parseLabels(f.get("labels")) });
        const obs = f.get("observe") ? " --observe" : "";
        const labelOS = { linux: "Linux", darwin: "macOS", windows: "Windows（PowerShell）" };
        $("#enroll-out").innerHTML = `<div style="display:grid;gap:8px"><h4>令牌只显示一次 · 可接入 ${r.max_uses || 1} 台 · ${esc(new Date(r.expires_at).toLocaleString())} 前有效</h4>
          <p class="muted" style="margin:0;font-size:12.5px">还没装 fleet-daemon 的机器先执行仓库 README 里的一行安装命令。</p>
          ${Object.entries(r.install_command).map(([os, cmd]) => `<label class="field">${esc(labelOS[os] || os)}<div class="copybox">${esc(cmd + obs)}</div></label>`).join("")}</div>`;
        return;
      }
    }
    toast("已保存");
    setTimeout(() => openAdmin(), 150); // re-render after the change stream lands
  } catch (e) { toast("保存失败：" + e.message); }
}

async function nodeAdmin(id, to) {
  if (to === "revoked" && !confirm("吊销后该节点将无法再连接，且不可撤销。继续？")) return;
  try {
    await api("PATCH", `/v1/api/nodes/${id}`, { admin_state: to });
    setTimeout(() => openAdmin(), 150);
  } catch (e) { toast("操作失败：" + e.message); }
}

// ---------------------------------------------------------------- events
document.addEventListener("click", (ev) => {
  if (!ev.target.closest("#machine-pop, #machine-btn")) closeMachinePicker();
  if (!ev.target.closest("#chip-pop, [data-chip]")) $("#chip-pop")?.classList.add("hidden");
  if (!ev.target.closest("#mention-pop, #quick-form textarea")) $("#mention-pop")?.classList.add("hidden");
  const t = ev.target.closest("[data-action],[data-status],[data-session],[data-tab],[data-admin],[data-pick],[data-chip],[data-choice],[data-mention],[data-view],[data-fleet-status],[data-new-on],[data-ack],[data-resume],[data-machine-card],[data-project],[data-merge],[data-proj-rename],[data-goal],[data-goal-new],[data-goal-edit],[data-goal-archive],[data-goal-task],[data-batch],[data-retry],[data-rename],[data-node-rename],[data-node-labels],[data-archive],[data-unarchive],[data-archive-group],[data-profile-edit],[data-profile-archive],[data-proj-instr],[data-goal-instr],[data-login-node],[data-term-node],[data-term-history],[data-file-node],[data-file-pick]");
  if (!t) return;
  if (t.dataset.fileNode) return openFiles(t.dataset.fileNode);
  if (t.dataset.filePick) { $("#file-path").value = t.dataset.filePick; return fileLoad(); }
  if (t.dataset.loginNode) return openTerminal(t.dataset.loginNode, "login", t.dataset.loginAgent);
  if (t.dataset.termNode) return openTerminal(t.dataset.termNode, "shell");
  if (t.dataset.termHistory) return terminalHistory(t.dataset.termHistory);
  if (t.dataset.profileEdit !== undefined) { profileEdit = t.dataset.profileEdit || null; return openAdmin("profiles"); }
  if (t.dataset.profileArchive) return toggleProfile(t.dataset.profileArchive);
  if (t.dataset.projInstr !== undefined) return saveInstructions("project");
  if (t.dataset.goalInstr !== undefined) return saveInstructions("goal");
  if (t.dataset.pick !== undefined) return setMachine(t.dataset.pick);
  if (t.dataset.view) { ev.preventDefault(); return setView(t.dataset.view); }
  if (t.dataset.project) return openProject(t.dataset.project);
  if (t.dataset.goal) { ev.preventDefault(); return openGoal(t.dataset.goal); }
  if (t.dataset.goalNew !== undefined) return goalAction("new");
  if (t.dataset.goalEdit !== undefined) return goalAction("edit");
  if (t.dataset.goalArchive !== undefined) return goalAction("archive");
  if (t.dataset.goalTask !== undefined) return goalAction("task");
  if (t.dataset.batch) return openBatch(t.dataset.batch);
  if (t.dataset.retry) return retryBatch(t.dataset.retry);
  if (t.dataset.rename !== undefined) return renameSession();
  if (t.dataset.nodeRename) return editNode(t.dataset.nodeRename, "name");
  if (t.dataset.archive) return archive([t.dataset.archive], true);
  if (t.dataset.unarchive) return archive([t.dataset.unarchive], false);
  if (t.dataset.archiveGroup) {
    const ids = (S.listGroups?.[t.dataset.archiveGroup] || []).filter((id) => canArchive(S.sessions.get(id)));
    if (ids.length && confirm(`归档「${t.dataset.archiveGroup}」中 ${ids.length} 个已结束的对话？它们有新动态时会自动回到列表。`)) archive(ids, true);
    return;
  }
  if (t.dataset.action === "shortcuts") return toggleShortcuts();
  if (t.dataset.nodeLabels) return editNode(t.dataset.nodeLabels, "labels");
  if (t.dataset.merge) return mergeProjects(t.dataset.merge.split(","));
  if (t.dataset.projRename !== undefined) return renameProject();
  if (t.dataset.fleetStatus) { S.fleet.status = t.dataset.fleetStatus; return renderFleet(); }
  if (t.dataset.newOn) return openQuick({ node: t.dataset.newOn, dir: "", autoNode: false });
  if (t.dataset.ack) { api("POST", `/v1/api/sessions/${t.dataset.ack}/read`).catch((e) => toast("操作失败：" + e.message)); const s = S.sessions.get(t.dataset.ack); if (s) { s.unread = false; render(); } return; }
  if (t.dataset.resume) { api("POST", `/v1/api/sessions/${t.dataset.resume}/resume`).then(() => toast("已请求恢复"), (e) => toast("恢复失败：" + e.message)); return; }
  if (t.dataset.machineCard) { S.view = "empty"; return setMachine(t.dataset.machineCard); }
  if (t.dataset.chip) { ev.preventDefault(); return openChip(t.dataset.chip, t); }
  if (t.dataset.choice) { pickChoice(t.dataset.choice); $("#chip-pop").classList.add("hidden"); return $("#quick-form textarea")?.focus(); }
  if (t.dataset.mention) return applyMention(t.dataset.mention);
  if (t.dataset.status) { S.filter.status = t.dataset.status; return render(); }
  if (t.dataset.session) return openSession(t.dataset.session);
  if (t.dataset.tab) return openAdmin(t.dataset.tab);
  if (t.dataset.admin) return openAdmin(t.dataset.admin);
  switch (t.dataset.action) {
    case "clear-filter":
      Object.assign(S.filter, { origin: "", node: "", agent: "", project: "", goal: "", mgrp: "" });
      return render();
    case "new": return openQuick();
    case "new-here": { const s = S.sessions.get(S.selected); return s && openQuick(sameDirPrefill(s)); }
    case "multi-task": ev.preventDefault(); return openNewTask(true);
    case "close": return closeSession();
    case "interrupt": case "stop": case "resume": return sessionAction(t.dataset.action);
    case "term-close": if (TERM) return closeTerminal(); return $("#dlg-term").close();
    case "cast": return downloadCast(t.dataset.id);
    case "secret-delete":
      if (!confirm(`删除凭据 ${t.dataset.name}？引用它的配置档在下一个回合会因取不到它而失败。`)) return;
      return api("DELETE", `/v1/api/secrets/${encodeURIComponent(t.dataset.name)}`).then(() => setTimeout(() => openAdmin(), 150)).catch((e) => toast("删除失败：" + e.message));
    case "handoff": return openHandoff();
    case "file-load": return fileLoad();
    case "file-save": return fileSave();
    case "send": return sendFollowUp();
    case "copy": {
      const code = t.closest(".code")?.querySelector("code")?.textContent || "";
      navigator.clipboard?.writeText(code).then(() => { t.textContent = "已复制"; setTimeout(() => { t.textContent = "复制"; }, 1500); },
        () => toast("复制失败：浏览器不允许访问剪贴板"));
      return;
    }
    case "unfold": t.closest(".bubble").classList.remove("folded"); t.remove(); return;
    case "approve": return decide(t.dataset.id, "approve");
    case "deny": return decide(t.dataset.id, "deny");
    case "estop": return toggleEmergency();
    case "close-admin": return $("#dlg-admin").close();
    case "node-admin": return nodeAdmin(t.dataset.id, t.dataset.to);
    case "stop-dispatch": return stopDispatch(t.dataset.id);
  }
});
// Labels are typed as "key=value, key=value" (a bare word is a key).
function parseLabels(text) {
  const out = {};
  for (const part of String(text || "").split(/[,，\n]/)) {
    const [k, ...v] = part.split("=");
    if (k.trim()) out[k.trim()] = v.join("=").trim();
  }
  return out;
}

async function editNode(id, what) {
  const n = S.nodes.get(id);
  if (!n) return;
  let body;
  if (what === "name") {
    const name = prompt(`给 ${n.hostname} 起个好认的名字（例如 build-win-01、gpu-a100-2）`, n.name);
    if (name === null || !name.trim() || name.trim() === n.name) return;
    body = { name: name.trim() };
  } else {
    const cur = Object.entries(n.labels || {}).map(([k, v]) => (v ? `${k}=${v}` : k)).join(", ");
    const text = prompt("标签，用逗号分隔，例如 role=build, gpu=a100, owner=louis（清空即删除全部标签）", cur);
    if (text === null) return;
    body = { labels: parseLabels(text) };
  }
  try {
    await api("PATCH", `/v1/api/nodes/${id}`, body);
    toast("已保存");
    if ($("#dlg-admin").open) setTimeout(() => openAdmin(), 150);
  } catch (e) { toast("保存失败：" + e.message); }
}

// Server-side content search, debounced; results join the list.
let searchTimer = null, searchSeq = 0;
function searchSoon(q) {
  clearTimeout(searchTimer);
  if (q.length < 2) { S.searchHits = []; return; }
  searchTimer = setTimeout(async () => {
    const seq = ++searchSeq;
    try {
      const hits = await api("GET", `/v1/api/search?q=${encodeURIComponent(q)}&limit=50`);
      if (seq === searchSeq) { S.searchHits = hits; renderList(); }
    } catch { /* keep the local filter */ }
  }, 300);
}

async function archive(ids, archived) {
  try {
    const r = await api("POST", "/v1/api/sessions/archive", { session_ids: ids, archived });
    toast(archived ? `已归档 ${r.changed.length} 个对话${r.skipped?.length ? `（${r.skipped.length} 个仍在运行，未归档）` : ""}` : "已取消归档");
  } catch (e) { toast("操作失败：" + e.message); }
}

async function renameSession() {
  const s = S.sessions.get(S.selected);
  const title = prompt("对话标题", s?.title || "");
  if (title === null || !title.trim()) return;
  try { await api("PATCH", `/v1/api/sessions/${s.id}`, { title: title.trim() }); } catch (e) { toast("重命名失败：" + e.message); }
}

document.addEventListener("change", (ev) => {
  if (ev.target.id === "goal-pick") {
    api("PATCH", `/v1/api/sessions/${S.selected}`, { goal_group_id: ev.target.value })
      .then(() => toast(ev.target.value ? "已归入目标" : "已移出目标"), (e) => toast("操作失败：" + e.message));
    return;
  }
  if (ev.target.id === "show-archived") { S.showArchived = ev.target.checked; return renderGoals(); }
  const k = ev.target.dataset?.filter;
  if (k) { S.filter[k] = ev.target.value; render(); }
});
document.addEventListener("submit", (ev) => {
  if (ev.target.dataset.form) { ev.preventDefault(); submitAdminForm(ev.target); }
});
document.addEventListener("input", (ev) => {
  if (ev.target.id === "goal-instr") S.goalInstrDraft = ev.target.value; // the goal page re-renders on updates
  if (ev.target.id === "search") { S.filter.q = ev.target.value.trim().toLowerCase(); renderList(); searchSoon(ev.target.value.trim()); }
  if (ev.target.id === "machine-q") renderMachineOptions(ev.target.value.trim().toLowerCase());
  if (ev.target.id === "fleet-q") { S.fleet.q = ev.target.value.trim(); renderFleet(); }
  if (ev.target.id === "proj-q") { S.projQ = ev.target.value.trim(); renderProjects(); }
  if (ev.target.matches(".composer textarea")) { // grow with the text, up to the CSS max-height
    ev.target.style.height = "auto";
    ev.target.style.height = ev.target.scrollHeight + "px";
  }
});
// Keyboard: j/k (or arrows) walk the conversation list, / searches,
// ? lists every shortcut.
const SHORTCUTS = [["N", "新任务"], ["/ 或 ⌘K", "搜索对话"], ["J / ↓", "下一个对话"], ["K / ↑", "上一个对话"], ["G 然后 O", "总览"],
  ["G 然后 A", "需要处理"], ["G 然后 P", "项目"], ["G 然后 G", "目标"], ["Enter", "发送（输入框中）"], ["Esc", "返回 / 关闭"], ["?", "显示这份列表"]];
function toggleShortcuts(force) {
  let el = $("#shortcuts");
  if (el && force !== true) { el.remove(); return; }
  if (el) return;
  el = document.createElement("div");
  el.id = "shortcuts";
  el.className = "shortcuts";
  el.setAttribute("role", "dialog");
  el.innerHTML = `<h3>${icon("keyboard")}键盘快捷键</h3><dl>${SHORTCUTS.map(([k, v]) => `<dt>${k.split(" ").map((x) => /^(或|然后)$/.test(x) ? x : `<kbd>${esc(x)}</kbd>`).join(" ")}</dt><dd>${v}</dd>`).join("")}</dl>`;
  document.body.append(el);
}
function stepList(dir) {
  const items = [...document.querySelectorAll("#list .item")];
  if (!items.length) return;
  let i = items.findIndex((x) => x.classList.contains("sel"));
  i = i < 0 ? (dir > 0 ? 0 : items.length - 1) : Math.min(items.length - 1, Math.max(0, i + dir));
  items[i].scrollIntoView({ block: "nearest" });
  openSession(items[i].dataset.session);
}
let gPending = 0;
document.addEventListener("keydown", (ev) => {
  const typing = ev.target.closest?.("input, textarea, select, [contenteditable]") || document.querySelector("dialog[open]");
  if (!typing && !ev.ctrlKey && !ev.metaKey && !ev.altKey) {
    if (Date.now() - gPending < 1200) {
      const view = { o: "fleet", a: "attention", p: "projects", g: "goals" }[ev.key.toLowerCase()];
      gPending = 0;
      if (view) { ev.preventDefault(); return setView(view); }
    }
    if (ev.key === "g") { gPending = Date.now(); return; }
    if (ev.key === "j" || ev.key === "ArrowDown") { ev.preventDefault(); return stepList(1); }
    if (ev.key === "k" || ev.key === "ArrowUp") { ev.preventDefault(); return stepList(-1); }
    if (ev.key === "/") { ev.preventDefault(); return $("#search").focus(); }
    if (ev.key === "?") { ev.preventDefault(); return toggleShortcuts(); }
  }
  if (ev.key === "Escape" && $("#shortcuts")) { $("#shortcuts").remove(); return; }
  if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey)) {
    if (ev.target.id === "followup") { ev.preventDefault(); sendFollowUp(); }
    else if (ev.target.closest?.("#dispatch-form")) { ev.preventDefault(); ev.target.closest?.("form").requestSubmit(); }
  }
  if (ev.key === "k" && (ev.ctrlKey || ev.metaKey)) { ev.preventDefault(); $("#search").focus(); }
  // N anywhere outside a text field starts a new task.
  if ((ev.key === "n" || ev.key === "N") && !ev.ctrlKey && !ev.metaKey && !ev.altKey && !ev.target.closest?.("input, textarea, select, [contenteditable]")
      && !document.querySelector("dialog[open]")) {
    ev.preventDefault();
    if ($("#quick-form")) $("#quick-form textarea").focus(); else openQuick();
    return;
  }
  if (ev.key === "Escape" && !$("#chip-pop")?.classList.contains("hidden") && $("#chip-pop")) { $("#chip-pop").classList.add("hidden"); return; }
  if (ev.key === "Escape" && !$("#machine-pop").classList.contains("hidden")) { closeMachinePicker(); $("#machine-btn").focus(); return; }
  if (ev.target.id === "machine-q" && (ev.key === "ArrowDown" || ev.key === "ArrowUp")) {
    ev.preventDefault();
    const opts = [...document.querySelectorAll("#machine-opts .mopt")];
    let i = opts.findIndex((o) => o.classList.contains("kb"));
    opts[i]?.classList.remove("kb");
    i = (i + (ev.key === "ArrowDown" ? 1 : opts.length - 1)) % opts.length;
    opts[i]?.classList.add("kb");
    opts[i]?.scrollIntoView({ block: "nearest" });
    return;
  }
  if (ev.key === "Enter" && ev.target.id === "machine-q") { ev.preventDefault(); ($("#machine-opts .mopt.kb") || $("#machine-opts .mopt"))?.click(); return; }
  if (ev.key === "Escape" && !document.querySelector("dialog[open]") && S.view !== "empty" && !ev.target.closest?.("input,textarea")) closeSession();
});
$("#btn-new").innerHTML = `${icon("plus")}新任务`;
$("#btn-new").onclick = () => openQuick();
document.querySelectorAll("[data-icon]").forEach((e) => { e.innerHTML = icon(e.dataset.icon); });
$("#machine-btn").onclick = () => $("#machine-pop").classList.contains("hidden") ? openMachinePicker() : closeMachinePicker();
$("#search").parentElement.querySelector(".search-icon").innerHTML = icon("search");
$("#btn-rail").innerHTML = icon("sidebar");
$("#btn-rail").onclick = () => {
  const app = $("#app");
  if (matchMedia("(max-width: 1180px)").matches) app.classList.toggle("show-rail");
  else localStorage.setItem("fleet.rail", app.classList.toggle("no-rail") ? "off" : "on");
};
if (localStorage.getItem("fleet.rail") === "off") $("#app").classList.add("no-rail");
setInterval(() => S.sessions.size && renderList(), 60000); // refresh relative times

// ---------------------------------------------------------------- boot
function showLogin(msg = "") {
  $("#app").classList.add("hidden");
  $("#login").classList.remove("hidden");
  $("#login-error").textContent = msg;
  stopStream();
  if (!msg) $("#login-user").focus();
}

// ---------------------------------------------------------------- login
// SCRAM-SHA-256 (RFC 5802/7677, see proto/scram.go): the password is turned
// into a one-time proof here and never leaves the browser. The hub's reply
// is checked too, so a server that does not hold the verifier is refused.
const utf8 = new TextEncoder();
const b64 = (bytes) => btoa(String.fromCharCode(...bytes));
const unb64 = (s) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));
async function hmacSHA256(key, msg) {
  const k = await crypto.subtle.importKey("raw", key, { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
  return new Uint8Array(await crypto.subtle.sign("HMAC", k, typeof msg === "string" ? utf8.encode(msg) : msg));
}
async function postJSON(path, body) {
  const r = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const out = await r.json().catch(() => ({}));
  if (!r.ok) {
    const e = new Error(r.status === 429 ? "尝试过于频繁，请稍后再试" : out.error?.message || `登录失败（HTTP ${r.status}）`);
    e.status = r.status;
    throw e;
  }
  return out;
}
// scramProof runs the client side of a SCRAM-SHA-256 exchange up to the
// proof; check(serverSignature) then verifies the hub (mutual auth).
async function scramProof(user, pass) {
  if (!window.isSecureContext || !crypto.subtle) throw new Error("当前连接不安全，浏览器禁用了加密接口：请用 https:// 地址访问");
  const cnonce = b64(crypto.getRandomValues(new Uint8Array(18))).replace(/\+/g, "-").replace(/\//g, "_");
  const ch = await postJSON("/v1/api/login/challenge", { username: user, client_nonce: cnonce });
  // Refuse a challenge that ignores our nonce or weakens the key derivation.
  if (!ch.nonce?.startsWith(cnonce) || !(ch.iterations >= 100000 && ch.iterations <= 10000000)) throw new Error("服务端质询不合法，已中止登录");
  const pw = await crypto.subtle.importKey("raw", utf8.encode(pass), "PBKDF2", false, ["deriveBits"]);
  const salted = new Uint8Array(await crypto.subtle.deriveBits(
    { name: "PBKDF2", hash: "SHA-256", salt: unb64(ch.salt), iterations: ch.iterations }, pw, 256));
  const clientKey = await hmacSHA256(salted, "Client Key");
  const storedKey = new Uint8Array(await crypto.subtle.digest("SHA-256", clientKey));
  const serverKey = await hmacSHA256(salted, "Server Key");
  const authMessage = `n=${user},r=${ch.nonce},s=${ch.salt},i=${ch.iterations}`;
  const sig = await hmacSHA256(storedKey, authMessage);
  const proof = clientKey.map((b, i) => b ^ sig[i]);
  const expected = b64(await hmacSHA256(serverKey, authMessage));
  return {
    challenge_id: ch.challenge_id, client_proof: b64(proof),
    check: (serverSig) => { if (serverSig !== expected) throw new Error("服务端身份校验失败，已中止"); },
  };
}

async function scramLogin(user, pass) {
  const p = await scramProof(user, pass);
  const res = await postJSON("/v1/api/login", { username: user, challenge_id: p.challenge_id, client_proof: p.client_proof });
  p.check(res.server_signature);
  return res.token;
}

$("#login-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const user = $("#login-user").value.trim(), pass = $("#login-pass").value;
  const token = $("#login-token").value.trim();
  const btn = ev.target.querySelector("button[type=submit]");
  if (user) {
    if (!pass) return showLogin("请输入密码");
    btn.disabled = true;
    btn.textContent = "正在验证…";
    try {
      S.token = await scramLogin(user, pass);
      S.user = user;
    } catch (e) {
      return showLogin(e.status ? e.message : e.message.startsWith("Failed to fetch") ? "无法连接 Hub：" + e.message : e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = "登录";
    }
  } else if (token) {
    S.token = token;
    S.user = "令牌登录";
  } else {
    return showLogin("请输入账号和密码");
  }
  $("#login-pass").value = "";
  if (localStorage.getItem("fleet.user") !== S.user) await cacheClear();
  localStorage.setItem("fleet.token", S.token);
  localStorage.setItem("fleet.user", S.user);
  boot();
});

$("#btn-logout").onclick = async () => {
  try { await api("POST", "/v1/api/logout"); } catch {}
  S.token = "";
  localStorage.removeItem("fleet.token");
  await cacheClear(); // conversations stay on this device only while signed in
  S.hubId = "";
  showLogin();
};

function showApp() {
  $("#login").classList.add("hidden");
  $("#app").classList.remove("hidden");
  $("#who").textContent = S.user ? `已登录：${S.user}` : "";
  render();
}

// Boot from the local cache when there is one: the console appears at once
// (even with the hub unreachable) and then catches up with what changed.
async function boot() {
  if (!S.token) return showLogin();
  fetch("/healthz").then((r) => r.json()).then((h) => { S.hubVersion = h.version; if (S.view === "fleet") renderFleet(); }).catch(() => {});
  const cached = await restoreCache();
  if (cached) { showApp(); setConn("down"); $("#conn").textContent = "正在同步…"; }
  try {
    if (cached) {
      try { await catchUp(); } catch (e) { if (e.message !== "stale") throw e; await loadSnapshot(); }
    } else {
      await loadSnapshot();
    }
  } catch (e) {
    if (e.message === "unauthorized") return;
    if (!cached) return showLogin("无法连接 Hub：" + e.message);
    toast("暂时连不上 Hub，显示的是本地缓存");
  }
  showApp();
  connectStream();
}

boot();
