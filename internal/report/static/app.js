/* geo-watch — живой отчёт. Vanilla JS + Leaflet; обновления через SSE. */
(() => {
  'use strict';
  const $ = (s) => document.querySelector(s);
  const state = {
    range: '24h', summary: null, events: [], total: 0, offset: 0,
    markers: new Map(), map: null, live: true, summaryTimer: null, refreshTimer: null,
  };

  // ---- форматирование ---------------------------------------------------
  const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const nf = new Intl.NumberFormat('ru-RU');
  const fmtInt = (n) => nf.format(n || 0);
  const fmtTime = (iso) => new Date(iso).toLocaleString('ru-RU', { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' });
  const fmtShort = (iso) => {
    const d = new Date(iso);
    return d.toDateString() === new Date().toDateString()
      ? d.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
      : d.toLocaleString('ru-RU', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', second: '2-digit' });
  };
  const age = (s) => {
    if (s < 60) return `${Math.floor(s)} с`;
    if (s < 3600) return `${Math.floor(s / 60)} мин`;
    if (s < 86400) return `${Math.floor(s / 3600)} ч ${Math.floor((s % 3600) / 60)} мин`;
    return `${Math.floor(s / 86400)} дн ${Math.floor((s % 86400) / 3600)} ч`;
  };
  const flag = (cc) => (cc && /^[A-Z]{2}$/.test(cc)) ? String.fromCodePoint(...[...cc].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65)) : '';
  const scopeName = { private: 'Частная сеть', loopback: 'Loopback', reserved: 'Служебный', unknown: 'Неизвестно' };
  const placeName = (g) => (!g ? '—' : g.cc ? `${flag(g.cc)} ${esc(g.country || g.cc)}${g.city ? ', ' + esc(g.city) : ''}` : esc(scopeName[g.scope] || 'неизвестно'));

  // ---- карта --------------------------------------------------------------
  function initMap() {
    if (typeof L === 'undefined') { $('#map').innerHTML = '<div class="empty" style="padding:40px">Leaflet не загрузился (нет доступа к unpkg.com). Остальные блоки работают.</div>'; return; }
    const map = L.map('map', { worldCopyJump: true, zoomControl: true, attributionControl: true });
    L.tileLayer('https://tile.openstreetmap.org/{z}/{x}/{y}.png', {
      attribution: '&copy; OpenStreetMap contributors', maxZoom: 19,
    }).addTo(map);
    map.setView([30, 10], 2);
    state.map = map;
  }

  function renderMarkers(markers) {
    if (!state.map) return;
    const seen = new Set();
    markers.forEach((m) => {
      seen.add(m.ip);
      let mk = state.markers.get(m.ip);
      const color = m.scope === 'public' ? '#38bdf8' : '#f59e0b';
      const radius = 4 + Math.min(14, Math.log2(m.count + 1) * 2.6);
      if (!mk) {
        mk = L.circleMarker([m.lat, m.lon], { radius, color, weight: 1, fillColor: color, fillOpacity: 0.55 });
        mk.on('popupopen', () => mk.setStyle({ fillOpacity: 0.9 }));
        mk.on('popupclose', () => mk.setStyle({ fillOpacity: 0.55 }));
        mk.addTo(state.map);
        state.markers.set(m.ip, mk);
      }
      mk.setLatLng([m.lat, m.lon]);
      mk.setStyle({ radius, color, fillColor: color });
      mk.bindTooltip(`${esc(m.ip)} · ${fmtInt(m.count)}`, { direction: 'top', offset: [0, -radius] });
      mk.bindPopup(`<b>${esc(m.ip)}</b><br>${placeName({ cc: m.cc, country: m.name, city: m.city, scope: m.scope })}<br>Соединений: <b>${fmtInt(m.count)}</b><br>Последнее: ${fmtTime(m.last)}`);
    });
    for (const [ip, mk] of state.markers) {
      if (!seen.has(ip)) { state.map.removeLayer(mk); state.markers.delete(ip); }
    }
    $('#map-count').textContent = markers.length ? `${markers.length} адресов на карте` : '';
  }

  function fitMap() {
    if (!state.map || !state.markers.size) return;
    const b = L.latLngBounds([...state.markers.values()].map((m) => m.getLatLng()));
    state.map.fitBounds(b.pad(0.2));
  }

  // ---- сводка -------------------------------------------------------------
  async function loadSummary() {
    try {
      const r = await fetch(`/api/summary?range=${state.range}`, { cache: 'no-store' });
      if (!r.ok) throw new Error(r.status);
      state.summary = await r.json();
      renderStats(); renderCountries(); renderTopIPs(); renderTimeline(); renderMarkers(state.summary.markers || []);
    } catch (e) { setLive(false, 'ошибка обновления'); }
  }
  const scheduleSummary = (ms) => { clearTimeout(state.summaryTimer); state.summaryTimer = setTimeout(loadSummary, ms); };

  function renderStats() {
    const s = state.summary, a = s.allTime;
    const rows = [
      { l: rangeTitle(), v: fmtInt(s.connections), s: `${fmtInt(s.events)} записей · ${fmtInt(s.ips)} адресов` },
      { l: 'За последний час', v: fmtInt(s.lastHour), s: 'соединений' },
      { l: 'Страны', v: fmtInt(s.countries), s: `за ${rangeTitle(true)}` },
      { l: 'Всего адресов', v: fmtInt(a.ips), s: a.first && !a.first.startsWith('0001') ? `наблюдаю с ${fmtTime(a.first)}` : '' },
    ];
    $('#stats').innerHTML = rows.map((r) => `<div class="stat"><div class="v">${r.v}</div><div class="l">${esc(r.l)}</div><div class="s">${esc(r.s)}</div></div>`).join('');
  }

  const rangeTitle = (short) => ({ '1h': short ? 'час' : 'За час', '24h': short ? 'сутки' : 'За 24 часа', '7d': short ? 'неделю' : 'За 7 дней', '30d': short ? 'месяц' : 'За 30 дней' }[state.range]);

  function renderCountries() {
    const el = $('#countries'), list = (state.summary.topCountries || []);
    if (!list.length) { el.innerHTML = '<div class="empty">Пока нет соединений.</div>'; return; }
    const max = list[0].count;
    el.innerHTML = list.slice(0, 12).map((c) => `
      <div class="row">
        <div class="bar" style="width:${Math.max(2, (c.count / max) * 100)}%"></div>
        <div class="name" data-q="${esc(c.code)}">${c.code.length === 2 && /[A-Z]/.test(c.code) ? flag(c.code) + ' ' : ''}${esc(c.name || c.code)}</div>
        <div class="num">${fmtInt(c.count)}<small>${fmtInt(c.ips)} IP</small></div>
        <div class="meta">${((c.count / state.summary.connections) * 100).toFixed(1)}% соединений</div>
      </div>`).join('');
    el.querySelectorAll('.name[data-q]').forEach((n) => n.addEventListener('click', () => setFilter(n.dataset.q.length === 2 ? n.dataset.q.toLowerCase() : scopeName[n.dataset.q] || n.dataset.q)));
  }

  function renderTopIPs() {
    const el = $('#topips'), list = (state.summary.topIPs || []);
    if (!list.length) { el.innerHTML = '<div class="empty">Пока нет соединений.</div>'; return; }
    el.innerHTML = list.map((t) => `
      <div class="row">
        <div class="name ip" data-ip="${esc(t.ip)}">${esc(t.ip)}</div>
        <div class="num">${fmtInt(t.inRange)}<small>${fmtInt(t.count)} всего</small></div>
        <div class="meta">${placeName(t.geo)}${t.geo?.isp ? ' · ' + esc(t.geo.isp) : ''} · ${age((Date.now() - new Date(t.last)) / 1000)} назад</div>
      </div>`).join('');
    el.querySelectorAll('.name[data-ip]').forEach((n) => n.addEventListener('click', () => setFilter(n.dataset.ip)));
  }

  // ---- timeline -----------------------------------------------------------
  const SPECIAL = { unknown: '#4b5563', private: '#f59e0b', loopback: '#fb923c', reserved: '#6b7280' };
  const PALETTE = ['#38bdf8', '#818cf8', '#34d399', '#f472b6', '#facc15', '#a3e635', '#fb7185', '#60a5fa', '#c084fc', '#2dd4bf', '#e879f9', '#fdba74'];
  function renderTimeline() {
    const el = $('#timeline'), tl = state.summary.timeline || [];
    const W = Math.max(320, el.clientWidth), H = 240, padL = 40, padR = 8, padT = 10, padB = 26;
    const iw = W - padL - padR, ih = H - padT - padB, n = tl.length, bw = iw / Math.max(1, n);
    const totals = {};
    tl.forEach((b) => Object.entries(b.by || {}).forEach(([k, v]) => { totals[k] = (totals[k] || 0) + v; }));
    const keys = Object.keys(totals).sort((a, b) => totals[b] - totals[a]);
    const color = (k, i) => SPECIAL[k] || PALETTE[i % PALETTE.length];
    const max = Math.max(1, ...tl.map((b) => b.total));
    const y = (v) => padT + ih - (v / max) * ih;
    const yTicks = niceTicks(max, 4);
    let svg = `<svg viewBox="0 0 ${W} ${H}" preserveAspectRatio="none">`;
    yTicks.forEach((t) => { svg += `<line x1="${padL}" x2="${W - padR}" y1="${y(t)}" y2="${y(t)}" stroke="#1f2937" stroke-width="1"/><text x="${padL - 6}" y="${y(t) + 3}" text-anchor="end">${fmtInt(t)}</text>`; });
    const labelEvery = Math.max(1, Math.round(n / 6));
    tl.forEach((b, i) => {
      const x = padL + i * bw;
      if (i % labelEvery === 0) {
        const d = new Date(b.t * 1000);
        const label = state.summary.bucketSec >= 6 * 3600 ? d.toLocaleDateString('ru-RU', { day: 'numeric', month: 'short' }) : (state.summary.bucketSec >= 3600 ? d.toLocaleString('ru-RU', { day: 'numeric', month: 'short', hour: '2-digit' }) : d.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' }));
        svg += `<text x="${x + bw / 2}" y="${H - 8}" text-anchor="middle">${label}</text>`;
      }
      let acc = 0;
      const title = `${fmtTime(new Date(b.t * 1000))} — ${fmtInt(b.total)}`;
      keys.forEach((k, ki) => {
        const v = (b.by || {})[k]; if (!v) return;
        const y0 = y(acc), y1 = y(acc + v);
        svg += `<rect class="seg" x="${x + 0.5}" y="${y1}" width="${Math.max(0.5, bw - 1)}" height="${Math.max(0.3, y0 - y1)}" fill="${color(k, ki)}"><title>${esc(title)}\n${esc(state.summary.topCountries.find((c) => c.code === k)?.name || k)}: ${fmtInt(v)}</title></rect>`;
        acc += v;
      });
      if (b.total) svg += `<rect x="${x}" y="${padT}" width="${bw}" height="${ih}" fill="transparent"><title>${esc(title)}</title></rect>`;
    });
    svg += '</svg>';
    el.innerHTML = svg;
    $('#legend').innerHTML = keys.slice(0, 8).map((k, i) => `<span><i style="background:${color(k, i)}"></i>${esc(state.summary.topCountries.find((c) => c.code === k)?.name || scopeName[k] || k)}</span>`).join('') + (keys.length > 8 ? `<span>+${keys.length - 8}</span>` : '');
  }
  function niceTicks(max, count) {
    const raw = max / count, p = Math.pow(10, Math.floor(Math.log10(raw || 1)));
    const step = [1, 2, 5, 10].map((m) => m * p).find((s) => s >= raw) || p * 10;
    const t = []; for (let v = 0; v <= max; v += step) t.push(v); return t;
  }

  // ---- журнал -------------------------------------------------------------
  function filters() {
    return { q: $('#f-q').value.trim(), proto: $('#f-proto').value, scope: $('#f-scope').value };
  }
  function setFilter(q) { $('#f-q').value = q; reloadEvents(); }
  async function loadEvents(append) {
    const f = filters();
    const p = new URLSearchParams({ limit: '100', offset: String(append ? state.offset : 0) });
    if (f.q) p.set('q', f.q); if (f.proto) p.set('proto', f.proto); if (f.scope) p.set('scope', f.scope);
    try {
      const r = await fetch(`/api/events?${p}`, { cache: 'no-store' });
      if (!r.ok) throw new Error(r.status);
      const d = await r.json();
      if (append) state.events.push(...d.events); else state.events = d.events;
      state.total = d.total; state.offset = state.events.length;
      renderEvents(append);
    } catch (e) { $('#events-total').textContent = 'не удалось загрузить журнал'; }
  }
  const reloadEvents = () => loadEvents(false);
  const scheduleReload = () => { clearTimeout(state.refreshTimer); state.refreshTimer = setTimeout(() => { scheduleSummary(0); reloadEvents(); }, 1500); };

  function rowHtml(ev, isNew) {
    const g = ev.geo;
    const portList = ev.ports && ev.ports.length ? [ev.dport, ...ev.ports] : [ev.dport];
    const ports = portList.slice(0, 6).join(', ') + (ev.n > 6 ? ` <span class="muted" title="ещё соединения в другие порты">+${fmtInt(ev.n - Math.min(6, portList.length))}</span>` : '');
    return `<tr class="${isNew ? 'new' : ''}" data-id="${ev.id}" data-ip="${esc(ev.src)}">
      <td title="${esc(fmtTime(ev.t))}">${esc(fmtShort(ev.t))}</td>
      <td><span class="ip">${esc(ev.src)}</span> <span class="tag ${esc(g?.scope || 'unknown')}">${g?.cc ? esc(g.cc) : esc(g?.scope || '?')}</span>${ev.n > 1 ? ` <span class="n" title="несколько соединений за секунду">×${ev.n}</span>` : ''}</td>
      <td class="ports">${ports}${ev.sport ? ` <span class="muted">(${esc(ev.sport)})</span>` : ''}</td>
      <td>${esc(ev.proto.toUpperCase())}${ev.state ? ` <span class="muted">${esc(ev.state)}</span>` : ''}</td>
      <td>${placeName(g)}</td>
      <td class="muted">${esc(g?.isp || g?.org || '')}${g?.as ? ` <span class="muted">· ${esc(g.as)}</span>` : ''}</td>
      <td class="proc">${esc(ev.proc || (ev.uid ? `uid:${ev.uid}` : ''))}</td>
    </tr>`;
  }

  function renderEvents(append) {
    const tb = $('#events tbody');
    if (!append) tb.innerHTML = state.events.map((e) => rowHtml(e, false)).join('');
    else if (state.events.length) {
      const from = state.events.length - 100;
      tb.insertAdjacentHTML('beforeend', state.events.slice(Math.max(0, from)).map((e) => rowHtml(e, false)).join(''));
    }
    $('#events-total').textContent = state.total ? `показано ${fmtInt(Math.min(state.events.length, state.total))} из ${fmtInt(state.total)}` : 'соединений не найдено';
    $('#more').disabled = state.events.length >= state.total;
  }

  function onEvent(ev) {
    if (!ev) return;
    const f = filters(), hasFilter = f.q || f.proto || f.scope;
    state.summary && (state.summary.connections += ev.count || 1);
    if (hasFilter || !state.live) { scheduleReload(); return; }
    const tb = $('#events tbody');
    tb.insertAdjacentHTML('afterbegin', rowHtml(ev, true));
    while (tb.rows.length > 500) tb.deleteRow(-1);
    state.events.unshift(ev); state.offset += 1; state.total += 1;
    $('#events-total').textContent = `показано ${fmtInt(Math.min(state.events.length, state.total))} из ${fmtInt(state.total)}`;
    scheduleSummary(2500);
  }

  function onGeo(g) {
    if (!g) return;
    document.querySelectorAll(`tr[data-ip="${CSS.escape(g.ip)}"]`).forEach((tr) => {
      const tds = tr.cells;
      tds[1].innerHTML = `<span class="ip">${esc(g.ip)}</span> <span class="tag ${esc(g.scope)}">${g.cc ? esc(g.cc) : esc(g.scope)}</span>${tr.querySelector('.n') ? ' ' + tr.querySelector('.n').outerHTML : ''}`;
      tds[4].innerHTML = placeName(g);
      tds[5].innerHTML = `${esc(g.isp || g.org || '')}${g.as ? ` <span class="muted">· ${esc(g.as)}</span>` : ''}`;
    });
    scheduleSummary(3000);
  }

  function onStatus(st) {
    const backend = st.backend === 'conntrack' ? 'conntrack (netlink)' : st.backend === 'proc' ? '/proc/net/tcp' : st.backend;
    $('#pill-backend').innerHTML = `источник: <b>${esc(backend)}</b>`;
    $('#pill-geo').innerHTML = `геолокация: <b>${esc(st.geo)}</b>${st.geoStats?.lastError ? ` <span class="muted" title="${esc(st.geoStats.lastError)}">⚠</span>` : ''}`;
    $('#pill-uptime').innerHTML = `uptime <b>${age(st.uptimeSec)}</b> · ${fmtInt(st.events)} записей`;
    setLive(true);
  }

  function setLive(ok, text) {
    const p = $('#pill-live');
    p.classList.toggle('ok', ok); p.classList.toggle('err', !ok);
    $('#live-text').textContent = ok ? 'live' : (text || 'переподключение…');
  }

  function connect() {
    const es = new EventSource('/api/stream');
    es.onopen = () => setLive(true);
    es.onerror = () => setLive(false);
    es.addEventListener('event', (e) => onEvent(JSON.parse(e.data).event));
    es.addEventListener('geo', (e) => onGeo(JSON.parse(e.data).geo));
    es.addEventListener('status', (e) => onStatus(JSON.parse(e.data)));
  }

  // ---- инициализация ------------------------------------------------------
  function init() {
    initMap();
    connect();
    loadSummary(); reloadEvents();
    setInterval(loadSummary, 30000);
    document.querySelectorAll('#ranges button').forEach((b) => b.addEventListener('click', () => {
      document.querySelectorAll('#ranges button').forEach((x) => x.classList.toggle('active', x === b));
      state.range = b.dataset.range; loadSummary();
    }));
    $('#map-fit').addEventListener('click', fitMap);
    $('#f-q').addEventListener('input', () => { clearTimeout(state.refreshTimer); state.refreshTimer = setTimeout(reloadEvents, 300); });
    $('#f-proto').addEventListener('change', reloadEvents);
    $('#f-scope').addEventListener('change', reloadEvents);
    $('#f-live').addEventListener('change', (e) => { state.live = e.target.checked; });
    $('#more').addEventListener('click', () => loadEvents(true));
    $('#events').addEventListener('click', (e) => {
      const ip = e.target.closest('.ip, [data-ip]'); if (ip) setFilter(ip.dataset.ip || ip.textContent.trim());
    });
    let rt; window.addEventListener('resize', () => { clearTimeout(rt); rt = setTimeout(() => state.summary && renderTimeline(), 150); });
  }
  document.readyState === 'loading' ? document.addEventListener('DOMContentLoaded', init) : init();
})();
