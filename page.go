package main

// statusPageHTML is the page at http://127.0.0.1:8318/. It reads /relay/status.json every few
// seconds and builds the page with textContent only, so nothing from the proxy is run as HTML.
// It loads nothing from elsewhere: no fonts, scripts or pictures.
const statusPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Claude account</title>
<script>
try { const t = localStorage.getItem('theme'); if (t === 'light' || t === 'dark') document.documentElement.dataset.theme = t; } catch (e) { /* stays on Auto */ }
</script>
<style>
:root { color-scheme: light dark;
  --bg:light-dark(#f5f6f8,#0e1116); --card:light-dark(#fff,#171b22); --text:light-dark(#15191f,#eceff4);
  --muted:light-dark(#5a6573,#98a3b1); --line:light-dark(#e2e6eb,#272d37); --brand:light-dark(#0072b2,#4db1ea);
  --good:light-dark(#0b7a3b,#4fd286); --warn:light-dark(#a34d00,#f5b14c); --bad:light-dark(#c02b2c,#ff8583);
  --mark2:light-dark(#d98a00,#f2b53c); --track:color-mix(in srgb, var(--tone) 16%, transparent); --tone:var(--brand); }
:root[data-theme="light"] { color-scheme: light; }
:root[data-theme="dark"] { color-scheme: dark; }
* { box-sizing: border-box; }
[hidden] { display:none !important; }
body { margin:0; font:15px/1.45 "Segoe UI Variable Text", system-ui, -apple-system, "Segoe UI", sans-serif; background:var(--bg); color:var(--text); }
.wrap { max-width:960px; margin:0 auto; padding:0 20px; }
.sr { position:absolute; width:1px; height:1px; overflow:hidden; clip-path:inset(50%); white-space:nowrap; }
:focus-visible { outline:2px solid var(--brand); outline-offset:2px; }

.top { border-bottom:1px solid var(--line); background:var(--card); }
.top .wrap { display:flex; align-items:center; gap:12px; min-height:64px; }
.top svg { display:block; flex:none; }
.top small { display:block; margin-top:1px; color:var(--muted); font-size:12px; line-height:15px; white-space:nowrap; }
.version { padding:1px 8px; border:1px solid var(--line); border-radius:99px; color:var(--muted); font-size:12px; }
.version:empty { display:none; }
.theme { display:flex; margin-left:auto; padding:3px; border-radius:9px; background:var(--bg); border:1px solid var(--line); }
.theme button { padding:3px 11px; border:0; border-radius:6px; background:none; color:var(--muted); font:inherit; font-size:13px; cursor:pointer; }
.theme button[aria-pressed="true"] { background:var(--card); color:var(--text); box-shadow:0 1px 2px rgb(0 0 0 / .18); }

main { padding-top:24px !important; padding-bottom:40px !important; }
.card { background:var(--card); border:1px solid var(--line); border-radius:14px; }
.switch { display:flex; align-items:center; gap:16px; padding:16px 20px; }
.switch-text { flex:1; }
.switch-text div { color:var(--muted); font-size:13px; }
.toggle { flex:none; width:46px; height:26px; padding:3px; border:0; border-radius:99px; background:var(--muted); cursor:pointer; transition:background .15s; }
.toggle::before { content:""; display:block; width:20px; height:20px; border-radius:50%; background:#fff; transition:transform .15s; }
.toggle[aria-checked="true"] { background:light-dark(#0072b2,#2788bf); }
.toggle[aria-checked="true"]::before { transform:translateX(20px); }
.toggle:disabled { opacity:.5; cursor:default; }
.offline { margin:0 0 16px; padding:12px 20px; border:1px solid var(--warn); border-radius:14px; color:var(--warn); }

section { margin-top:34px; }
.head { display:flex; align-items:center; gap:10px; margin-bottom:4px; }
h2 { margin:0; font-size:14px; font-weight:600; color:var(--muted); }
.chip { display:inline-flex; align-items:center; gap:6px; color:var(--muted); font-size:13px; }
.chip:empty { display:none; }
.chip::before { content:""; width:8px; height:8px; border-radius:50%; background:currentColor; }
.chip.proxy { color:var(--good); }
.chip.direct { color:var(--warn); }
.inuse { margin:0; font-size:26px; font-weight:650; line-height:1.25; letter-spacing:-.015em; overflow-wrap:anywhere; }
.line { margin:4px 0 0; color:var(--muted); font-size:14px; }
.line.problem { color:var(--warn); }
.cards { display:grid; grid-template-columns:repeat(auto-fill, minmax(min(100%, 340px), 1fr)); gap:16px; margin-top:16px; }
.cards:empty { display:none; }
.account { padding:18px 20px 20px; }
.account.active { border-color:var(--brand); box-shadow:0 0 0 1px var(--brand); }
.account-head { display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:6px 10px; min-height:24px; }
.name { font-weight:600; overflow-wrap:anywhere; }
.badges { display:flex; flex-wrap:wrap; gap:6px; }
.badge { padding:2px 9px; border-radius:99px; font-size:12px; font-weight:600; color:var(--muted); background:color-mix(in srgb, currentColor 13%, transparent); }
.badge.use { color:var(--brand); }
.badge.cool { color:var(--warn); }
.windows { display:grid; grid-template-columns:1fr 1fr; gap:20px; margin-top:16px; }
.win.high { --tone:light-dark(#d97706,#f5b14c); --track:color-mix(in srgb, var(--tone) 16%, transparent); }
.win.full { --tone:var(--bad); --track:color-mix(in srgb, var(--bad) 16%, transparent); }
.win-title { color:var(--muted); font-size:13px; }
.figure { font-size:30px; font-weight:650; line-height:1.2; letter-spacing:-.02em; }
.figure small { margin-left:5px; color:var(--muted); font-size:13px; font-weight:400; letter-spacing:0; }
.bar { height:8px; margin:8px 0; border-radius:4px; background:var(--track); overflow:hidden; }
.fill { width:0; height:100%; border-radius:4px; background:var(--tone); transition:width .4s; }
.reset { font-size:13px; }
.reset div { color:var(--muted); }

.facts { display:grid; grid-template-columns:repeat(auto-fit, minmax(min(100%, 220px), 1fr)); gap:16px 28px; margin:36px 0 0; padding-top:20px; border-top:1px solid var(--line); font-size:13px; }
.facts dt { color:var(--muted); }
.facts dd { margin:2px 0 0; overflow-wrap:anywhere; }
@media (max-width:480px) { .top .wrap { flex-wrap:wrap; padding-top:12px; padding-bottom:12px; } .theme { margin-left:0; } .inuse { font-size:19px; } }
@media (prefers-reduced-motion:reduce) { * { transition:none !important; } }
@media (forced-colors:active) { .fill { background:Highlight; forced-color-adjust:none; } .bar { border:1px solid; } }
</style>
</head>
<body>
<header class="top"><div class="wrap">
  <svg id="logo" width="44" height="38" viewBox="0 0 44 38" fill="none" stroke-width="4" stroke-linecap="round" aria-hidden="true">
    <path d="M5 5 H10 C20 5 18 19 29 19" stroke="var(--brand)"/>
    <path d="M5 33 H10 C20 33 18 19 29 19" stroke="var(--mark2)"/>
    <circle cx="5" cy="5" r="5" fill="var(--brand)"/><circle cx="5" cy="33" r="5" fill="var(--mark2)"/>
    <circle cx="35" cy="19" r="7" stroke="var(--good)"/>
  </svg>
  <div id="brand">
    <h1 class="sr">Claude relay</h1>
    <svg width="50" height="22" viewBox="0 -91 284 126" fill="none" stroke="var(--brand)" stroke-width="13" aria-hidden="true">
      <path d="M7 0 V-78 H32 A20 20 0 0 1 32 -38 H7 M33 -38 L56 0"/>
      <path d="M72 -30 H122 A25 25 0 1 0 114.7 -12.3"/><path d="M142 -84 V0"/>
      <circle cx="184" cy="-30" r="25"/><path d="M209 -60 V0"/>
      <path d="M227 -60 V-30 A25 25 0 0 0 277 -30 M277 -60 V6 C277 20 267 28 253 28 H241"/>
    </svg>
    <small>Claude and Codex on this laptop</small>
  </div>
  <span id="version" class="version"></span>
  <div class="theme" role="group" aria-label="Theme">
    <button type="button" data-set="auto">Auto</button><button type="button" data-set="light">Light</button><button type="button" data-set="dark">Dark</button>
  </div>
</div></header>
<main class="wrap">
  <p id="offline" class="offline" role="status" hidden></p>
  <div class="switch card">
    <div class="switch-text"><b id="switch-label">Use the proxy</b><div id="switch-note">&hellip;</div></div>
    <button id="switch" class="toggle" type="button" role="switch" aria-labelledby="switch-label" aria-describedby="switch-note" disabled></button>
  </div>
  <section aria-labelledby="claude-title">
    <div class="head"><h2 id="claude-title">Claude is answering with</h2><span id="mode" class="chip"></span></div>
    <p id="inuse" class="inuse">&hellip;</p>
    <p id="problem" class="line problem" hidden></p>
    <p id="served" class="line" hidden></p>
    <p id="next" class="line" hidden></p>
    <div id="cards" class="cards"></div>
  </section>
  <section aria-labelledby="codex-title">
    <div class="head"><h2 id="codex-title">Codex is answering with</h2><span id="codex-mode" class="chip"></span></div>
    <p id="codex-inuse" class="inuse">&hellip;</p>
    <p id="codex-problem" class="line problem" hidden></p>
    <p id="codex-when" class="line" hidden></p>
    <div id="codex-cards" class="cards"></div>
  </section>
  <dl id="facts" class="facts"></dl>
</main>
<script>
const $ = id => document.getElementById(id);
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
const line = (id, text) => { $(id).hidden = !text; $(id).textContent = text; };
const fmtTime = iso => { const d = new Date(iso); const sameDay = d.toDateString() === new Date().toDateString();
  return d.toLocaleString([], sameDay ? {hour:'numeric', minute:'2-digit'} : {weekday:'short', hour:'numeric', minute:'2-digit'}); };
const fmtIn = iso => { let m = Math.max(0, Math.round((new Date(iso) - Date.now()) / 60000)); const d = Math.floor(m / 1440); m -= d * 1440;
  const h = Math.floor(m / 60); m -= h * 60; return d ? d + 'd ' + h + 'h' : h ? h + 'h ' + m + 'm' : m + 'm'; };

const themeButtons = document.querySelectorAll('.theme button');
const showTheme = () => { for (const b of themeButtons) b.setAttribute('aria-pressed', String(b.dataset.set === (document.documentElement.dataset.theme || 'auto'))); };
for (const b of themeButtons) b.addEventListener('click', () => {
  const t = b.dataset.set;
  if (t === 'auto') delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = t;
  try { if (t === 'auto') localStorage.removeItem('theme'); else localStorage.setItem('theme', t); } catch (e) { /* lasts until the page closes */ }
  showTheme();
});
showTheme();

function windowBox(title) {
  const box = el('div', 'win'), figure = el('div', 'figure'), bar = el('div', 'bar'), fill = el('div', 'fill'), reset = el('div', 'reset');
  bar.setAttribute('role', 'meter'); bar.setAttribute('aria-label', title + ' used'); bar.append(fill);
  box.append(el('div', 'win-title', title), figure, bar, reset);
  return {box, update(w, idleText) {
    const pct = w && w.used_percent != null ? Math.round(w.used_percent) : null;
    box.className = 'win' + (pct >= 100 ? ' full' : pct >= 80 ? ' high' : '');
    figure.replaceChildren(pct == null ? '\u2013' : pct + '%'); if (pct != null) figure.append(el('small', null, 'used'));
    bar.setAttribute('aria-valuenow', pct || 0); bar.setAttribute('aria-valuetext', pct == null ? 'not known yet' : pct + '%');
    fill.style.width = Math.min(100, pct || 0) + '%';
    if (w && w.resets_at) reset.replaceChildren('Resets in ' + fmtIn(w.resets_at), el('div', null, fmtTime(w.resets_at)));
    else reset.replaceChildren(el('div', null, idleText));
  }};
}
// The cards stay in place between updates, so that the bars move instead of being drawn again.
const made = new Map();
function accountCard(acc, inUse, next) {
  let c = made.get(acc.id);
  if (!c) {
    const card = el('div'), head = el('div', 'account-head'), windows = el('div', 'windows');
    c = {card, name: el('div', 'name'), badges: el('div', 'badges'), five: windowBox('5-hour limit'), week: windowBox('Weekly limit')};
    head.append(c.name, c.badges); windows.append(c.five.box, c.week.box); card.append(head, windows); made.set(acc.id, c);
  }
  c.card.className = 'account card' + (inUse ? ' active' : '');
  c.name.textContent = acc.email || acc.id;
  c.badges.replaceChildren();
  if (inUse) c.badges.append(el('span', 'badge use', 'In use'));
  if (next && !inUse) c.badges.append(el('span', 'badge', 'Next'));
  if (acc.state !== 'ready') c.badges.append(el('span', 'badge cool', acc.state + (acc.until ? ' until ' + fmtTime(acc.until) : '')));
  c.five.update(acc.five_hour, acc.observed_at ? 'Not started' : 'Not known yet');
  c.week.update(acc.weekly, 'Not known yet');
  return c.card;
}
function showCards(id, cards) {
  const box = $(id);
  if (cards.length !== box.children.length || cards.some((c, i) => c !== box.children[i])) box.replaceChildren(...cards);
}
function showCodex(c, pc, proxyOff) {
  const viaProxy = c.mode === 'proxy';
  const served = viaProxy && pc && pc.last_served ? pc.last_served : null;
  const accounts = (viaProxy && pc && pc.accounts) || [];
  const label = id => { const a = accounts.find(x => x.id === id); return a ? (a.email || a.id) : id; };
  $('codex-inuse').textContent = !viaProxy ? 'this laptop\'s ChatGPT login' : served ? label(served.id) : 'the proxy (no Codex request yet)';
  $('codex-mode').className = 'chip ' + (viaProxy ? 'proxy' : 'direct');
  $('codex-mode').textContent = viaProxy ? 'via the proxy' : 'direct, ChatGPT login';
  const open = c.direct_open || 0;
  const stuck = c.proxy_open || 0;
  line('codex-problem', proxyOff ? (stuck ? stuck + (stuck === 1 ? ' Codex session is' : ' Codex sessions are') + ' still connected through the proxy, and will move to ChatGPT after the current reply.' : '')
    : !viaProxy ? (c.problem ? 'Proxy: ' + c.problem : '')
    : open ? open + (open === 1 ? ' Codex session is' : ' Codex sessions are') + ' still connected straight to ChatGPT, and will return to the proxy after the current reply.' : '');
  line('codex-when', served ? 'Last request: ' + (served.model || 'Codex') + ', ' + fmtTime(served.at)
    : viaProxy && accounts.length ? 'Usage shows after the first Codex request through the proxy.' : '');
  showCards('codex-cards', accounts.map(acc => accountCard(acc, !!served && acc.id === served.id, false)));
}
let switching = false;
const toggle = $('switch');
function showSwitch(s) {
  toggle.disabled = false; toggle.setAttribute('aria-checked', String(!s.proxy_off));
  $('switch-note').textContent = s.proxy_off
    ? 'Off: Claude and Codex use this laptop\'s own logins, straight to Anthropic and ChatGPT.'
    : 'On: Claude and Codex use the shared accounts, and this laptop\'s own logins if the proxy is down.';
}
toggle.addEventListener('click', async () => {
  const on = toggle.getAttribute('aria-checked') !== 'true';
  switching = true; toggle.disabled = true;
  const note = $('switch-note'); note.textContent = on ? 'Turning on\u2026' : 'Turning off\u2026';
  let s, problem = 'the relay is not responding';
  try {
    const answer = await fetch('/relay/proxy', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({on})});
    if (answer.ok) s = await answer.json(); else problem = await answer.text();
  } catch (e) { /* problem says it */ }
  switching = false; toggle.disabled = false;
  if (s) show(s); else note.textContent = 'Not changed: ' + problem;
});
let shownAt = null;
async function refresh() {
  if (switching) return;
  let s;
  try { s = await (await fetch('/relay/status.json', {cache: 'no-store'})).json(); }
  catch (e) {
    document.title = 'Relay not responding';
    line('offline', 'The relay is not responding.' + (shownAt ? ' This page shows how things were at ' + fmtTime(shownAt) + '.' : ''));
    return;
  }
  if (!switching) show(s); // a status asked for before the switch was used is out of date
}
function fact(title, ...lines) { const box = el('div'); box.append(el('dt', null, title)); for (const l of lines) box.append(el('dd', null, l)); return box; }
function show(s) {
  shownAt = new Date(); line('offline', '');
  showSwitch(s);
  document.title = 'Claude: ' + s.in_use;
  $('version').textContent = s.version;
  $('inuse').textContent = s.in_use;
  $('mode').className = 'chip ' + s.mode; $('mode').textContent = s.mode === 'proxy' ? 'via the proxy' : 'direct, claude.ai login';
  line('problem', s.proxy_off ? '' : s.mode === 'direct' ? (s.proxy_problem ? 'Proxy: ' + s.proxy_problem : '') : (s.accounts_problem || ''));
  const a = s.accounts;
  line('served', a && a.last_served ? 'Last request' + (s.mode === 'proxy' ? '' : ' through the proxy') + ': ' + (a.last_served.model || 'Claude') + ', ' + fmtTime(a.last_served.at)
    + (s.served_label && s.served_label !== s.in_use ? ', ' + s.served_label : '') : '');
  line('next', a && a.next ? 'Next request ' + (s.mode === 'proxy' && a.next === (a.last_served || {}).id ? 'stays on this account' : 'goes to ' + s.next_label) + ': ' + a.next_reason + '.' : '');
  const served = a && a.last_served ? a.last_served.id : '';
  showCards('cards', ((a && a.accounts) || []).map(acc => accountCard(acc, s.mode === 'proxy' && acc.id === served, acc.id === (a.next || ''))));
  const c = s.codex || {};
  showCodex(c, a && a.codex, s.proxy_off);
  const count = x => (x.via_proxy || 0).toLocaleString() + ' via proxy, ' + (x.direct || 0).toLocaleString() + ' direct';
  const fell = x => (x.fallbacks || 0).toLocaleString() + (x.fallbacks === 1 ? ' fallback' : ' fallbacks');
  $('facts').replaceChildren(
    fact('Claude requests since the relay started', count(s), fell(s)),
    fact('Codex requests since the relay started', count(c), fell(c)),
    fact('Proxy', s.proxy || 'not set', 'checked ' + fmtTime(s.checked_at)));
}
refresh(); setInterval(refresh, 5000);
</script>
</body>
</html>
`
