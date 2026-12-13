// agent-fleet console (V0.6). Talks only to the documented hub API
// (protocol.md §5): snapshot + change stream for state, REST for actions.
// Everything rendered from the hub is escaped with esc().
//
// Layout: toolbar filters · conversation list · conversation · features and
// details. No counts in navigation: state is shown with colour dots and
// pills, and the list itself is the answer to "what is going on".

const $ = (sel, root = document) => root.querySelector(sel);
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

const S = {
  token: localStorage.getItem("fleet.token") || "",
  user: localStorage.getItem("fleet.user") || "",
  nodes: new Map(), mgroups: new Map(), goals: new Map(), projects: new Map(),
  sessions: new Map(), approvals: new Map(),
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
  tools: "M14.7 6.3a4 4 0 0 0-5.4 5.4L4 17v3h3l5.3-5.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.8-.8-.8-2.8z",
  check: "M5 12.5l4.5 4.5L19 7",
};
const icon = (name) => `<svg class="i" viewBox="0 0 24 24" aria-hidden="true"><path d="${ICONS[name]}"/></svg>`;

// ---------------------------------------------------------------- labels
const STATE_LABEL = {
  pending: "排队中", starting: "启动中", running: "运行中", awaiting_approval: "待审批", awaiting_input: "待输入",
  idle: "已完成", failed: "失败", lost: "已中断", stopping: "停止中", stopped: "已停止",
};
const STATUS_TABS = [["all", "全部"], ["attention", "需要处理"], ["running", "进行中"], ["completed", "已完成"]];
const AGENT_LABEL = { claude_code: "Claude Code", codex: "Codex", zcode: "Zcode", deepseek_harness: "DeepSeek Harness", pty: "PTY", fake: "Fake（测试）" };
const attention = (st) =>
  st === "awaiting_approval" || st === "awaiting_input" ? "waiting"
  : st === "failed" || st === "lost" ? "error"
  : st === "idle" || st === "stopped" ? "completed" : "running";
const agentName = (k) => AGENT_LABEL[k] || k;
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
  if (!r.ok) throw new Error(data?.error?.message || `HTTP ${r.status}`);
  return data;
}

// ---------------------------------------------------------------- local cache
// The console keeps what it has seen in IndexedDB (V0.6): the entities with
// their change-feed cursor, and each opened conversation with its own
// cursor. A reload renders from the cache at once and then fetches only what
// changed since. The cache belongs to one user on one hub (hub_id) and is
// wiped on logout or when either differs: conversations can be sensitive.
const CACHE_VERSION = 1;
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
  }), 800);
}

// restoreCache fills S from IndexedDB; false when there is nothing usable.
async function restoreCache() {
  const c = await cacheGet("kv", "state");
  if (!c || c.v !== CACHE_VERSION || c.owner !== S.user || !c.hubId) return false;
  upsert(S.nodes, c.nodes); upsert(S.mgroups, c.mgroups); upsert(S.goals, c.goals);
  upsert(S.projects, c.projects); upsert(S.sessions, c.sessions); upsert(S.approvals, c.approvals);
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

async function loadSnapshot() {
  const snap = await api("GET", "/v1/api/snapshot");
  if (S.hubId && snap.hub_id !== S.hubId) await cacheClear(); // another or a reset hub
  upsert(S.nodes, snap.nodes); upsert(S.mgroups, snap.machine_groups); upsert(S.goals, snap.goal_groups);
  upsert(S.projects, snap.projects); upsert(S.sessions, snap.sessions); upsert(S.approvals, snap.approvals);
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

const ENTITY_MAP = { node: "nodes", machine_group: "mgroups", goal_group: "goals", project: "projects", session: "sessions" };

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
const machineAgents = (n) => (n?.agents || []).map((a) => agentName(a.kind)).join("、");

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
      ${dot}<span class="mn">${esc(name)}</span>${S.machine === id ? icon("check") : ""}${sub ? `<span class="msub">${esc(sub)}</span>` : ""}</button>`;
  const list = liveMachines().filter((n) => !q || `${n.name} ${n.hostname || ""}`.toLowerCase().includes(q));
  $("#machine-opts").innerHTML = (q ? "" : opt("", icon("node"), "全部机器", "显示所有机器上的对话"))
    + list.map((n) => opt(n.id, `<span class="sd ${n.presence === "online" ? "completed" : ""}"></span>`, n.name,
      [n.presence === "online" ? "在线" : "离线", n.admin_state === "cordoned" ? "已隔离" : "", machineAgents(n)].filter(Boolean).join(" · "))).join("")
    || `<div class="list-empty">没有匹配的机器</div>`;
}

// ---------------------------------------------------------------- list
function renderList() {
  const list = visible().filter(matches)
    .sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at));
  const startOfDay = new Date(); startOfDay.setHours(0, 0, 0, 0);
  const groups = [["需要处理", []], ["进行中", []], ["今天", []], ["更早", []]];
  for (const s of list) {
    const a = attention(s.state);
    if (a === "waiting" || a === "error") groups[0][1].push(s);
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
  const html = groups.filter(([, items]) => items.length)
    .map(([label, items]) => `<div class="group">${label}</div>${items.map(item).join("")}`).join("");
  $("#list").innerHTML = html || `<div class="list-empty">${S.sessions.size ? "没有符合筛选条件的对话" : "还没有对话<br>点击上方「新任务」开始"}</div>`;
}

// ---------------------------------------------------------------- main
function render() {
  renderMachineSwitch();
  renderFilters();
  renderList();
  renderRail();
  renderEmergency();
  if (S.view === "session") { renderConvoHead(); renderDock(); }
  if (S.view === "empty") renderEmpty();
  $("#btn-new").classList.toggle("on", S.view === "new");
  $("#app").classList.toggle("list-open", S.view === "empty");
}

function renderEmpty() {
  const m = S.nodes.get(S.machine);
  if (m) {
    $("#main").innerHTML = `<div class="empty">
      <h2>${esc(m.name)}</h2>
      <p>${m.presence === "online" ? "在线" : "离线，新会话会排队，机器上线后执行"}${machineAgents(m) ? ` · ${esc(machineAgents(m))}` : " · 未检测到智能体"}</p>
      <div class="buttons"><button class="primary" data-action="new" ${m.admin_state === "active" ? "" : "disabled"}>${icon("plus")}在这台机器上新建会话</button></div>
      ${m.admin_state === "cordoned" ? `<p class="muted">这台机器已隔离，不接收新会话。</p>` : ""}
    </div>`;
    return;
  }
  const online = [...S.nodes.values()].filter((n) => n.presence === "online").length;
  $("#main").innerHTML = `<div class="empty">
    <h2>${S.nodes.size ? "选择一个对话" : "欢迎使用 agent-fleet"}</h2>
    <p>${S.nodes.size
      ? `${online ? `${online} 台机器在线。` : "当前没有机器在线，派发的任务会排队等待。"}从左侧打开对话，或派发一个新任务。`
      : "先纳管一台机器：在右侧「纳管新机器」生成令牌，在目标机器上执行给出的命令。"}</p>
    <div class="buttons">
      <button class="primary" data-action="new">${icon("plus")}新任务</button>
      ${S.nodes.size ? "" : `<button data-admin="enroll">${icon("key")}纳管新机器</button>`}
    </div>
  </div>`;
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
  const st = s.state, managed = !isObserved(s);
  return {
    managed,
    interrupt: managed && ["running", "awaiting_approval", "awaiting_input"].includes(st),
    stop: managed && !["stopped", "stopping"].includes(st),
    resume: managed && st === "lost",
    send: managed && ["idle", "awaiting_input", "failed"].includes(st),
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
      <div class="sub">${statePill(s)}&nbsp; ${esc(sub.join(" · "))}</div></div>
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
  [/^(edit|write|multiedit|notebookedit|apply_patch|patch|create|str_replace)/i, "edit"],
  [/^(read|view|cat|open)/i, "read"],
  [/^(grep|glob|search|find|ls|list)/i, "search"],
  [/^(webfetch|websearch|fetch|browse|web)/i, "web"],
  [/^(task|agent)/i, "agent"],
  [/^(todowrite|todo|update_plan|plan)/i, "plan"],
];
const TOOL_WORDS = { cmd: ["运行了", "条命令"], edit: ["编辑了", "个文件"], read: ["查看了", "个文件"], search: ["搜索了", "次"], web: ["访问了", "个网页"], agent: ["启动了", "个子任务"], plan: ["更新了", "次计划"], other: ["调用了", "次工具"] };
const toolKind = (name) => (TOOL_KIND.find(([re]) => re.test(name || "")) || [null, "other"])[1];

function toolRun(tools) {
  const counts = {};
  for (const t of tools) counts[toolKind(t.tool)] = (counts[toolKind(t.tool)] || 0) + 1;
  const summary = Object.entries(counts).map(([k, n]) => `${TOOL_WORDS[k][0]} ${n} ${TOOL_WORDS[k][1]}`).join("，");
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
    html = turns.map((t) => {
      const msgs = (byTurn.get(t.id) || []).filter((m) => m.role !== "user");
      const lastText = [...msgs].reverse().find((m) => m.role === "assistant")?.text?.trim();
      const items = [];
      if (t.input) items.push({ role: "user", text: t.input, at: t.created_at || t.started_at });
      items.push(...msgs);
      // The turn summary is usually the final reply: show it only when it adds something.
      if (t.ended_at && t.summary && t.summary.trim() !== lastText) items.push({ role: "assistant", text: t.summary, at: t.ended_at });
      const outcome = t.outcome === "success" ? "" : t.outcome === "interrupted" ? "已中断" : t.outcome ? "出错" : "";
      const running = !t.ended_at && ["running", "starting", "awaiting_approval", "awaiting_input"].includes(s.state);
      return `${turns.length > 1 ? `<div class="turn-sep">第 ${t.index} 回合${outcome ? ` · ${outcome}` : ""}</div>` : ""}
        ${exchanges(items, s.agent_kind)}
        ${running ? `<div class="working"><span class="sd running"></span>${s.state === "awaiting_approval" ? "等待审批" : s.state === "awaiting_input" ? "等待输入" : "正在执行…"}</div>` : ""}
        ${!t.started_at ? `<div class="working"><span class="sd"></span>等待节点认领</div>` : ""}`;
    }).join("") || `<p class="notice">任务已派发，等待节点认领。</p>`;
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
  const hint = blocked ? "急停已启用，暂停追加指令" : c.send ? "⌘/Ctrl + Enter 发送 · 节点离线时排队" : "当前状态不能追加指令";
  el.innerHTML = approvals + `<div class="composer">
      <textarea id="followup" rows="2" placeholder="${c.send ? "继续这个任务…" : esc(STATE_LABEL[s.state] || "")}" ${c.send && !blocked ? "" : "disabled"}></textarea>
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
      ["项目", projectName(s.project_id)],
      ["目录", s.workdir, true],
      goal && ["目标组", goal],
      s.usage && ["用量", `${s.usage.input_tokens} 入 / ${s.usage.output_tokens} 出${s.usage.cost_usd ? ` · $${s.usage.cost_usd.toFixed(4)}` : ""}`],
      g && ["Git", [g.branch || "?", g.dirty_files?.length ? `${g.dirty_files.length} 个改动` : "", g.insertions || g.deletions ? `+${g.insertions}/−${g.deletions}` : "", g.ahead ? `领先 ${g.ahead}` : "", g.behind ? `落后 ${g.behind}` : ""].filter(Boolean).join(" · ")],
      s.native_session_id && ["会话 ID", s.native_session_id, true],
      ["更新", new Date(s.updated_at).toLocaleString()],
    ].filter(Boolean);
    html += `<section><h3>详情</h3><div class="card"><dl class="kv">${rows.map(([k, v, mono]) =>
      `<dt>${k}</dt><dd class="${mono ? "mono" : ""}">${esc(v)}</dd>`).join("")}</dl></div></section>`;
    const plan = [...(streamData.events || [])].reverse().find((ev) => ev.kind === "plan.update");
    if (plan) {
      html += `<section><h3>进度</h3><div class="card"><ul class="plan">${plan.body.items.map((i) =>
        `<li class="${esc(i.status)}">${esc(i.text)}</li>`).join("")}</ul></div></section>`;
    }
    const batch = s.dispatch_id ? [...S.sessions.values()].filter((x) => x.dispatch_id === s.dispatch_id).length : 0;
    if (batch > 1) {
      html += `<section><h3>同批任务</h3><div class="features"><button class="feature danger" data-action="stop-dispatch" data-id="${esc(s.dispatch_id)}">${icon("batch")}停止整批（${batch} 个会话）</button></div></section>`;
    }
  } else if (S.nodes.get(S.machine)) {
    const n = S.nodes.get(S.machine);
    const rows = [
      ["状态", `${n.presence === "online" ? "在线" : "离线"} · ${{ active: "正常", cordoned: "已隔离" }[n.admin_state] || n.admin_state}`],
      ["系统", `${n.os}/${n.arch}`],
      ["智能体", (n.agents || []).map((a) => `${agentName(a.kind)} ${a.version || ""}`.trim()).join("、") || "未检测到"],
      ["Daemon", n.daemon_version, true],
      n.last_seen_at && ["最近在线", new Date(n.last_seen_at).toLocaleString()],
    ].filter(Boolean);
    html += `<section><h3>这台机器</h3><div class="card"><dl class="kv">${rows.map(([k, v, mono]) =>
      `<dt>${k}</dt><dd class="${mono ? "mono" : ""}">${esc(v)}</dd>`).join("")}</dl></div></section>`;
  } else {
    const online = [...S.nodes.values()].filter((n) => n.presence === "online" && n.admin_state !== "revoked");
    html += `<section><h3>在线机器</h3>${online.length
      ? `<div class="machines">${online.map((n) => `<button class="machine feature" data-pick="${n.id}" title="切换到这台机器">
          <span class="sd"></span><span>${esc(n.name)}</span><span class="a">${esc((n.agents || []).map((a) => agentName(a.kind)).join("、") || "未检测到智能体")}</span></button>`).join("")}</div>`
      : `<p class="rail-note">暂无在线机器</p>`}</section>`;
  }
  $("#rail").innerHTML = html;
}

// ---------------------------------------------------------------- new task
function openNewTask(multi = false) {
  if (S.machine && !multi && S.nodes.get(S.machine)) return openMachineTask(S.nodes.get(S.machine));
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
        <option value="full_auto">全自动直跑</option><option value="gated">关键节点暂停审批</option></select></label>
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

// openMachineTask starts a session on one chosen machine (V0.6). The
// working directory is a project already checked out there, a directory an
// earlier session on that machine used, or a path typed in; the last two are
// registered as a project on submit. Only agents detected on the machine
// are offered.
const normPath = (p) => String(p || "").replace(/\\/g, "/").replace(/\/+$/, "").toLowerCase();
const baseName = (p) => String(p || "").replace(/[\\/]+$/, "").split(/[\\/]/).pop() || "project";

function openMachineTask(n) {
  S.view = "new";
  S.selected = null;
  const known = [];
  for (const p of S.projects.values()) for (const l of p.locations || []) if (l.node_id === n.id) known.push([p, l.path]);
  const knownPaths = new Set(known.map(([, path]) => normPath(path)));
  const seen = new Map();
  for (const s of [...S.sessions.values()].sort((a, b) => new Date(b.updated_at) - new Date(a.updated_at))) {
    if (s.node_id !== n.id || !s.workdir || knownPaths.has(normPath(s.workdir)) || seen.has(normPath(s.workdir))) continue;
    seen.set(normPath(s.workdir), s.workdir);
  }
  const agents = (n.agents || []).map((a) => a.kind);
  const blocked = n.admin_state !== "active" ? "这台机器已隔离，不接收新会话。" : !agents.length ? "这台机器上没有检测到可用的智能体（需要先在机器上安装并登录 Claude Code 或 Codex）。" : "";
  $("#main").innerHTML = `<div class="newtask"><form class="newtask-inner" id="machine-form">
    <h2>新会话</h2>
    <p class="lede"><span class="sd ${n.presence === "online" ? "completed" : ""}" style="display:inline-block;vertical-align:1px"></span>
      ${esc(n.name)} · ${n.presence === "online" ? "在线，立即开始" : "离线，上线后自动开始"}
      · <a href="#" data-action="multi-task">改为多台机器派发</a></p>
    <div class="composer"><textarea name="instruction" required placeholder="要在这台机器上做什么？"></textarea></div>
    <div class="opts">
      <label class="field">工作目录<select name="dir" required>
        ${known.map(([p, path]) => `<option value="p:${esc(p.id)}" ${S.filter.project === p.id ? "selected" : ""}>${esc(p.name)} — ${esc(path)}</option>`).join("")}
        ${seen.size ? `<optgroup label="这台机器上用过的目录（选中后登记为项目）">${[...seen.values()].map((d) => `<option value="d:${esc(d)}">${esc(d)}</option>`).join("")}</optgroup>` : ""}
        <option value="new" ${known.length || seen.size ? "" : "selected"}>输入新目录…</option></select></label>
      <label class="field">智能体<select name="agent" ${agents.length ? "" : "disabled"}>${agents.map((a) =>
        `<option value="${esc(a)}" ${S.filter.agent === a ? "selected" : ""}>${esc(agentName(a))}</option>`).join("") || `<option>未检测到</option>`}</select></label>
    </div>
    <div class="opts" id="newdir" ${known.length || seen.size ? "hidden" : ""}>
      <label class="field">目录（这台机器上的绝对路径）<input name="path" placeholder="${n.os === "windows" ? "C:\\src\\app" : "/home/me/src/app"}" spellcheck="false"></label>
      <label class="field">项目名称（可选，默认取目录名）<input name="pname"></label>
    </div>
    <div class="opts">
      <label class="field">自治档位<select name="autonomy"><option value="">继承（会话 › 目标组 › 项目 › 默认）</option>
        <option value="full_auto">全自动直跑</option><option value="gated">关键节点暂停审批</option></select></label>
      <label class="field">目标组<select name="goal"><option value="">不归入目标组</option>${[...S.goals.values()].map((g) =>
        `<option value="${g.id}" ${S.filter.goal === g.id ? "selected" : ""}>${esc(g.name)}</option>`).join("")}</select></label>
    </div>
    <div class="form-foot"><p id="dispatch-msg" class="error">${esc(blocked)}</p>
      <button type="button" class="quiet" data-action="close">取消</button>
      <button class="primary" id="dispatch-submit" ${blocked ? "disabled" : ""}>开始</button></div>
  </form></div>`;
  render();
  const form = $("#machine-form");
  form.querySelector("textarea").focus();
  form.elements.dir.addEventListener("change", () => { $("#newdir").hidden = form.elements.dir.value !== "new"; });
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (S.emergency?.engaged) { $("#dispatch-msg").textContent = "急停已启用，解除后才能派发。"; return; }
    const f = new FormData(form);
    const msg = $("#dispatch-msg");
    msg.textContent = "";
    $("#dispatch-submit").disabled = true;
    try {
      let projectId = "";
      const dir = f.get("dir");
      if (dir.startsWith("p:")) projectId = dir.slice(2);
      else {
        const path = (dir === "new" ? f.get("path") : dir.slice(2)).trim();
        if (!path) throw new Error("请填写这台机器上的目录");
        const existing = [...S.projects.values()].find((p) => (p.locations || []).some((l) => l.node_id === n.id && normPath(l.path) === normPath(path)));
        projectId = existing?.id || (await api("POST", "/v1/api/projects", {
          name: (dir === "new" && f.get("pname").trim()) || baseName(path), locations: [{ node_id: n.id, path }],
        }, { "Idempotency-Key": uuid() })).id;
      }
      const r = await api("POST", "/v1/api/dispatches", {
        instruction: f.get("instruction"), autonomy: f.get("autonomy") || undefined, goal_group_id: f.get("goal") || undefined,
        target: { agent_kind: f.get("agent"), project_id: projectId, node_ids: [n.id] },
      }, { "Idempotency-Key": uuid() });
      if (!r.sessions.length) throw new Error(r.skipped?.[0]?.reason ? `这台机器不能执行：${r.skipped[0].reason}` : "没有创建会话");
      toast(n.presence === "online" ? "会话已开始" : "已排队，机器上线后开始");
      openSession(r.sessions[0].id);
    } catch (e) {
      msg.textContent = e.message;
      $("#dispatch-submit").disabled = false;
    }
  });
}

function renderPreview(p) {
  const online = p.targets.filter((t) => t.presence === "online").length;
  const auto = p.autonomy === "full_auto" ? "全自动直跑" : "关键节点暂停审批";
  $("#dispatch-preview").innerHTML = `<div class="preview">
    <div><b>将创建 ${p.targets.length} 个会话</b> <span class="muted">· ${online} 台在线立即执行 · ${p.targets.length - online} 台离线排队 · ${auto}</span></div>
    <ul>${p.targets.map((t) => `<li>${esc(t.node_name)} <span class="muted">${t.presence === "online" ? "在线" : "离线排队"} · <span class="mono">${esc(t.workdir)}</span></span></li>`).join("")}</ul>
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
const ADMIN_TABS = { nodes: "节点", mgroups: "机器组", goals: "目标组", projects: "项目", enroll: "纳管新机器" };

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

function adminBody() {
  switch (adminTab) {
    case "nodes":
      return `<table><tr><th>节点</th><th>系统</th><th>状态</th><th>智能体</th><th>版本</th><th></th></tr>
        ${[...S.nodes.values()].filter((n) => n.admin_state !== "revoked").map((n) => `<tr>
          <td><span class="dot ${n.presence}"></span>${esc(n.name)}<div class="mono">${esc(n.id)}</div></td>
          <td>${esc(n.os)}/${esc(n.arch)}</td>
          <td>${n.presence === "online" ? "在线" : "离线"} · ${{ active: "正常", cordoned: "已隔离", revoked: "已吊销" }[n.admin_state]}</td>
          <td>${(n.agents || []).map((a) => `${esc(agentName(a.kind))} <span class="muted">${esc(a.version)}</span>`).join("<br>") || "—"}</td>
          <td class="mono">${esc(n.daemon_version)}</td>
          <td style="white-space:nowrap">${n.admin_state === "active" ? `<button class="quiet" data-action="node-admin" data-id="${n.id}" data-to="cordoned">隔离</button>` : ""}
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
      return `<form data-form="enroll"><h4>生成一次性纳管令牌</h4>
          <p class="muted" style="margin:0;font-size:13px">令牌默认 1 小时有效。在要管理的机器上执行生成的命令即可接入。</p>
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
        const r = await api("POST", "/v1/api/enroll-tokens", { machine_group_ids: f.getAll("mgrp") });
        $("#enroll-out").innerHTML = `<div style="display:grid;gap:8px"><h4>令牌只显示一次，${esc(new Date(r.expires_at).toLocaleString())} 前有效</h4>
          ${Object.entries(r.install_command).map(([os, cmd]) => `<label class="field">${esc(os)}<div class="copybox">${esc(cmd)}</div></label>`).join("")}</div>`;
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
  const t = ev.target.closest("[data-action],[data-status],[data-session],[data-tab],[data-admin],[data-pick]");
  if (!t) return;
  if (t.dataset.pick !== undefined) return setMachine(t.dataset.pick);
  if (t.dataset.status) { S.filter.status = t.dataset.status; return render(); }
  if (t.dataset.session) return openSession(t.dataset.session);
  if (t.dataset.tab) return openAdmin(t.dataset.tab);
  if (t.dataset.admin) return openAdmin(t.dataset.admin);
  switch (t.dataset.action) {
    case "clear-filter":
      Object.assign(S.filter, { origin: "", node: "", agent: "", project: "", goal: "", mgrp: "" });
      return render();
    case "new": return openNewTask();
    case "multi-task": ev.preventDefault(); return openNewTask(true);
    case "close": return closeSession();
    case "interrupt": case "stop": case "resume": return sessionAction(t.dataset.action);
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
document.addEventListener("change", (ev) => {
  const k = ev.target.dataset?.filter;
  if (k) { S.filter[k] = ev.target.value; render(); }
});
document.addEventListener("submit", (ev) => {
  if (ev.target.dataset.form) { ev.preventDefault(); submitAdminForm(ev.target); }
});
document.addEventListener("input", (ev) => {
  if (ev.target.id === "search") { S.filter.q = ev.target.value.trim().toLowerCase(); renderList(); }
  if (ev.target.id === "machine-q") renderMachineOptions(ev.target.value.trim().toLowerCase());
  if (ev.target.matches(".composer textarea")) { // grow with the text, up to the CSS max-height
    ev.target.style.height = "auto";
    ev.target.style.height = ev.target.scrollHeight + "px";
  }
});
document.addEventListener("keydown", (ev) => {
  if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey)) {
    if (ev.target.id === "followup") { ev.preventDefault(); sendFollowUp(); }
    else if (ev.target.closest("#dispatch-form, #machine-form")) { ev.preventDefault(); ev.target.closest("form").requestSubmit(); }
  }
  if (ev.key === "k" && (ev.ctrlKey || ev.metaKey)) { ev.preventDefault(); $("#search").focus(); }
  if (ev.key === "Escape" && !$("#machine-pop").classList.contains("hidden")) { closeMachinePicker(); $("#machine-btn").focus(); return; }
  if (ev.key === "Enter" && ev.target.id === "machine-q") { ev.preventDefault(); $("#machine-opts .mopt")?.click(); return; }
  if (ev.key === "Escape" && !document.querySelector("dialog[open]") && S.view !== "empty" && !ev.target.closest("input,textarea")) closeSession();
});
$("#btn-new").innerHTML = `${icon("plus")}新任务`;
$("#btn-new").onclick = () => openNewTask();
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
async function scramLogin(user, pass) {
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
  const res = await postJSON("/v1/api/login", { username: user, challenge_id: ch.challenge_id, client_proof: b64(proof) });
  if (res.server_signature !== b64(await hmacSHA256(serverKey, authMessage))) throw new Error("服务端身份校验失败，已中止登录");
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
