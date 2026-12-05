// tvcast's remote without page reloads. Everything works without this file: the forms post and
// the page reloads. With it, a button sends its form with fetch, the page stays where it is, and
// "now playing" is asked for every 5 s while the page is visible (never in a hidden tab), its
// position counted on between asks. A select marked data-send sends its form when it changes.
// Volume + and − count on the page at once and send the value once they rest (below).
(() => {
  'use strict';
  const clock = ms => {
    const s = Math.floor(ms / 1000), h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, x = String(s % 60).padStart(2, '0');
    return h ? `${h}:${String(m).padStart(2, '0')}:${x}` : `${m}:${x}`;
  };
  const nows = () => document.querySelectorAll('p.now');

  function show(html) {
    nows().forEach(n => { n.outerHTML = html; });
    nows().forEach(n => { n.dataset.t = Date.now(); });
    if (vol !== null) {
      const n = document.querySelector('p.now[data-vol]');
      if (!volPending && ((n && Number(n.dataset.vol) === vol) || Date.now() > volUntil)) vol = null;
      else showVol();
    }
  }

  // Volume: a key event takes the TV 1-2 s per press, so + and − count on the page instead, and
  // the value goes to the TV in one call (POST volume) once the buttons rest for VOL_REST. Until
  // the TV reports it (or VOL_KEEP after sending), the page shows its own value, not the TV's.
  const VOL_REST = 2500, VOL_KEEP = 8000;
  let vol = null, volPending = false, volTimer = 0, volUntil = 0;

  function showVol() {
    document.querySelectorAll('p.now .vol').forEach(v => { v.textContent = `🔊 ${vol}`; });
  }

  // volStep counts one step; false when the volume is not known (the TV does not answer, a dry
  // run): then the button sends its key event as before.
  function volStep(d) {
    if (vol === null) {
      const n = document.querySelector('p.now[data-vol]');
      if (!n) return false;
      vol = Number(n.dataset.vol);
    }
    vol = Math.max(0, Math.min(100, vol + d));
    volPending = true;
    showVol();
    clearTimeout(volTimer);
    volTimer = setTimeout(sendVol, VOL_REST);
    return true;
  }

  async function sendVol() {
    volPending = false;
    volUntil = Date.now() + VOL_KEEP;
    try {
      const r = await fetch('volume', { method: 'POST', body: new URLSearchParams({ v: vol }), headers: { 'X-Tvcast': 'fetch' } });
      if (!r.ok) { vol = null; say((await r.text()).trim() || `tvcast answered ${r.status}`); return; }
    } catch { vol = null; say('tvcast does not answer.'); return; }
    setTimeout(refresh, 900);
  }

  async function refresh() {
    if (document.hidden) return;
    try {
      const r = await fetch('now', { cache: 'no-store' });
      if (r.ok) show(await r.text());
    } catch { /* the next tick tries again */ }
  }

  function say(text) {
    nows().forEach(n => { n.className = 'now err'; n.removeAttribute('data-ms'); n.textContent = text; });
  }

  document.addEventListener('submit', async e => {
    const form = e.target, btn = e.submitter;
    if (!form.matches('form.remote') || !btn) return;
    e.preventDefault();
    if (btn.name === 'k' && (btn.value === 'volup' || btn.value === 'voldown') && volStep(btn.value === 'volup' ? 1 : -1)) return;
    const body = new URLSearchParams(new FormData(form, btn));
    btn.disabled = true;
    try {
      // the attributes, not .formAction: that is the page's own URL when the button has none
      const r = await fetch(btn.getAttribute('formaction') || form.getAttribute('action'), { method: 'POST', body, headers: { 'X-Tvcast': 'fetch' } });
      if (!r.ok) {
        say((await r.text()).trim() || `tvcast answered ${r.status}`);
        form.querySelectorAll('select[data-send]').forEach(s => { s.value = s.dataset.was; });
      } else {
        form.querySelectorAll('select[data-send]').forEach(s => { s.dataset.was = s.value; });
        if (btn.hasAttribute('data-reload')) setTimeout(() => location.reload(), 1500); // the next episode's buttons
      }
    } catch {
      say('tvcast does not answer.');
    }
    btn.disabled = false;
    setTimeout(refresh, 900); // VLC renews its state just after a key
  });

  // A select that sends itself: its form's button stays for a page without this script.
  document.querySelectorAll('select[data-send]').forEach(sel => {
    const btn = sel.form.querySelector('button');
    if (btn) btn.hidden = true;
    sel.dataset.was = sel.value; // put back when the switch is refused
    sel.addEventListener('change', () => { if (btn) sel.form.requestSubmit(btn); });
  });

  // The position counts on from data-ms, the time it was read is noted on the element itself.
  setInterval(() => {
    document.querySelectorAll('p.now[data-ms]').forEach(n => {
      n.dataset.t ||= Date.now();
      const p = n.querySelector('.pos');
      if (p) p.textContent = clock(Number(n.dataset.ms) + Date.now() - Number(n.dataset.t));
    });
  }, 1000);
  setInterval(refresh, 5000);
  document.addEventListener('visibilitychange', refresh);
  if (!document.querySelector('.remoteview')) refresh();
})();
