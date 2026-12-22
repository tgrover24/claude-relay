package main

// statusPageHTML is the page at http://127.0.0.1:8318/. It reads /relay/status.json every few
// seconds and builds the page with textContent only, so nothing from the proxy is run as HTML.
const statusPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Claude account</title>
<style>
:root { color-scheme: light dark; --bg:#f6f7f9; --card:#fff; --text:#1b1f24; --muted:#5f6b7a; --line:#e3e6ea;
  --accent:#2563eb; --good:#15803d; --warn:#b45309; --bar:#e8ebef; }
@media (prefers-color-scheme: dark) { :root { --bg:#111418; --card:#1a1f25; --text:#e8ecf1; --muted:#9aa6b4;
  --line:#2a3139; --accent:#60a5fa; --good:#4ade80; --warn:#fbbf24; --bar:#2a3139; } }
* { box-sizing: border-box; }
body { margin:0; font:15px/1.45 system-ui, -apple-system, "Segoe UI", sans-serif; background:var(--bg); color:var(--text); }
main { max-width: 760px; margin: 0 auto; padding: 28px 20px 40px; }
.eyebrow { color:var(--muted); font-size:13px; text-transform:uppercase; letter-spacing:.06em; margin:0 0 4px; }
h1 { font-size: 26px; margin: 0 0 6px; word-break: break-all; }
.chip { display:inline-block; font-size:12px; padding:2px 9px; border-radius:999px; border:1px solid var(--line); color:var(--muted); }
.chip.proxy { color:var(--good); border-color:currentColor; }
.chip.direct { color:var(--warn); border-color:currentColor; }
.next { color:var(--muted); margin: 10px 0 22px; }
.problem { color:var(--warn); margin: 6px 0 0; }
h2 { font-size: 22px; margin: 0 0 6px; word-break: break-all; }
.eyebrow.section { margin-top: 34px; }
.cards { display:grid; gap:14px; }
.card { background:var(--card); border:1px solid var(--line); border-radius:12px; padding:16px 18px; }
.card.active { border-color: var(--accent); box-shadow: 0 0 0 1px var(--accent) inset; }
.card-head { display:flex; justify-content:space-between; align-items:center; gap:10px; margin-bottom:12px; }
.name { font-weight:600; word-break: break-all; }
.badges { display:flex; gap:6px; flex-shrink:0; }
.badge { font-size:12px; padding:2px 8px; border-radius:999px; background:var(--bar); color:var(--muted); }
.badge.use { background:var(--accent); color:#fff; }
.badge.cool { color:var(--warn); }
.win { margin-top:10px; }
.win-label { display:flex; justify-content:space-between; font-size:13px; color:var(--muted); margin-bottom:4px; }
.bar { height:8px; border-radius:4px; background:var(--bar); overflow:hidden; }
.fill { height:100%; background:var(--accent); border-radius:4px; }
.fill.high { background:var(--warn); }
.switch { display:flex; align-items:center; gap:14px; margin-bottom:26px; padding:14px 18px; background:var(--card);
  border:1px solid var(--line); border-radius:12px; }
.switch-text { flex:1; }
.switch-text div { color:var(--muted); font-size:13px; }
.toggle { flex-shrink:0; width:46px; height:26px; padding:3px; border:0; border-radius:999px; background:var(--muted); cursor:pointer; }
.toggle::before { content:""; display:block; width:20px; height:20px; border-radius:50%; background:#fff; transition:transform .15s; }
.toggle[aria-checked="true"] { background:var(--accent); }
.toggle[aria-checked="true"]::before { transform:translateX(20px); }
.toggle:focus-visible { outline:2px solid var(--accent); outline-offset:2px; }
.toggle:disabled { opacity:.5; cursor:default; }
footer { margin-top:26px; color:var(--muted); font-size:13px; }
footer div { margin-top:2px; word-break: break-all; }
</style>
</head>
<body>
<main>
  <div class="switch">
    <div class="switch-text"><b id="switch-label">Use the proxy</b><div id="switch-note">&hellip;</div></div>
    <button id="switch" class="toggle" type="button" role="switch" aria-labelledby="switch-label" aria-describedby="switch-note" disabled></button>
  </div>
  <p class="eyebrow">Claude is answering with</p>
  <h1 id="inuse">…</h1>
  <span id="mode" class="chip"></span>
  <p id="problem" class="problem" hidden></p>
  <p id="next" class="next"></p>
  <div id="cards" class="cards"></div>
  <p class="eyebrow section">Codex is answering with</p>
  <h2 id="codex-inuse">&hellip;</h2>
  <span id="codex-mode" class="chip"></span>
  <p id="codex-problem" class="problem" hidden></p>
  <p id="codex-when" class="next"></p>
  <div id="codex-cards" class="cards"></div>
  <footer id="foot"></footer>
</main>
<script>
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
const fmtTime = iso => { const d = new Date(iso); const sameDay = d.toDateString() === new Date().toDateString();
  return d.toLocaleString([], sameDay ? {hour:'numeric', minute:'2-digit'} : {weekday:'short', hour:'numeric', minute:'2-digit'}); };
const fmtIn = iso => { let m = Math.max(0, Math.round((new Date(iso) - Date.now()) / 60000)); const d = Math.floor(m / 1440); m -= d * 1440;
  const h = Math.floor(m / 60); m -= h * 60; return d ? d + 'd ' + h + 'h' : h ? h + 'h ' + m + 'm' : m + 'm'; };
function windowRow(title, w, idleText) {
  const box = el('div', 'win'); const label = el('div', 'win-label');
  const pct = w && w.used_percent != null ? Math.round(w.used_percent) : null;
  label.append(el('span', null, title + (pct != null ? ' · ' + pct + '% used' : '')));
  label.append(el('span', null, w && w.resets_at ? 'resets ' + fmtTime(w.resets_at) + ' (in ' + fmtIn(w.resets_at) + ')' : idleText));
  const bar = el('div', 'bar'); const fill = el('div', 'fill' + (pct >= 80 ? ' high' : ''));
  fill.style.width = (pct || 0) + '%'; bar.append(fill); box.append(label, bar); return box;
}
function accountCard(acc, inUse, next) {
  const card = el('div', 'card' + (inUse ? ' active' : '')); const head = el('div', 'card-head');
  head.append(el('div', 'name', acc.email || acc.id)); const badges = el('div', 'badges');
  if (inUse) badges.append(el('span', 'badge use', 'in use'));
  if (next && !inUse) badges.append(el('span', 'badge', 'next'));
  if (acc.state !== 'ready') badges.append(el('span', 'badge cool', acc.state + (acc.until ? ' until ' + fmtTime(acc.until) : '')));
  head.append(badges); card.append(head);
  card.append(windowRow('5-hour', acc.five_hour, acc.observed_at ? 'not started' : 'not known yet'));
  card.append(windowRow('Weekly', acc.weekly, 'not known yet'));
  return card;
}
function showCodex(c, pc, proxyOff) {
  const viaProxy = c.mode === 'proxy';
  const served = viaProxy && pc && pc.last_served ? pc.last_served : null;
  const accounts = (viaProxy && pc && pc.accounts) || [];
  const label = id => { const a = accounts.find(x => x.id === id); return a ? (a.email || a.id) : id; };
  document.getElementById('codex-inuse').textContent = !viaProxy ? 'this laptop\'s ChatGPT login'
    : served ? label(served.id) : 'the proxy (no Codex request yet)';
  const mode = document.getElementById('codex-mode');
  mode.className = 'chip ' + (viaProxy ? 'proxy' : 'direct'); mode.textContent = viaProxy ? 'via the proxy' : 'direct, ChatGPT login';
  const problem = document.getElementById('codex-problem');
  const open = c.direct_open || 0;
  const stuck = c.proxy_open || 0;
  const text = proxyOff ? (stuck ? stuck + (stuck === 1 ? ' Codex session is' : ' Codex sessions are') + ' still connected through the proxy, and will move to ChatGPT after the current reply.' : '')
    : !viaProxy ? (c.problem ? 'Proxy: ' + c.problem : '')
    : open ? open + (open === 1 ? ' Codex session is' : ' Codex sessions are') + ' still connected straight to ChatGPT, and will return to the proxy after the current reply.' : '';
  problem.hidden = !text; problem.textContent = text;
  document.getElementById('codex-when').textContent = served ? 'Last request: ' + (served.model || 'Codex') + ', ' + fmtTime(served.at)
    : viaProxy && accounts.length ? 'Usage shows after the first Codex request through the proxy.' : '';
  const cards = document.getElementById('codex-cards'); cards.replaceChildren();
  for (const acc of accounts) cards.append(accountCard(acc, served && acc.id === served.id, false));
}
let switching = false;
const toggle = document.getElementById('switch');
function showSwitch(s) {
  toggle.disabled = false; toggle.setAttribute('aria-checked', String(!s.proxy_off));
  document.getElementById('switch-note').textContent = s.proxy_off
    ? 'Off: Claude and Codex use this laptop\'s own logins, straight to Anthropic and ChatGPT.'
    : 'On: Claude and Codex use the shared accounts, and this laptop\'s own logins if the proxy is down.';
}
toggle.addEventListener('click', async () => {
  const on = toggle.getAttribute('aria-checked') !== 'true';
  switching = true; toggle.disabled = true;
  const note = document.getElementById('switch-note'); note.textContent = on ? 'Turning on\u2026' : 'Turning off\u2026';
  let s, problem = 'the relay is not responding';
  try {
    const answer = await fetch('/relay/proxy', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({on})});
    if (answer.ok) s = await answer.json(); else problem = await answer.text();
  } catch (e) { /* problem says it */ }
  switching = false; toggle.disabled = false;
  if (s) show(s); else note.textContent = 'Not changed: ' + problem;
});
async function refresh() {
  if (switching) return;
  let s;
  try { s = await (await fetch('/relay/status.json', {cache: 'no-store'})).json(); }
  catch (e) { document.getElementById('inuse').textContent = 'relay not responding'; return; }
  if (!switching) show(s); // a status asked for before the switch was used is out of date
}
function show(s) {
  showSwitch(s);
  document.title = 'Claude: ' + s.in_use;
  document.getElementById('inuse').textContent = s.in_use;
  const mode = document.getElementById('mode');
  mode.className = 'chip ' + s.mode; mode.textContent = s.mode === 'proxy' ? 'via the proxy' : 'direct, claude.ai login';
  const problem = document.getElementById('problem');
  const text = s.proxy_off ? '' : s.mode === 'direct' ? (s.proxy_problem ? 'Proxy: ' + s.proxy_problem : '') : (s.accounts_problem || '');
  problem.hidden = !text; problem.textContent = text;
  const a = s.accounts;
  document.getElementById('next').textContent = a && a.next ? 'Next request goes to ' + s.next_label + ': ' + a.next_reason + '.' : '';
  const cards = document.getElementById('cards'); cards.replaceChildren();
  const served = a && a.last_served ? a.last_served.id : '';
  for (const acc of (a && a.accounts) || []) cards.append(accountCard(acc, s.mode === 'proxy' && acc.id === served, acc.id === (a.next || '')));
  const c = s.codex || {};
  showCodex(c, a && a.codex, s.proxy_off);
  const foot = document.getElementById('foot'); foot.replaceChildren();
  if (a && a.last_served) foot.append(el('div', null, 'Last Claude request: ' + s.served_label + ', ' + (a.last_served.model || 'Claude') + ', ' + fmtTime(a.last_served.at)));
  foot.append(el('div', null, 'Claude requests since the relay started: ' + s.via_proxy + ' via proxy, ' + s.direct + ' direct (' + s.fallbacks + ' fallbacks)'));
  foot.append(el('div', null, 'Codex requests: ' + (c.via_proxy || 0) + ' via proxy, ' + (c.direct || 0) + ' direct (' + (c.fallbacks || 0) + ' fallbacks)'));
  foot.append(el('div', null, 'Proxy ' + (s.proxy || 'not set') + ' · checked ' + fmtTime(s.checked_at) + ' · claude-relay ' + s.version));
}
refresh(); setInterval(refresh, 5000);
</script>
</body>
</html>
`
