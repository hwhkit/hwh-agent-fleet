// agent-fleet console (M1). Talks only to the documented hub API
// (protocol.md §5): snapshot + change stream for state, REST for actions.
// Everything rendered from the hub is escaped with esc().

const $ = (sel, root = document) => root.querySelector(sel);
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

const S = {
  token: localStorage.getItem("fleet.token") || "",
  nodes: new Map(), mgroups: new Map(), goals: new Map(), projects: new Map(),
  sessions: new Map(), approvals: new Map(),
  cursor: 0, ws: null, wsRetry: 0,
  filter: {}, selected: null,
};

// ---------------------------------------------------------------- labels
const STATE_LABEL = {
  pending: "排队中", starting: "启动中", running: "运行中", awaiting_approval: "待审批", awaiting_input: "待输入",
  idle: "已完成", failed: "失败", lost: "已中断", stopping: "停止中", stopped: "已停止",
};
const BUCKETS = [
  { key: "waiting", label: "待处理", color: "var(--waiting)" },
  { key: "error", label: "异常", color: "var(--error)" },
  { key: "completed", label: "已完成", color: "var(--done)" },
  { key: "running", label: "进行中", color: "var(--running)" },
];
const AGENT_LABEL = { claude_code: "Claude Code", codex: "Codex", zcode: "Zcode", deepseek_harness: "DeepSeek Harness", pty: "PTY", fake: "Fake（测试）" };
const attention = (st) =>
  st === "awaiting_approval" || st === "awaiting_input" ? "waiting"
  : st === "failed" || st === "lost" ? "error"
  : st === "idle" || st === "stopped" ? "completed" : "running";
const agentName = (k) => AGENT_LABEL[k] || k;
const nodeName = (id) => S.nodes.get(id)?.name || id?.slice(-6) || "?";
const projectName = (id) => S.projects.get(id)?.name || "?";
const ago = (t) => {
  const s = Math.max(0, (Date.now() - new Date(t)) / 1000);
  if (s < 60) return "刚刚";
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小时前`;
  return `${Math.floor(s / 86400)} 天前`;
};
const uuid = () => crypto.randomUUID ? crypto.randomUUID() : String(Math.random()).slice(2);

function toast(msg) {
  const el = document.createElement("div");
  el.className = "toast";
  el.textContent = msg;
  document.body.append(el);
  setTimeout(() => el.remove(), 3200);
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
  if (r.status === 401) { showLogin("令牌无效或已失效"); throw new Error("unauthorized"); }
  if (!r.ok) throw new Error(data?.error?.message || `HTTP ${r.status}`);
  return data;
}

// ---------------------------------------------------------------- sync
function upsert(map, list) { map.clear(); for (const x of list || []) map.set(x.id, x); }

async function loadSnapshot() {
  const snap = await api("GET", "/v1/api/snapshot");
  upsert(S.nodes, snap.nodes); upsert(S.mgroups, snap.machine_groups); upsert(S.goals, snap.goal_groups);
  upsert(S.projects, snap.projects); upsert(S.sessions, snap.sessions); upsert(S.approvals, snap.approvals);
  S.emergency = snap.emergency;
  S.cursor = snap.hub_seq;
  renderEmergency();
}

const ENTITY_MAP = { node: "nodes", machine_group: "mgroups", goal_group: "goals", project: "projects", session: "sessions" };

function applyChanges(resp) {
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
      renderEmergency();
    }
    if (S.selected && (c.entity_id === S.selected || c.data?.session_id === S.selected)) touchedSelected = true;
  }
  render();
  if (touchedSelected) refreshDrawerSoon();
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
  el.title = state === "live" ? `实时同步中（游标 ${S.cursor}）` : "同步断开，正在重连…";
}

// ---------------------------------------------------------------- filters
const RECENT_OBSERVED_MS = 24 * 3600 * 1000;

function matches(s) {
  const f = S.filter;
  if (f.goal && s.goal_group_id !== f.goal) return false;
  if (f.mgrp && !(S.mgroups.get(f.mgrp)?.node_ids || []).includes(s.node_id)) return false;
  if (f.node && s.node_id !== f.node) return false;
  if (f.agent && s.agent_kind !== f.agent) return false;
  if (f.project && s.project_id !== f.project) return false;
  // Observed sessions: all of them under "来源 → 本机观测"; otherwise only
  // those active in the last day, so a node with hundreds of local
  // transcripts does not flood the board.
  const observed = s.origin === "observed";
  if (f.origin === "observed") return observed;
  if (f.origin === "managed") return !observed;
  return !observed || Date.now() - new Date(s.updated_at) < RECENT_OBSERVED_MS;
}

const visible = () => [...S.sessions.values()].filter((s) => !(s.state === "stopped" && !s.unread));

function renderSidebar() {
  const sessions = visible();
  const count = (pred) => sessions.filter(pred).length;
  const facet = (key, id, label, n, extra = "") =>
    `<div class="facet ${S.filter[key] === id ? "on" : ""}" data-facet="${key}" data-id="${esc(id)}">${extra}<span>${esc(label)}</span><span class="n">${n}</span></div>`;
  const agents = new Set([...S.sessions.values()].map((s) => s.agent_kind));
  for (const n of S.nodes.values()) for (const a of n.agents || []) agents.add(a.kind);
  const active = Object.values(S.filter).some(Boolean);
  $("#sidebar").innerHTML = `
    ${active ? `<button class="clear" data-action="clear-filter">清除筛选</button>` : ""}
    <h3>目标组</h3>
    ${[...S.goals.values()].map((g) => facet("goal", g.id, g.name, count((s) => s.goal_group_id === g.id))).join("") || `<div class="facet muted">暂无</div>`}
    <h3>机器组</h3>
    ${[...S.mgroups.values()].map((g) => facet("mgrp", g.id, g.name, count((s) => g.node_ids.includes(s.node_id)))).join("") || `<div class="facet muted">暂无</div>`}
    <h3>节点</h3>
    ${[...S.nodes.values()].filter((n) => n.admin_state !== "revoked").map((n) => facet("node", n.id, n.name, count((s) => s.node_id === n.id),
      `<span class="dot ${n.presence}" title="${n.presence === "online" ? "在线" : "离线"}"></span>`)).join("") || `<div class="facet muted">尚未纳管节点</div>`}
    <h3>智能体</h3>
    ${[...agents].sort().map((a) => facet("agent", a, agentName(a), count((s) => s.agent_kind === a))).join("") || `<div class="facet muted">暂无</div>`}
    <h3>项目</h3>
    ${[...S.projects.values()].map((p) => facet("project", p.id, p.name, count((s) => s.project_id === p.id))).join("") || `<div class="facet muted">暂无</div>`}
    <h3>来源</h3>
    ${facet("origin", "managed", "托管任务", count((s) => s.origin !== "observed"))}
    ${facet("origin", "observed", "本机观测（只读）", count((s) => s.origin === "observed"))}
  `;
}

function card(s) {
  const b = attention(s.state);
  return `<div class="card ${S.selected === s.id ? "sel" : ""}" data-session="${s.id}">
    ${s.unread ? `<span class="unread" title="有新结果"></span>` : ""}
    <div class="title">${esc(s.title || "(无标题)")}</div>
    <div class="meta">${esc(nodeName(s.node_id))} · ${esc(agentName(s.agent_kind))} · ${esc(projectName(s.project_id))}</div>
    <div class="meta"><span class="badge b-${b}">${esc(STATE_LABEL[s.state] || s.state)}</span>${s.origin === "observed" ? ` <span class="badge b-observed" title="节点上已有的会话，只读">本机观测</span>` : ""} ${esc(ago(s.updated_at))}${gitBrief(s.git_summary)}</div>
    ${s.summary ? `<div class="summary">${esc(s.summary)}</div>` : ""}
  </div>`;
}

// One-line git state for cards: branch, change counts, ahead/behind.
function gitBrief(g) {
  if (!g) return "";
  const dirty = g.dirty_files?.length || 0;
  const parts = [`⎇ ${esc(g.branch || "?")}`];
  if (dirty) parts.push(`${dirty} 个改动`);
  if (g.insertions || g.deletions) parts.push(`+${g.insertions}/−${g.deletions}`);
  if (g.ahead) parts.push(`↑${g.ahead}`);
  if (g.behind) parts.push(`↓${g.behind}`);
  return ` <span class="git">${parts.join(" · ")}</span>`;
}

function renderBoard() {
  const list = visible().filter(matches);
  const cols = Object.fromEntries(BUCKETS.map((b) => [b.key, []]));
  for (const s of list) cols[attention(s.state)].push(s);
  for (const k in cols) cols[k].sort((a, b) => (b.unread - a.unread) || (new Date(b.updated_at) - new Date(a.updated_at)));
  $("#board").innerHTML = BUCKETS.map((b) => `
    <section class="col">
      <div class="col-head"><span class="bar" style="background:${b.color}"></span>${b.label}<span class="n">${cols[b.key].length}</span></div>
      ${cols[b.key].map(card).join("") || `<div class="empty">没有会话</div>`}
    </section>`).join("");
  $("#counts").innerHTML = BUCKETS.slice(0, 2).map((b) =>
    cols[b.key].length ? `<span class="badge b-${b.key}">${b.label} ${cols[b.key].length}</span>` : "").join("");
}

function render() {
  renderSidebar();
  renderBoard();
  if (S.selected) renderDrawerHead();
}

// ---------------------------------------------------------------- drawer
let drawerData = { turns: [], events: [], transcript: null };
let refreshTimer = null;
const refreshDrawerSoon = () => { clearTimeout(refreshTimer); refreshTimer = setTimeout(loadDrawer, 250); };

async function openSession(id) {
  S.selected = id;
  drawerData = { turns: [], events: [], transcript: null };
  $("#drawer").classList.remove("hidden");
  render();
  $("#drawer").innerHTML = `<div class="drawer-head" id="dh"></div><div class="drawer-body" id="db"><p class="muted">加载中…</p></div><div class="drawer-foot" id="df"></div>`;
  renderDrawerHead();
  await loadDrawer();
  const s = S.sessions.get(id);
  if (s?.unread) api("POST", `/v1/api/sessions/${id}/read`).catch(() => {});
}

function closeDrawer() {
  S.selected = null;
  $("#drawer").classList.add("hidden");
  render();
}

async function loadDrawer() {
  const id = S.selected;
  if (!id) return;
  try {
    if (S.sessions.get(id)?.origin === "observed") {
      // First load: the newest lines. Afterwards only what was appended.
      const prev = drawerData.transcript;
      const after = prev?.length ? prev[prev.length - 1].offset : -1;
      const t = await api("GET", `/v1/api/sessions/${id}/transcript?limit=2000&after=${after}`);
      if (S.selected !== id) return;
      if (prev && !t.length) return;
      drawerData = { turns: [], events: [], transcript: (prev || []).concat(t).slice(-2000) };
      return renderDrawerBody();
    }
    const [turns, events] = await Promise.all([
      api("GET", `/v1/api/sessions/${id}/turns`),
      api("GET", `/v1/api/sessions/${id}/messages?limit=1000`),
    ]);
    if (S.selected !== id) return;
    drawerData = { turns, events };
    renderDrawerBody();
  } catch (e) { $("#db").innerHTML = `<p class="error">${esc(e.message)}</p>`; }
}

function renderDrawerHead() {
  const s = S.sessions.get(S.selected);
  if (!s || !$("#dh")) return;
  const st = s.state;
  const managed = s.origin !== "observed"; // observed sessions are read-only
  const can = {
    interrupt: managed && ["running", "awaiting_approval", "awaiting_input"].includes(st),
    stop: managed && !["stopped", "stopping"].includes(st),
    resume: managed && st === "lost",
    send: managed && ["idle", "awaiting_input", "failed"].includes(st),
  };
  const g = s.git_summary;
  const goal = s.goal_group_id ? S.goals.get(s.goal_group_id)?.name : "—";
  const batch = s.dispatch_id ? [...S.sessions.values()].filter((x) => x.dispatch_id === s.dispatch_id).length : 0;
  $("#dh").innerHTML = `
    <div class="row"><h2>${esc(s.title)}</h2><span class="badge b-${attention(st)}">${esc(STATE_LABEL[st] || st)}</span><button data-action="close-drawer" title="关闭">✕</button></div>
    <dl class="kv">
      <dt>节点</dt><dd>${esc(nodeName(s.node_id))} <span class="muted">${S.nodes.get(s.node_id)?.presence === "online" ? "在线" : "离线"}</span></dd>
      <dt>智能体</dt><dd>${esc(agentName(s.agent_kind))} · ${s.autonomy === "full_auto" ? "全自动" : "关键节点审批"}</dd>
      <dt>项目</dt><dd>${esc(projectName(s.project_id))} <span class="mono muted">${esc(s.workdir)}</span></dd>
      <dt>目标组</dt><dd>${esc(goal)}</dd>
      ${s.usage ? `<dt>用量</dt><dd>${s.usage.input_tokens} in / ${s.usage.output_tokens} out${s.usage.cost_usd ? ` · $${s.usage.cost_usd.toFixed(4)}` : ""}</dd>` : ""}
      ${s.native_session_id ? `<dt>原生会话</dt><dd class="mono">${esc(s.native_session_id)}</dd>` : ""}
      ${g ? `<dt>Git</dt><dd>${gitBrief(g)} <span class="mono muted">${esc(g.head || "")}</span>${g.dirty_files?.length ? `<details><summary class="muted">改动文件</summary><div class="mono">${g.dirty_files.map(esc).join("<br>")}</div></details>` : ""}</dd>` : ""}
      ${managed ? "" : `<dt>来源</dt><dd>节点上已有的会话（只读观测，不会被 agent-fleet 改动）</dd>`}
    </dl>
    <div class="actions">
      <button data-action="interrupt" ${can.interrupt ? "" : "disabled"}>中断当前回合</button>
      <button data-action="resume" ${can.resume ? "" : "disabled"}>恢复</button>
      <button data-action="stop" class="danger" ${can.stop ? "" : "disabled"}>停止会话</button>
      ${batch > 1 ? `<button data-action="stop-dispatch" data-id="${esc(s.dispatch_id)}" class="danger" title="停止同一次派发的 ${batch} 个会话">停止整批（${batch}）</button>` : ""}
    </div>`;
  const pending = [...S.approvals.values()].filter((a) => a.session_id === s.id);
  $("#df").innerHTML = `
    ${pending.map((a) => `<div class="approval"><b>${esc(a.tool)}</b> 请求执行：${esc(a.summary)}
      ${a.detail ? `<div class="mono muted">${esc(a.detail)}</div>` : ""}
      <div class="actions"><button class="primary" data-action="approve" data-id="${a.id}">批准</button><button class="danger" data-action="deny" data-id="${a.id}">拒绝</button></div></div>`).join("")}
    <textarea id="followup" placeholder="${can.send ? "追加指令…（Ctrl+Enter 发送）" : managed ? "当前状态不能追加指令" : "观测到的会话是只读的"}" ${can.send ? "" : "disabled"}></textarea>
    <div class="actions" style="justify-content:flex-end"><button class="primary" data-action="send" ${can.send ? "" : "disabled"}>发送</button></div>`;
}

function renderTranscript(list) {
  if (!list.length) return `<p class="muted">还没有同步到对话内容（节点每 15 秒扫描一次）。</p>`;
  const body = list.map((m) => m.role === "tool"
    ? `<div class="msg tool"><b>${esc(m.tool)}</b> ${esc(m.text)}</div>`
    : `<div class="msg ${m.role === "user" ? "user" : ""}">${esc(m.text)}${m.at ? ` <span class="muted when">${esc(ago(m.at))}</span>` : ""}</div>`).join("");
  return `<div class="section-title">对话记录（${list.length} 条，只读）</div><div class="turn">${body}</div>`;
}

function renderDrawerBody() {
  if (drawerData.transcript) {
    const db = $("#db");
    const atBottom = db.scrollHeight - db.scrollTop - db.clientHeight < 40;
    db.innerHTML = renderTranscript(drawerData.transcript);
    if (atBottom) db.scrollTop = db.scrollHeight;
    return;
  }
  const { turns, events } = drawerData;
  const plan = [...events].reverse().find((e) => e.kind === "plan.update");
  const byTurn = new Map();
  for (const e of events) {
    if (e.kind !== "session.message") continue;
    const t = e.body.turn_id || "";
    if (!byTurn.has(t)) byTurn.set(t, []);
    byTurn.get(t).push(e.body);
  }
  const planHtml = plan ? `<div class="section-title">结构化进度</div><ul class="plan">${plan.body.items.map((i) =>
    `<li class="${i.status}">${i.status === "done" ? "☑" : i.status === "in_progress" ? "▶" : "☐"} ${esc(i.text)}</li>`).join("")}</ul>` : "";
  const msg = (m) => m.role === "tool"
    ? `<div class="msg tool"><b>${esc(m.tool)}</b> ${esc(m.text)}</div>`
    : m.role === "user" ? "" : `<div class="msg">${esc(m.text)}${m.truncated ? " <span class=muted>…（已截断）</span>" : ""}</div>`;
  const turnHtml = turns.map((t) => `
    <div class="turn">
      <div class="turn-head">第 ${t.index} 回合 · ${t.started_at ? ago(t.started_at) : "等待节点认领"}${t.outcome ? ` · ${t.outcome === "success" ? "成功" : t.outcome === "interrupted" ? "已中断" : "出错"}` : ""}</div>
      ${t.input ? `<div class="msg user">${esc(t.input)}</div>` : ""}
      ${(byTurn.get(t.id) || []).map(msg).join("")}
      ${t.ended_at && t.summary ? `<div class="section-title">结果</div><div class="result">${esc(t.summary)}</div>` : ""}
    </div>`).join("");
  $("#db").innerHTML = planHtml + `<div class="section-title">回合记录</div>` + (turnHtml || `<p class="muted">暂无</p>`);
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
  const text = box.value.trim();
  if (!text) return;
  try {
    await api("POST", `/v1/api/sessions/${S.selected}/messages`, { text }, { "Idempotency-Key": uuid() });
    box.value = "";
    toast("指令已排队，节点在线后立即执行");
    refreshDrawerSoon();
  } catch (e) { toast("发送失败：" + e.message); }
}

async function decide(id, decision) {
  try {
    await api("POST", `/v1/api/approvals/${id}/decision`, { decision });
    S.approvals.delete(id);
    renderDrawerHead();
  } catch (e) { toast("审批失败：" + e.message); }
}

// ---------------------------------------------------------------- dispatch
function openDispatch() {
  const dlg = $("#dlg-dispatch");
  const agents = new Set(["claude_code", "codex"]);
  for (const n of S.nodes.values()) for (const a of n.agents || []) agents.add(a.kind);
  const checks = (items, name) => `<div class="checks">${items.map(([id, label]) =>
    `<label><input type="checkbox" name="${name}" value="${esc(id)}" ${S.filter[name === "mgrp" ? "mgrp" : "node"] === id ? "checked" : ""}>${esc(label)}</label>`).join("") || `<span class="muted">暂无</span>`}</div>`;
  dlg.innerHTML = `<form method="dialog" id="dispatch-form">
    <div class="dlg-head"><h2>派发任务</h2></div>
    <div class="dlg-body">
      <label>指令</label><textarea name="instruction" required placeholder="例如：修复 CI 中失败的单元测试，并总结改动"></textarea>
      <div class="grid2">
        <div><label>项目</label><select name="project" required>${[...S.projects.values()].map((p) =>
          `<option value="${p.id}" ${S.filter.project === p.id ? "selected" : ""}>${esc(p.name)}（${p.locations.length} 个检出位置）</option>`).join("")}</select></div>
        <div><label>智能体</label><select name="agent">${[...agents].map((a) =>
          `<option value="${a}" ${S.filter.agent === a ? "selected" : ""}>${esc(agentName(a))}</option>`).join("")}</select></div>
        <div><label>目标组（可选）</label><select name="goal"><option value="">—</option>${[...S.goals.values()].map((g) =>
          `<option value="${g.id}" ${S.filter.goal === g.id ? "selected" : ""}>${esc(g.name)}</option>`).join("")}</select></div>
        <div><label>自治档位</label><select name="autonomy"><option value="">继承（会话 &gt; 目标组 &gt; 项目 &gt; 默认）</option>
          <option value="full_auto">全自动直跑</option><option value="gated">关键节点暂停审批</option></select></div>
      </div>
      <label>目标机器组（并集；与节点同时选择时取交集）</label>${checks([...S.mgroups.values()].map((g) => [g.id, g.name]), "mgrp")}
      <label>目标节点</label>${checks([...S.nodes.values()].map((n) => [n.id, `${n.name}${n.presence === "online" ? "" : "（离线，将排队）"}`]), "node")}
      <label>离线排队有效期（小时，留空为一直等待）</label><input name="ttl" type="number" min="1" step="1">
      <div id="dispatch-preview"></div>
      <p id="dispatch-msg" class="error"></p>
    </div>
    <div class="dlg-foot"><button value="cancel" formnovalidate>取消</button><button class="primary" id="dispatch-submit" value="ok">预览目标</button></div>
  </form>`;
  if (!S.projects.size) $("#dispatch-msg").textContent = "请先在「节点与配置 → 项目」中登记项目及其在节点上的路径。";
  // Two steps (protocol.md §5.1): preview what the selector resolves to,
  // then confirm. Any edit sends the dialog back to the preview step.
  let previewed = null;
  const form = $("#dispatch-form");
  const reset = () => {
    previewed = null;
    $("#dispatch-preview").innerHTML = "";
    $("#dispatch-submit").textContent = "预览目标";
    $("#dispatch-submit").disabled = false;
  };
  form.addEventListener("input", reset);
  form.addEventListener("submit", async (ev) => {
    if (ev.submitter?.value !== "ok") return;
    ev.preventDefault();
    if (S.emergency?.engaged) { $("#dispatch-msg").textContent = "急停已启用，解除后才能派发。"; return; }
    const f = new FormData(ev.target);
    const body = {
      instruction: f.get("instruction"), autonomy: f.get("autonomy") || undefined, goal_group_id: f.get("goal") || undefined,
      ttl_sec: f.get("ttl") ? Number(f.get("ttl")) * 3600 : undefined,
      target: { agent_kind: f.get("agent"), project_id: f.get("project"), machine_group_ids: f.getAll("mgrp"), node_ids: f.getAll("node") },
    };
    $("#dispatch-msg").textContent = "";
    $("#dispatch-submit").disabled = true;
    try {
      if (!previewed) {
        const p = await api("POST", "/v1/api/dispatches/preview", body);
        previewed = p;
        renderPreview(p);
        $("#dispatch-submit").textContent = p.targets.length ? `确认派发到 ${p.targets.length} 个节点` : "没有可派发的节点";
        $("#dispatch-submit").disabled = !p.targets.length;
        return;
      }
      const r = await api("POST", "/v1/api/dispatches", body, { "Idempotency-Key": uuid() });
      dlg.close();
      toast(`已派发到 ${r.sessions.length} 个会话` + (r.skipped?.length ? `，跳过 ${r.skipped.length} 个节点` : ""));
    } catch (e) {
      $("#dispatch-msg").textContent = e.message;
      $("#dispatch-submit").disabled = false;
    }
  });
  dlg.showModal();
}

function renderPreview(p) {
  const online = p.targets.filter((t) => t.presence === "online").length;
  const auto = p.autonomy === "full_auto" ? "全自动直跑" : "关键节点暂停审批";
  $("#dispatch-preview").innerHTML = `<div class="preview">
    <div class="section-title">将创建 ${p.targets.length} 个会话 · ${online} 个节点在线立即执行，${p.targets.length - online} 个离线排队 · ${auto}</div>
    <ul>${p.targets.map((t) => `<li>${esc(t.node_name)} <span class="muted">${t.presence === "online" ? "在线" : "离线排队"} · <span class="mono">${esc(t.workdir)}</span></span></li>`).join("")}</ul>
    ${p.truncated ? `<p class="muted">另有 ${p.truncated} 个节点超出 max_nodes，不会派发</p>` : ""}
    ${p.skipped?.length ? `<div class="section-title">跳过 ${p.skipped.length} 个节点</div><ul>${p.skipped.map((s) =>
      `<li>${esc(nodeName(s.node_id))} <span class="muted">${esc(s.reason)}</span></li>`).join("")}</ul>` : ""}
  </div>`;
}

// ---------------------------------------------------------------- emergency stop
function renderEmergency() {
  const e = S.emergency || {};
  const btn = $("#btn-estop");
  btn.textContent = e.engaged ? "解除急停" : "急停";
  btn.classList.toggle("engaged", !!e.engaged);
  const bar = $("#estop-bar");
  bar.classList.toggle("hidden", !e.engaged);
  if (e.engaged) bar.textContent = `急停已启用（${e.by || ""} · ${e.at ? ago(e.at) : ""}）${e.reason ? "：" + e.reason : ""}。所有派发与追加指令已暂停。`;
  $("#btn-dispatch").disabled = !!e.engaged;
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
    renderEmergency();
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

// ---------------------------------------------------------------- admin
let adminTab = "nodes";

function openAdmin(tab) {
  if (tab) adminTab = tab;
  const dlg = $("#dlg-admin");
  const tabs = { nodes: "节点", mgroups: "机器组", goals: "目标组", projects: "项目", enroll: "纳管新机器" };
  dlg.innerHTML = `<div class="dlg-head"><h2>节点与配置</h2><button data-action="close-admin">✕</button></div>
    <div class="tabs">${Object.entries(tabs).map(([k, v]) => `<button data-tab="${k}" class="${adminTab === k ? "on" : ""}">${v}</button>`).join("")}</div>
    <div class="dlg-body" id="admin-body">${adminBody()}</div>`;
  if (!dlg.open) dlg.showModal();
}

const nodeChecks = (name) => `<div class="checks">${[...S.nodes.values()].map((n) =>
  `<label><input type="checkbox" name="${name}" value="${n.id}">${esc(n.name)}</label>`).join("") || `<span class="muted">暂无节点</span>`}</div>`;

function adminBody() {
  switch (adminTab) {
    case "nodes":
      return `<table><tr><th>节点</th><th>系统</th><th>状态</th><th>智能体</th><th>Daemon</th><th></th></tr>
        ${[...S.nodes.values()].filter((n) => n.admin_state !== "revoked").map((n) => `<tr>
          <td><span class="dot ${n.presence}" style="display:inline-block"></span> ${esc(n.name)}<div class="mono muted">${esc(n.id)}</div></td>
          <td>${esc(n.os)}/${esc(n.arch)}</td>
          <td>${n.presence === "online" ? "在线" : "离线"} · ${{ active: "正常", cordoned: "已隔离", revoked: "已吊销" }[n.admin_state]}</td>
          <td>${(n.agents || []).map((a) => `${esc(agentName(a.kind))} <span class="muted">${esc(a.version)}</span>`).join("<br>") || "—"}</td>
          <td class="mono">${esc(n.daemon_version)}</td>
          <td>${n.admin_state === "active" ? `<button data-action="node-admin" data-id="${n.id}" data-to="cordoned">隔离</button>` : ""}
              ${n.admin_state === "cordoned" ? `<button data-action="node-admin" data-id="${n.id}" data-to="active">恢复</button>` : ""}
              ${n.admin_state !== "revoked" ? `<button class="danger" data-action="node-admin" data-id="${n.id}" data-to="revoked">吊销</button>` : ""}</td>
        </tr>`).join("") || `<tr><td colspan="6" class="muted">尚未纳管节点，去「纳管新机器」生成令牌。</td></tr>`}</table>
        <p class="muted">隔离：不再接收新会话，已有会话继续；吊销：拒绝该节点连接，不可撤销。</p>`;
    case "mgroups":
      return `<table><tr><th>机器组</th><th>成员</th></tr>${[...S.mgroups.values()].map((g) =>
        `<tr><td>${esc(g.name)}<div class="muted">${esc(g.description)}</div></td><td>${g.node_ids.map((id) => esc(nodeName(id))).join("、") || "—"}</td></tr>`).join("")}</table>
        <form data-form="mgroup"><div class="section-title">新建机器组</div>
          <div class="grid2"><div><label>名称</label><input name="name" required></div><div><label>说明</label><input name="description"></div></div>
          <label>成员</label>${nodeChecks("nodes")}<p><button class="primary">创建</button></p></form>`;
    case "goals":
      return `<table><tr><th>目标组</th><th>默认自治档位</th></tr>${[...S.goals.values()].map((g) =>
        `<tr><td>${esc(g.name)}<div class="muted">${esc(g.description)}</div></td><td>${{ full_auto: "全自动", gated: "审批" }[g.default_autonomy] || "继承"}</td></tr>`).join("")}</table>
        <form data-form="goal"><div class="section-title">新建目标组</div>
          <div class="grid2"><div><label>名称</label><input name="name" required></div><div><label>默认自治档位</label>
          <select name="default_autonomy"><option value="">继承</option><option value="full_auto">全自动直跑</option><option value="gated">关键节点审批</option></select></div></div>
          <label>说明</label><input name="description"><p><button class="primary">创建</button></p></form>`;
    case "projects": {
      const nodesOpt = [...S.nodes.values()].map((n) => `<option value="${n.id}">${esc(n.name)}</option>`).join("");
      return `<table><tr><th>项目</th><th>检出位置（节点 → 路径）</th></tr>${[...S.projects.values()].map((p) =>
        `<tr><td>${esc(p.name)}<div class="mono muted">${esc(p.vcs_remote)}</div></td><td>${p.locations.map((l) =>
          `${esc(nodeName(l.node_id))} → <span class="mono">${esc(l.path)}</span>`).join("<br>") || "—"}</td></tr>`).join("")}</table>
        <form data-form="project"><div class="section-title">登记项目</div>
          <div class="grid2"><div><label>名称</label><input name="name" required></div><div><label>Git 远端（可选，作为项目身份）</label><input name="vcs_remote"></div>
          <div><label>首个检出节点</label><select name="node"><option value="">—</option>${nodesOpt}</select></div><div><label>该节点上的路径</label><input name="path" placeholder="/home/me/src/app"></div></div>
          <p><button class="primary">登记</button></p></form>
        <form data-form="location"><div class="section-title">为已有项目添加检出位置</div>
          <div class="grid2"><div><label>项目</label><select name="project">${[...S.projects.values()].map((p) => `<option value="${p.id}">${esc(p.name)}</option>`).join("")}</select></div>
          <div><label>节点</label><select name="node">${nodesOpt}</select></div></div>
          <label>路径</label><input name="path" required><p><button class="primary">添加</button></p></form>
        <p class="muted">agent-fleet 不会在项目目录里写入任何文件，路径只保存在 Hub。</p>`;
    }
    case "enroll":
      return `<form data-form="enroll"><p class="muted">生成一次性纳管令牌（默认 1 小时有效），在目标机器上执行下方命令即可接入。</p>
          <label>自动加入的机器组</label><div class="checks">${[...S.mgroups.values()].map((g) =>
            `<label><input type="checkbox" name="mgrp" value="${g.id}">${esc(g.name)}</label>`).join("") || `<span class="muted">暂无</span>`}</div>
          <p><button class="primary">生成令牌</button></p></form><div id="enroll-out"></div>`;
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
        $("#enroll-out").innerHTML = `<div class="section-title">令牌（只显示一次，${esc(new Date(r.expires_at).toLocaleString())} 前有效）</div>
          ${Object.entries(r.install_command).map(([os, cmd]) => `<label>${esc(os)}</label><div class="copybox">${esc(cmd)}</div>`).join("")}`;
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
  const t = ev.target.closest("[data-action],[data-facet],[data-session],[data-tab]");
  if (!t) return;
  if (t.dataset.facet) {
    const k = t.dataset.facet;
    S.filter[k] = S.filter[k] === t.dataset.id ? undefined : t.dataset.id;
    return render();
  }
  if (t.dataset.session) return openSession(t.dataset.session);
  if (t.dataset.tab) return openAdmin(t.dataset.tab);
  switch (t.dataset.action) {
    case "clear-filter": S.filter = {}; return render();
    case "close-drawer": return closeDrawer();
    case "interrupt": case "stop": case "resume": return sessionAction(t.dataset.action);
    case "send": return sendFollowUp();
    case "approve": return decide(t.dataset.id, "approve");
    case "deny": return decide(t.dataset.id, "deny");
    case "close-admin": return $("#dlg-admin").close();
    case "node-admin": return nodeAdmin(t.dataset.id, t.dataset.to);
    case "stop-dispatch": return stopDispatch(t.dataset.id);
  }
});
document.addEventListener("submit", (ev) => {
  if (ev.target.dataset.form) { ev.preventDefault(); submitAdminForm(ev.target); }
});
document.addEventListener("keydown", (ev) => {
  if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey) && ev.target.id === "followup") sendFollowUp();
  if (ev.key === "Escape" && S.selected && !document.querySelector("dialog[open]")) closeDrawer();
});
$("#btn-dispatch").onclick = openDispatch;
$("#btn-admin").onclick = () => openAdmin();
$("#btn-estop").onclick = toggleEmergency;
setInterval(() => S.sessions.size && renderBoard(), 60000); // refresh "x 分钟前"

// ---------------------------------------------------------------- boot
function showLogin(msg = "") {
  $("#app").classList.add("hidden");
  $("#login").classList.remove("hidden");
  $("#login-error").textContent = msg;
  stopStream();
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
    } catch (e) {
      return showLogin(e.status ? e.message : e.message.startsWith("Failed to fetch") ? "无法连接 Hub：" + e.message : e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = "进入控制塔";
    }
  } else if (token) {
    S.token = token;
  } else {
    return showLogin("请输入账号和密码");
  }
  $("#login-pass").value = "";
  localStorage.setItem("fleet.token", S.token);
  boot();
});

$("#btn-logout").onclick = async () => {
  try { await api("POST", "/v1/api/logout"); } catch {}
  S.token = "";
  localStorage.removeItem("fleet.token");
  showLogin();
};

async function boot() {
  if (!S.token) return showLogin();
  try {
    await loadSnapshot();
  } catch (e) {
    if (e.message !== "unauthorized") showLogin("无法连接 Hub：" + e.message);
    else showLogin("登录已失效，请重新登录");
    return;
  }
  $("#login").classList.add("hidden");
  $("#app").classList.remove("hidden");
  render();
  connectStream();
}

boot();
