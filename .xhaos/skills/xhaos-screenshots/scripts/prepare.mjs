// --prepare module for the workspace skill headless-screenshots' shot.mjs.
// Sets up the throwaway workspace (or signs in), turns on developer mode + sample
// agents, and sets the theme on the server (appearance is kept there and wins
// over the browser's copy). Throwaway servers only.
export default async function (page, opt) {
  const pass = 'screenshot-passphrase';
  const r = await page.evaluate(async pass => {
    const post = (p, b) => fetch(p, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(b), credentials: 'same-origin' });
    let res = await post('/xhaos/auth/setup', { Name: 'shots', Passphrase: pass });
    if (!res.ok) res = await post('/xhaos/auth/signin', { Passphrase: pass });
    return { ok: res.ok, code: res.status, body: await res.text() };
  }, pass);
  if (!r.ok) throw new Error('xhaos sign-in failed: ' + JSON.stringify(r));
  await page.goto(opt.url, { waitUntil: 'networkidle' });
  const samples = process.env.XHAOS_SAMPLES !== 'off';
  const set = await page.evaluate(async ({ theme, samples }) => {
    for (let i = 0; i < 50 && !globalThis.wails?.Call?.ByName; i++) await new Promise(r => setTimeout(r, 100));
    const call = (m, ...args) => globalThis.wails.Call.ByName('github.com/devark28/xhaos/app/prefs.Service.' + m, ...args);
    try {
      const cur = (await call('Get', 'appearance')) || {};
      await call('Set', 'appearance', { ...cur, theme, ...(samples ? { developer: 'on' } : {}) });
      if (samples) localStorage.setItem('xhaos-samples', 'on');
      return 'ok';
    } catch (e) { return String(e); }
  }, { theme: opt.theme, samples });
  if (set !== 'ok') throw new Error('could not set appearance on the server: ' + set);
  await page.goto(opt.url, { waitUntil: 'networkidle' });
}
