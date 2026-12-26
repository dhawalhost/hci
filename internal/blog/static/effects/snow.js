// Sweeps settled snow away where the pointer passes. The stylesheet draws the
// piles; this only cuts a gap in them, which fills again after a while. Without
// it, or before it loads, the snow simply lies there.
(() => {
  if (window.sweeping) return;
  window.sweeping = true;
  const step = 6, brush = 60, reach = 12; // pixels: between two cuts, half a sweep's width, how near counts
  const rest = 5, refill = 40; // seconds: before a gap starts to fill, and until it is full
  let piles = [], looked = -Infinity, last = null, next = null, timer = 0;

  // Every pile is an element's ::before or ::after that is settling.
  const look = (now) => {
    looked = now;
    const before = piles;
    piles = document.getAnimations().filter((a) => a.animationName === 'effect-settle').map(({ effect: { target, pseudoElement } }) =>
      before.find((p) => p.on === target && p.part === pseudoElement) || { on: target, part: pseudoElement, gaps: [] });
    before.filter((p) => p.open && !piles.includes(p)).forEach((p) => p.on.style.removeProperty('--swept'));
  };

  const sweep = (pile, from, to, now) => {
    const s = getComputedStyle(pile.on, pile.part);
    let left = parseFloat(s.left), top = parseFloat(s.top);
    if (s.position !== 'fixed') {
      const box = pile.on.getBoundingClientRect();
      left += box.left + pile.on.clientLeft;
      top += box.top + pile.on.clientTop;
    }
    const width = parseFloat(s.width), height = parseFloat(s.height), bottom = top + height;
    const surface = bottom - height * new DOMMatrix(s.transform).d;
    if (!(width > 0) || Math.max(from.x, to.x) < left - brush || Math.min(from.x, to.x) > left + width + brush) return;
    const count = Math.ceil(width / step) + 1;
    if (pile.gaps.length !== count) pile.gaps = Array.from({ length: count }, () => ({ depth: 0, at: 0 }));
    const parts = Math.ceil(Math.hypot(to.x - from.x, to.y - from.y) / step) || 1;
    let cut = false;
    for (let n = 0; n <= parts; n++) {
      const x = from.x + (to.x - from.x) * n / parts - left, y = from.y + (to.y - from.y) * n / parts;
      if (y < surface - reach || y > bottom + reach) continue;
      for (let i = Math.max(0, Math.ceil((x - brush) / step)); i < count && i * step <= x + brush; i++) {
        // Bare in the middle, with a rounded bank on each side.
        const depth = Math.min(1, 1.8 * (1 - ((i * step - x) / brush) ** 2) ** 2), gap = pile.gaps[i];
        if (depth >= remains(gap, now)) pile.gaps[i] = { depth, at: now };
        cut = true;
      }
    }
    if (cut) draw(pile, now);
  };

  // How much of a gap is still there.
  const remains = ({ depth, at }, now) => Math.max(0, depth - Math.max(0, (now - at) / 1000 - rest) / refill);

  const draw = (pile, now) => {
    const depths = pile.gaps.map((g) => remains(g, now));
    pile.open = depths.some((d) => d > 0);
    if (!pile.open) return pile.on.style.removeProperty('--swept');
    const edge = depths.map((d, i) => `${i * step}px ${(d * 100).toFixed(1)}%`);
    pile.on.style.setProperty('--swept', `polygon(${edge.join()},${(depths.length - 1) * step}px 100%,0 100%)`);
  };

  const fill = () => {
    const now = performance.now();
    piles.filter((p) => p.open).forEach((p) => draw(p, now));
    if (!piles.some((p) => p.open)) timer = clearInterval(timer) || 0;
  };

  addEventListener('pointermove', (e) => {
    const waiting = next;
    next = { x: e.clientX, y: e.clientY };
    if (waiting) return;
    requestAnimationFrame((now) => {
      const to = next;
      next = null;
      if (now - looked > 1000) look(now);
      piles.forEach((p) => sweep(p, last || to, to, now));
      last = to;
      if (!timer && piles.some((p) => p.open)) timer = setInterval(fill, 250);
    });
  }, { passive: true });
  // A pointer that left, or a finger that lifted, starts again somewhere else.
  for (const gone of ['pointerup', 'pointercancel']) addEventListener(gone, (e) => { if (e.pointerType !== 'mouse') last = null; });
  document.documentElement.addEventListener('pointerleave', () => { last = null; });
})();
