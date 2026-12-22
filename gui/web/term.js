// A small terminal emulator for the remote terminal and the login wizard
// (V0.8 design §5.4). It covers what shells, ConPTY and login commands
// emit: cursor movement, erase, scroll regions, insert/delete, 16/256/true
// colours, bold/inverse/underline, the alternate screen, cursor
// visibility and position reports. No dependencies, no build step.

const PALETTE = ["#1e1e1e", "#e5534b", "#57ab5a", "#c69026", "#539bf5", "#b083f0", "#39c5cf", "#cdd9e5",
  "#636e7b", "#ff938a", "#6bc46d", "#daaa3f", "#6cb6ff", "#dcbdfb", "#56d4dd", "#ffffff"];

function color256(n) {
  if (n < 16) return PALETTE[n];
  if (n >= 232) { const v = 8 + (n - 232) * 10; return `rgb(${v},${v},${v})`; }
  n -= 16;
  const c = (x) => (x ? x * 40 + 55 : 0);
  return `rgb(${c(Math.floor(n / 36))},${c(Math.floor(n / 6) % 6)},${c(n % 6)})`;
}

// East Asian wide characters take two cells.
function isWide(cp) {
  return (cp >= 0x1100 && cp <= 0x115f) || (cp >= 0x2e80 && cp <= 0xa4cf) || (cp >= 0xac00 && cp <= 0xd7a3) ||
    (cp >= 0xf900 && cp <= 0xfaff) || (cp >= 0xfe30 && cp <= 0xfe4f) || (cp >= 0xff00 && cp <= 0xff60) ||
    (cp >= 0xffe0 && cp <= 0xffe6) || (cp >= 0x1f300 && cp <= 0x1faff) || (cp >= 0x20000 && cp <= 0x3fffd);
}

const blank = (attr) => ({ c: " ", a: attr });
const esc = (s) => s.replace(/[&<>]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;" })[c]);

export class Terminal {
  // onData(text) sends keystrokes; onResize(cols, rows) reports a new size.
  constructor(host, { onData, onResize } = {}) {
    this.onData = onData || (() => {});
    this.onResize = onResize || (() => {});
    this.host = host;
    host.classList.add("term");
    host.innerHTML = `<div class="term-screen" tabindex="-1"></div><textarea class="term-input" autocapitalize="off" autocomplete="off" spellcheck="false" aria-label="终端输入"></textarea>`;
    this.screenEl = host.querySelector(".term-screen");
    this.input = host.querySelector(".term-input");
    this.decoder = new TextDecoder("utf-8");
    this.cols = 80; this.rows = 24;
    this.attr = this.defaultAttr();
    this.reset();
    this.bindInput();
    this.ro = new ResizeObserver(() => this.fit());
    this.ro.observe(host);
    host.addEventListener("mousedown", () => setTimeout(() => { if (!getSelection().toString()) this.focus(); }, 0));
  }

  defaultAttr() { return { fg: null, bg: null, bold: false, inverse: false, underline: false }; }

  reset() {
    this.main = this.makeScreen(this.rows);
    this.alt = null;
    this.lines = this.main;
    this.scrollback = [];
    this.x = 0; this.y = 0;
    this.top = 0; this.bottom = this.rows - 1;
    this.cursorVisible = true;
    this.saved = { x: 0, y: 0, attr: this.attr };
    this.state = "ground"; this.params = ""; this.osc = "";
    this.wrapPending = false;
    this.dirty = true;
  }

  makeScreen(rows) {
    return Array.from({ length: rows }, () => this.makeLine());
  }

  makeLine() { return Array.from({ length: this.cols }, () => blank(this.attr)); }

  // fit sizes the grid to the host element.
  fit() {
    const probe = document.createElement("span");
    probe.textContent = "M".repeat(10);
    probe.className = "term-probe";
    this.screenEl.appendChild(probe);
    const cw = probe.getBoundingClientRect().width / 10, ch = probe.getBoundingClientRect().height;
    probe.remove();
    if (!cw || !ch) return;
    const cols = Math.max(20, Math.floor((this.host.clientWidth - 16) / cw));
    const rows = Math.max(5, Math.floor((this.host.clientHeight - 12) / ch));
    if (cols === this.cols && rows === this.rows) return;
    this.resize(cols, rows);
    this.onResize(cols, rows);
  }

  resize(cols, rows) {
    const adjust = (screen) => {
      for (const line of screen) {
        while (line.length < cols) line.push(blank(this.defaultAttr()));
        line.length = cols;
      }
      while (screen.length > rows) {
        const l = screen.shift();
        if (screen === this.main) this.scrollback.push(l);
        this.y = Math.max(0, this.y - 1);
      }
      while (screen.length < rows) screen.push(Array.from({ length: cols }, () => blank(this.defaultAttr())));
    };
    this.cols = cols; this.rows = rows;
    adjust(this.main);
    if (this.alt) adjust(this.alt);
    this.top = 0; this.bottom = rows - 1;
    this.x = Math.min(this.x, cols - 1); this.y = Math.min(this.y, rows - 1);
    this.dirty = true;
    this.schedule();
  }

  focus() { this.input.focus({ preventScroll: true }); }

  dispose() { this.ro.disconnect(); this.disposed = true; }

  // write takes output bytes (Uint8Array) from the program.
  write(bytes) {
    const text = this.decoder.decode(bytes, { stream: true });
    for (const ch of text) this.feed(ch);
    this.schedule();
  }

  schedule() {
    if (this.frame || this.disposed) return;
    this.frame = requestAnimationFrame(() => { this.frame = 0; this.render(); });
  }

  // ------------------------------------------------------------ parser

  feed(ch) {
    const code = ch.codePointAt(0);
    switch (this.state) {
      case "esc": return this.escape(ch);
      case "csi":
        if (code >= 0x40 && code <= 0x7e) { this.state = "ground"; return this.csi(ch, this.params); }
        this.params += ch;
        return;
      case "osc":
        if (ch === "\x07") { this.state = "ground"; return; }
        if (ch === "\x1b") { this.state = "oscEsc"; return; }
        this.osc += ch;
        return;
      case "oscEsc": this.state = ch === "\\" ? "ground" : "osc"; return;
      case "charset": this.state = "ground"; return;
    }
    if (code < 0x20 || code === 0x7f) return this.control(ch);
    this.print(ch, code);
  }

  control(ch) {
    switch (ch) {
      case "\x1b": this.state = "esc"; return;
      case "\r": this.x = 0; this.wrapPending = false; return;
      case "\n": case "\x0b": case "\x0c": this.wrapPending = false; return this.lineFeed();
      case "\b": if (this.x > 0) this.x--; this.wrapPending = false; return;
      case "\t": this.x = Math.min(this.cols - 1, (Math.floor(this.x / 8) + 1) * 8); return;
    }
  }

  escape(ch) {
    this.state = "ground";
    switch (ch) {
      case "[": this.state = "csi"; this.params = ""; return;
      case "]": this.state = "osc"; this.osc = ""; return;
      case "(": case ")": case "*": case "+": this.state = "charset"; return;
      case "7": this.saved = { x: this.x, y: this.y, attr: { ...this.attr } }; return;
      case "8": this.x = this.saved.x; this.y = this.saved.y; this.attr = { ...this.saved.attr }; return;
      case "M": // reverse index
        if (this.y === this.top) this.scrollDown(1); else if (this.y > 0) this.y--;
        return;
      case "D": return this.lineFeed();
      case "E": this.x = 0; return this.lineFeed();
      case "c": this.attr = this.defaultAttr(); this.reset(); return;
    }
  }

  print(ch, code) {
    const wide = isWide(code);
    if (this.wrapPending || (wide && this.x >= this.cols - 1 && this.x > 0)) {
      this.x = 0; this.lineFeed(); this.wrapPending = false;
    }
    const line = this.lines[this.y];
    line[this.x] = { c: ch, a: { ...this.attr } };
    if (wide && this.x + 1 < this.cols) line[this.x + 1] = { c: "", a: { ...this.attr } };
    this.markLine(this.y);
    const step = wide ? 2 : 1;
    if (this.x + step >= this.cols) { this.x = this.cols - 1; this.wrapPending = true; }
    else this.x += step;
  }

  markLine() { this.dirty = true; }

  lineFeed() {
    if (this.y === this.bottom) this.scrollUp(1);
    else if (this.y < this.rows - 1) this.y++;
  }

  scrollUp(n) {
    for (let i = 0; i < n; i++) {
      const gone = this.lines.splice(this.top, 1)[0];
      if (this.lines === this.main && this.top === 0) {
        this.scrollback.push(gone);
        if (this.scrollback.length > 2000) this.scrollback.shift();
      }
      this.lines.splice(this.bottom, 0, this.makeLine());
    }
    this.dirty = true;
  }

  scrollDown(n) {
    for (let i = 0; i < n; i++) {
      this.lines.splice(this.bottom, 1);
      this.lines.splice(this.top, 0, this.makeLine());
    }
    this.dirty = true;
  }

  csi(final, raw) {
    const priv = raw.startsWith("?");
    const ps = (priv ? raw.slice(1) : raw).split(";").map((v) => (v === "" ? NaN : parseInt(v, 10)));
    const p = (i, d = 1) => (Number.isNaN(ps[i]) || ps[i] === undefined || (ps[i] === 0 && d === 1) ? d : ps[i]);
    this.wrapPending = false;
    const clampY = () => { this.y = Math.max(0, Math.min(this.rows - 1, this.y)); };
    const clampX = () => { this.x = Math.max(0, Math.min(this.cols - 1, this.x)); };
    switch (final) {
      case "A": this.y -= p(0); clampY(); break;
      case "B": case "e": this.y += p(0); clampY(); break;
      case "C": case "a": this.x += p(0); clampX(); break;
      case "D": this.x -= p(0); clampX(); break;
      case "E": this.x = 0; this.y += p(0); clampY(); break;
      case "F": this.x = 0; this.y -= p(0); clampY(); break;
      case "G": case "`": this.x = p(0) - 1; clampX(); break;
      case "d": this.y = p(0) - 1; clampY(); break;
      case "H": case "f": this.y = p(0) - 1; this.x = p(1) - 1; clampY(); clampX(); break;
      case "J": this.eraseDisplay(Number.isNaN(ps[0]) ? 0 : ps[0]); break;
      case "K": this.eraseLine(Number.isNaN(ps[0]) ? 0 : ps[0]); break;
      case "X": { const l = this.lines[this.y]; for (let i = 0; i < p(0) && this.x + i < this.cols; i++) l[this.x + i] = blank(this.attr); this.dirty = true; break; }
      case "P": { const l = this.lines[this.y]; l.splice(this.x, p(0)); while (l.length < this.cols) l.push(blank(this.attr)); this.dirty = true; break; }
      case "@": { const l = this.lines[this.y]; for (let i = 0; i < p(0); i++) l.splice(this.x, 0, blank(this.attr)); l.length = this.cols; this.dirty = true; break; }
      case "L": if (this.y >= this.top && this.y <= this.bottom) for (let i = 0; i < p(0); i++) { this.lines.splice(this.bottom, 1); this.lines.splice(this.y, 0, this.makeLine()); } this.dirty = true; break;
      case "M": if (this.y >= this.top && this.y <= this.bottom) for (let i = 0; i < p(0); i++) { this.lines.splice(this.y, 1); this.lines.splice(this.bottom, 0, this.makeLine()); } this.dirty = true; break;
      case "S": this.scrollUp(p(0)); break;
      case "T": this.scrollDown(p(0)); break;
      case "r": this.top = p(0) - 1; this.bottom = (Number.isNaN(ps[1]) || !ps[1] ? this.rows : ps[1]) - 1;
        if (this.top >= this.bottom) { this.top = 0; this.bottom = this.rows - 1; }
        this.x = 0; this.y = 0; break;
      case "s": this.saved = { x: this.x, y: this.y, attr: { ...this.attr } }; break;
      case "u": this.x = this.saved.x; this.y = this.saved.y; break;
      case "m": this.sgr(ps); break;
      case "n": if (ps[0] === 6) this.onData(`\x1b[${this.y + 1};${this.x + 1}R`); else if (ps[0] === 5) this.onData("\x1b[0n"); break;
      case "c": if (!priv && !raw.startsWith(">")) this.onData("\x1b[?1;2c"); break;
      case "h": case "l": if (priv) this.mode(ps, final === "h"); break;
    }
  }

  mode(ps, on) {
    for (const m of ps) {
      if (m === 25) this.cursorVisible = on;
      if (m === 1049 || m === 1047 || m === 47) {
        if (on && !this.alt) {
          this.saved = { x: this.x, y: this.y, attr: { ...this.attr } };
          this.alt = this.makeScreen(this.rows); this.lines = this.alt;
        } else if (!on && this.alt) {
          this.alt = null; this.lines = this.main;
          this.x = this.saved.x; this.y = this.saved.y;
        }
        this.dirty = true;
      }
    }
  }

  eraseDisplay(mode) {
    const clear = (y, from, to) => { const l = this.lines[y]; for (let x = from; x < to; x++) l[x] = blank(this.attr); };
    if (mode === 0) { clear(this.y, this.x, this.cols); for (let y = this.y + 1; y < this.rows; y++) clear(y, 0, this.cols); }
    else if (mode === 1) { clear(this.y, 0, this.x + 1); for (let y = 0; y < this.y; y++) clear(y, 0, this.cols); }
    else { for (let y = 0; y < this.rows; y++) clear(y, 0, this.cols); if (mode === 3) this.scrollback = []; }
    this.dirty = true;
  }

  eraseLine(mode) {
    const l = this.lines[this.y];
    const [from, to] = mode === 0 ? [this.x, this.cols] : mode === 1 ? [0, this.x + 1] : [0, this.cols];
    for (let x = from; x < to; x++) l[x] = blank(this.attr);
    this.dirty = true;
  }

  sgr(ps) {
    if (!ps.length || (ps.length === 1 && Number.isNaN(ps[0]))) ps = [0];
    for (let i = 0; i < ps.length; i++) {
      const n = Number.isNaN(ps[i]) ? 0 : ps[i];
      const a = this.attr = { ...this.attr };
      if (n === 0) this.attr = this.defaultAttr();
      else if (n === 1) a.bold = true;
      else if (n === 22) a.bold = false;
      else if (n === 4) a.underline = true;
      else if (n === 24) a.underline = false;
      else if (n === 7) a.inverse = true;
      else if (n === 27) a.inverse = false;
      else if (n >= 30 && n <= 37) a.fg = PALETTE[n - 30];
      else if (n >= 90 && n <= 97) a.fg = PALETTE[n - 90 + 8];
      else if (n === 39) a.fg = null;
      else if (n >= 40 && n <= 47) a.bg = PALETTE[n - 40];
      else if (n >= 100 && n <= 107) a.bg = PALETTE[n - 100 + 8];
      else if (n === 49) a.bg = null;
      else if (n === 38 || n === 48) {
        let col = null;
        if (ps[i + 1] === 5) { col = color256(ps[i + 2] || 0); i += 2; }
        else if (ps[i + 1] === 2) { col = `rgb(${ps[i + 2] || 0},${ps[i + 3] || 0},${ps[i + 4] || 0})`; i += 4; }
        if (n === 38) a.fg = col; else a.bg = col;
      }
    }
  }

  // ------------------------------------------------------------ render

  render() {
    if (!this.dirty) return;
    this.dirty = false;
    const stick = this.screenEl.scrollTop + this.screenEl.clientHeight >= this.screenEl.scrollHeight - 4;
    const rows = this.lines === this.main ? [...this.scrollback, ...this.lines] : this.lines;
    const offset = rows.length - this.rows;
    const html = rows.map((line, idx) => this.renderLine(line, idx - offset === this.y && this.cursorVisible && document.activeElement === this.input ? this.x : -1));
    this.screenEl.innerHTML = html.join("\n");
    if (stick) this.screenEl.scrollTop = this.screenEl.scrollHeight;
  }

  renderLine(line, cursorX) {
    let out = "", run = "", key = null;
    // Links (a login wizard's sign-in URL) open in a new tab.
    const linkify = (s) => esc(s).replace(/https?:\/\/[^\s"'<>]+/g, (u) => `<a href="${u}" target="_blank" rel="noopener noreferrer">${u}</a>`);
    const flush = () => { if (run) out += key ? `<span style="${key}">${linkify(run)}</span>` : linkify(run); run = ""; };
    for (let x = 0; x < line.length; x++) {
      const cell = line[x];
      if (cell.c === "") continue; // second half of a wide character
      let style = this.style(cell.a);
      if (x === cursorX) { flush(); out += `<span class="term-cursor" style="${style}">${esc(cell.c)}</span>`; continue; }
      if (style !== key) { flush(); key = style; }
      run += cell.c;
    }
    flush();
    return out.replace(/\s+$/, "") || "";
  }

  style(a) {
    let fg = a.fg, bg = a.bg;
    if (a.inverse) { [fg, bg] = [bg || "var(--term-bg)", fg || "var(--term-fg)"]; }
    let s = "";
    if (fg) s += `color:${fg};`;
    if (bg) s += `background:${bg};`;
    if (a.bold) s += "font-weight:600;";
    if (a.underline) s += "text-decoration:underline;";
    return s || null;
  }

  // ------------------------------------------------------------ input

  bindInput() {
    const ta = this.input;
    ta.addEventListener("focus", () => { this.dirty = true; this.schedule(); });
    ta.addEventListener("blur", () => { this.dirty = true; this.schedule(); });
    ta.addEventListener("keydown", (ev) => {
      if (ev.isComposing) return;
      const seq = this.keySeq(ev);
      if (seq === null) return;
      ev.preventDefault();
      this.onData(seq);
    });
    // Printable text, IME results and paste arrive here.
    ta.addEventListener("input", (ev) => {
      if (ev.isComposing) return;
      if (ta.value) this.onData(ta.value.replace(/\r?\n/g, "\r"));
      ta.value = "";
    });
    ta.addEventListener("compositionend", () => {
      if (ta.value) this.onData(ta.value);
      ta.value = "";
    });
  }

  keySeq(ev) {
    const k = ev.key;
    if (ev.ctrlKey && !ev.altKey && !ev.metaKey) {
      if ((k === "c" || k === "C") && getSelection().toString()) return null; // copy
      if (k === "v" || k === "V") return null; // paste goes through the input event
      if (k.length === 1) {
        const c = k.toUpperCase().charCodeAt(0);
        if (c >= 64 && c <= 95) return String.fromCharCode(c - 64);
        if (k === " ") return "\x00";
      }
    }
    const map = { Enter: "\r", Backspace: "\x7f", Tab: "\t", Escape: "\x1b", ArrowUp: "\x1b[A", ArrowDown: "\x1b[B",
      ArrowRight: "\x1b[C", ArrowLeft: "\x1b[D", Home: "\x1b[H", End: "\x1b[F", Delete: "\x1b[3~", Insert: "\x1b[2~",
      PageUp: "\x1b[5~", PageDown: "\x1b[6~" };
    if (k in map) return map[k];
    if (ev.altKey && k.length === 1) return "\x1b" + k;
    return null; // printable: the input event sends it
  }
}
