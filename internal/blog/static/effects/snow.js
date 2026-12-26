// Snow: chips fall behind the page and a crust grows on whatever has a top edge
// to hold it. The pointer ploughs the crust: what it pushes rolls into a ball,
// crumbs fly off, and a ball can be picked up and thrown. It draws and nothing
// else: it loads, sends and stores nothing.
(() => {
  if (window.snowing) return;
  window.snowing = true;

  // What holds snow. Another site can add class="ledge".
  const LEDGES = '.button:not(.quiet), .toggle, .pill:not(.quiet), :is(.signup, .field-row, .choices) button, :is(.theme-line, .admin) .topics a, .ledge, .picked-panel, .notice, .prose .product, .prose form.signup, figure.cover, .panel, footer.site';
  const STEP = 3; // pixels between two heights of a crust
  const SIDE = 30, ROOM = 64, BELOW = 16; // pixels a crust's canvas has around the ledge, SIDE at most
  const BRUSH = 13, BALL = 13; // the pointer's reach, and the largest ball
  const SLOW = 45; // seconds: a crust is two thirds grown after this
  const PULL = 1500; // gravity, pixels per second per second
  const still = matchMedia('(prefers-reduced-motion: reduce)');
  const { PI, abs, min, max, sqrt, ceil, floor, hypot, random } = Math;
  const between = (a, b) => a + (b - a) * random();
  const clamp = (v, a, b) => max(a, min(b, v));

  // Smooth noise from 0 to 1, different for every seed.
  const noise = (x, seed) => {
    const at = (n) => { const v = Math.sin(n * 127.1 + seed * 311.7) * 43758.5453; return v - floor(v); };
    const i = floor(x), f = x - i;
    return at(i) + (at(i + 1) - at(i)) * f * f * (3 - 2 * f);
  };
  const canvas = (name, parent) => {
    const c = document.createElement('canvas');
    if (name) c.className = name;
    c.setAttribute('aria-hidden', 'true');
    parent.append(c);
    return c;
  };
  const fit = (c, w, h) => {
    const scale = min(devicePixelRatio || 1, 2), pen = c.getContext('2d');
    if (c.width !== ceil(w * scale) || c.height !== ceil(h * scale)) { c.width = ceil(w * scale); c.height = ceil(h * scale); }
    pen.setTransform(scale, 0, 0, scale, 0, 0);
    return pen;
  };

  let sky = null, air = null, flakes = [], piles = [], bits = [], held = null;
  let look = null, looked = -Infinity, before = 0, pointer = null, trail = [];

  // ---- colours -------------------------------------------------------------
  // White paper needs grey snow, tinted paper white, and a dark page soft white.
  const colours = () => {
    let light = 1;
    for (const e of [document.body, document.documentElement]) {
      const [r, g, b, a = 1] = (getComputedStyle(e).backgroundColor.match(/[\d.]+/g) || [0, 0, 0, 0]).map(Number);
      if (a) { light = (0.21 * r + 0.72 * g + 0.07 * b) / 255; break; }
    }
    const name = light < 0.5 ? 'dark' : light > 0.95 ? 'white' : 'paper';
    if (look && look.name === name) return;
    const [snow, shade, faint, full] = { dark: [[233, 233, 232], [220, 220, 221], 0.2, 0.7], white: [[232, 232, 230], [219, 219, 220], 0.6, 1], paper: [[253, 253, 251], [228, 231, 237], 0.7, 1] }[name];
    // The grain: patches of shade that break up into specks at their edges.
    const tile = document.createElement('canvas');
    tile.width = 640; tile.height = 90;
    const pen = tile.getContext('2d'), dots = pen.createImageData(640, 90);
    for (let y = 0; y < 90; y++) for (let x = 0; x < 640; x++) {
      const wrap = min(1, (640 - x) / 60); // so the tile meets itself
      const patch = noise((x + y * 0.5) / 75, 5) * wrap + noise(y * 0.5 / 75, 5) * (1 - wrap);
      const c = random() < clamp((patch - 0.42) * 4, 0.04, 0.96) ? shade : snow;
      dots.data.set([...c, 255], (y * 640 + x) * 4);
    }
    pen.putImageData(dots, 0, 0);
    look = { name, snow: `rgb(${snow})`, shade: `rgb(${shade})`, faint, full, grain: pen.createPattern(tile, 'repeat') };
    piles.forEach((p) => { p.stale = true; });
  };

  // ---- falling -------------------------------------------------------------
  // A chip is a small uneven polygon around 0,0.
  const chip = (r) => {
    const n = 5 + floor(random() * 3);
    return Array.from({ length: n }, (_, i) => { const a = (i + between(-0.3, 0.3)) / n * 2 * PI, d = r * between(0.6, 1.15); return [Math.cos(a) * d, Math.sin(a) * d]; });
  };
  const shape = (pen, corners, x, y, turn) => {
    const c = Math.cos(turn), s = Math.sin(turn);
    pen.beginPath();
    for (const [a, b] of corners) pen.lineTo(x + a * c - b * s, y + a * s + b * c);
    pen.fill();
  };
  const fall = (dt, now) => {
    const w = innerWidth, h = innerHeight, pen = fit(sky, w, h), wanted = clamp(floor(w * h / 13000), 24, 190);
    while (flakes.length < wanted) {
      const near = random() ** 1.6; // most are far away: small, faint and slow
      flakes.push({ near, x: random(), y: random() * h, form: chip(1 + near * 1.5), turn: random() * 6, spin: between(-0.8, 0.8), sway: random() * 6 });
    }
    flakes.length = wanted;
    pen.clearRect(0, 0, w, h);
    pen.fillStyle = look.snow;
    for (const f of flakes) {
      f.y += (26 + 38 * f.near) * dt;
      f.turn += f.spin * dt;
      if (f.y > h + 5) { f.y = -5; f.x = random(); }
      const x = f.x * w + Math.sin(now / 2600 + f.sway) * (10 + 16 * f.near);
      pen.globalAlpha = (look.faint + (look.full - look.faint) * f.near) * clamp(f.y / 70, 0, 1) * clamp((h - f.y) / 160, 0.15, 1);
      shape(pen, f.form, x, f.y, f.turn);
    }
    pen.globalAlpha = 1;
  };

  // ---- the crust -----------------------------------------------------------
  // Heights are kept every STEP pixels along the ledge, from `from` to `to`.
  const measure = (p) => {
    const w = p.on.offsetWidth, s = getComputedStyle(p.on), tall = p.on.offsetHeight;
    const round = min(parseFloat(s.borderTopLeftRadius) || 0, w / 2, tall / 2);
    // Never past the edge of the page, or the page could be scrolled sideways.
    const box = p.on.getBoundingClientRect(), page = document.documentElement;
    const left = floor(clamp(box.left + page.scrollLeft, 0, SIDE)), right = floor(clamp(page.clientWidth - box.right - page.scrollLeft, 0, SIDE));
    if (w === p.w && round === p.round && left === p.left && right === p.right) return;
    Object.assign(p, { w, round, left, right });
    // Round corners: it reaches down the curve a little, and no further.
    const small = tall < 64 && w < 320, drop = min(round, small ? 6 : 9);
    p.from = round > drop ? round - sqrt(round ** 2 - (round - drop) ** 2) : -1.5;
    p.to = w - p.from;
    p.deep = small ? 12 : clamp(12 + w / 55, 15, 25);
    const wave = small ? 34 : 85;
    const n = max(2, ceil((p.to - p.from) / STEP) + 1), old = p.heights;
    p.heights = Array.from({ length: n }, (_, i) => old ? old[min(i, old.length - 1)] : 1.5 + noise(i / 12, p.seed));
    p.full = p.heights.map((_, i) => p.deep * (0.6 + 0.4 * noise(i * STEP / wave, p.seed + 1) + 0.12 * noise(i * STEP / 24, p.seed + 2)));
    p.canvas.style.width = `calc(100% + ${left + right + w - p.on.clientWidth}px)`; // it follows the ledge before we do
    p.canvas.style.height = `${ROOM + BELOW}px`;
    p.canvas.style.left = `${-left - p.on.clientLeft}px`;
    p.canvas.style.top = `${-ROOM - p.on.clientTop}px`;
    p.stale = true;
  };
  // The ledge itself at x: 0 along the top, more down a round corner.
  const ledge = (p, x) => {
    const into = p.round - min(x, p.w - x);
    return into > 0 ? p.round - sqrt(max(0, p.round ** 2 - min(into, p.round) ** 2)) : 0;
  };
  const height = (p, x) => {
    const at = clamp((x - p.from) / STEP, 0, p.heights.length - 1), i = floor(at), next = p.heights[min(i + 1, p.heights.length - 1)];
    return p.heights[i] + (next - p.heights[i]) * (at - i);
  };
  // It thins out in a round nose at each end.
  const nose = (p, x, h) => { const reach = max(4, min(h * 1.7, (p.to - p.from) / 2.6)), t = clamp(min(x - p.from, p.to - x) / reach, 0, 1); return sqrt(1 - (1 - t) ** 2); };
  const surface = (p, x) => { const h = height(p, x); return ledge(p, x) - h * nose(p, x, h); };

  const grow = (p, dt) => {
    const rate = 1 - Math.exp(-dt / SLOW);
    p.heights.forEach((h, i) => { if (h < p.full[i]) p.heights[i] = h + (p.full[i] - h) * rate; });
    // A ball left lying is snowed in.
    p.balls = p.balls.filter((b) => {
      if (b.pushed) return true;
      b.sunk += dt * 0.12;
      if (b.sunk < b.r * 2) return true;
      heap(p, b.x, PI * b.r ** 2 * 0.3);
      return false;
    });
    p.stale = true;
  };
  const heap = (p, x, area) => {
    const wide = 12, top = area / (wide * 1.8);
    p.heights.forEach((h, i) => { p.heights[i] = min(p.deep * 1.6, h + top * Math.exp(-(((p.from + i * STEP - x) / wide) ** 2))); });
    p.stale = true;
  };
  // Snow does not stand upright: what is too steep slides down.
  const slide = (p) => {
    const h = p.heights, steep = STEP * 1.25;
    for (let round = 0; round < 3; round++) for (let i = 1; i < h.length; i++) {
      const over = h[i] - h[i - 1];
      if (abs(over) > steep) { const move = (abs(over) - steep) * 0.25 * Math.sign(over); h[i] -= move; h[i - 1] += move; }
    }
  };

  const ball = (pen, x, y, r, turn) => {
    pen.fillStyle = look.snow;
    pen.beginPath(); pen.arc(x, y, r, 0, 2 * PI); pen.fill();
    if (r < 4) return;
    pen.fillStyle = look.shade; // specks, to see it roll, and a shaded side
    for (let i = 0; i < 9; i++) { const a = turn + i * 2.4, d = r * (0.25 + 0.6 * ((i * 0.37) % 1)); pen.fillRect(x + Math.cos(a) * d, y + Math.sin(a) * d, 1, 1); }
    pen.beginPath(); pen.arc(x, y, r, -0.5, 1.9); pen.arc(x - r * 0.22, y - r * 0.2, r * 1.02, 1.75, -0.35, true); pen.fill();
  };
  const draw = (p) => {
    p.stale = false;
    const wide = p.w + p.left + p.right, pen = fit(p.canvas, wide, ROOM + BELOW), end = p.to - p.from;
    pen.clearRect(0, 0, wide, ROOM + BELOW);
    pen.save();
    pen.translate(p.left, ROOM);
    for (const b of p.balls) ball(pen, b.x, surface(p, b.x) - b.r * 0.8 + b.sunk, b.r, b.turn);
    pen.beginPath();
    for (let x = 0; x <= end; x += min(STEP, max(0.75, min(x, end - x) / 3))) pen.lineTo(p.from + x, surface(p, p.from + x));
    // Its underside hangs over the edge here and there, more where it is thick.
    for (let x = end; x >= 0; x -= STEP) {
      const at = p.from + x, thick = min(1, height(p, at) / 9);
      pen.lineTo(at, ledge(p, at) + (0.8 + 4 * noise(at / 60, p.seed + 3)) * thick * min(1, 0.3 + min(x, end - x) / 14));
    }
    pen.closePath();
    pen.fillStyle = look.grain;
    pen.fill();
    pen.restore();
  };

  // ---- the pointer ---------------------------------------------------------
  const crumb = (x, y, vx, vy, r) => { if (bits.length < 140) bits.push({ x, y, vx, vy, r, form: chip(r), turn: random() * 6 }); };
  // The pointer went from a to b (in the window) in dt seconds.
  const plough = (p, a, b, dt) => {
    const box = p.box, reach = p.deep * 1.6 + BRUSH + 2 * BALL;
    if (max(a.x, b.x) < box.left - BRUSH || min(a.x, b.x) > box.right + BRUSH || max(a.y, b.y) < box.top - reach || min(a.y, b.y) > box.top + 14) return;
    const way = Math.sign(b.x - a.x), speed = hypot(b.x - a.x, b.y - a.y) / max(dt, 0.008);
    const parts = ceil(hypot(b.x - a.x, b.y - a.y) / 5) || 1;
    for (let n = 1; n <= parts; n++) {
      const x = a.x + (b.x - a.x) * n / parts - box.left, y = a.y + (b.y - a.y) * n / parts - box.top;
      if (x < p.from - BRUSH || x > p.to + BRUSH || y > ledge(p, clamp(x, 0, p.w)) + 14) continue;
      let cut = 0;
      for (let i = max(0, ceil((x - BRUSH - p.from) / STEP)); i < p.heights.length && p.from + i * STEP <= x + BRUSH; i++) {
        const at = p.from + i * STEP, left = max(1.2, ledge(p, at) - y - sqrt(BRUSH ** 2 - (at - x) ** 2));
        if (p.heights[i] > left) { cut += (p.heights[i] - left) * STEP; p.heights[i] = left; }
      }
      // A ball in the way is pushed along, and takes up what is ploughed.
      // From above it can be reached without that, to pick it up.
      let front = null;
      for (const q of p.balls) {
        const near = q.r + BRUSH * 0.55;
        if (abs(q.x - x) < near && y > surface(p, q.x) - q.r * 0.7 + q.sunk) {
          const to = x + (way || Math.sign(q.x - x) || 1) * near;
          q.turn += (to - q.x) / q.r; q.x = to; q.sunk = 0; q.pushed = true; front = q;
        }
      }
      if (cut <= 0) { if (front) p.stale = true; continue; }
      p.stale = true;
      const rolls = way && speed < 1100;
      if (rolls && !front && cut > 12) { front = { x: x + way * BRUSH * 0.8, r: 2, turn: 0, sunk: 0, pushed: true }; p.balls.push(front); }
      if (rolls && front) front.r = min(BALL, sqrt(front.r ** 2 + cut * 0.5 / PI));
      const crumbs = min(5, cut / (rolls ? 45 : 16));
      for (let k = random(); k < crumbs; k++) crumb(box.left + x + between(-8, 8), box.top + min(y, 0) - between(0, 6), way * min(speed, 900) * between(0.1, 0.45) + between(-60, 60), -between(60, 280), between(0.8, 2.6));
    }
    if (p.balls.length > 6) p.balls.shift();
    // Over the end it falls.
    p.balls = p.balls.filter((q) => {
      if (q.x > p.from && q.x < p.to) return true;
      bits.push({ ball: true, x: box.left + q.x, y: box.top + ledge(p, clamp(q.x, 0, p.w)) - q.r, vx: way * min(speed, 350) * 0.5, vy: -40, r: q.r, turn: q.turn });
      return false;
    });
  };
  const ballAt = (x, y, slack) => {
    for (const p of piles) if (p.box) for (const q of p.balls) {
      if (q.r > 4 && hypot(p.box.left + q.x - x, p.box.top + surface(p, q.x) - q.r * 0.8 + q.sunk - y) < q.r + slack) return { p, q };
    }
    return null;
  };

  // ---- in the air ----------------------------------------------------------
  const fly = (dt) => {
    if (!bits.length && !held) { if (air) { air.remove(); air = null; } return; }
    if (!air || !air.isConnected) air = canvas('effect-bits', document.body);
    const w = innerWidth, h = innerHeight, pen = fit(air, w, h);
    pen.clearRect(0, 0, w, h);
    bits = bits.filter((b) => {
      const was = b.y;
      b.vy += PULL * dt * (b.ball ? 1 : 0.55);
      b.x += b.vx * dt; b.y += b.vy * dt; b.turn += b.vx / max(b.r, 3) * dt;
      if (b.vy > 0) for (const p of piles) {
        if (!p.box || b.x < p.box.left + p.from || b.x > p.box.left + p.to) continue;
        const x = b.x - p.box.left, top = p.box.top + surface(p, x);
        if (was + b.r > top + 3 || b.y + b.r < top) continue;
        if (!b.ball) { heap(p, x, b.r * 3); return false; }
        if (b.vy > 750 || b.r < 4) { // it bursts
          heap(p, x, PI * b.r ** 2 * 0.6);
          for (let k = 0; k < 14; k++) crumb(b.x, top - 3, b.vx * 0.3 + between(-220, 220), -between(60, 340), between(0.8, 2.8));
        } else p.balls.push({ x, r: b.r, turn: b.turn, sunk: 0 });
        p.stale = true;
        return false;
      }
      if (b.y > h + 30 || b.x < -60 || b.x > w + 60) return false;
      if (b.ball) ball(pen, b.x, b.y, b.r, b.turn);
      else { pen.fillStyle = look.snow; shape(pen, b.form, b.x, b.y, b.turn); }
      return true;
    });
    if (held) ball(pen, held.x, held.y, held.r, held.turn);
  };

  // ---- running -------------------------------------------------------------
  const clear = () => {
    piles.forEach((p) => p.canvas.remove());
    if (sky) sky.remove();
    if (air) air.remove();
    if (held) document.documentElement.style.cursor = '';
    piles = []; bits = []; flakes = []; sky = air = held = null; looked = -Infinity;
  };
  // Find the ledges, once a second: pages change.
  const scan = (now) => {
    looked = now;
    colours();
    const all = new Set(document.querySelectorAll(LEDGES));
    piles = piles.filter((p) => (all.has(p.on) && p.canvas.isConnected) || p.canvas.remove());
    piles.forEach((p) => all.delete(p.on));
    for (const on of all) {
      if (on.offsetWidth < 28) continue;
      if (getComputedStyle(on).position === 'static') on.style.position = 'relative';
      piles.push({ on, canvas: canvas('effect-pile', on), balls: [], seed: random() * 100, grown: now, w: 0 });
    }
    piles.forEach((p) => { if (p.on.offsetWidth) measure(p); });
  };
  const frame = (now) => {
    const layer = document.querySelector('.effect');
    if (!layer || layer.hidden || still.matches) { clear(); setTimeout(() => requestAnimationFrame(frame), 500); return; }
    if (!sky || !sky.isConnected) sky = canvas('', layer);
    const dt = min(0.05, (now - before) / 1000 || 0);
    before = now;
    if (now - looked > 1000) scan(now);
    fall(dt, now);
    for (const p of piles) {
      const r = p.on.getBoundingClientRect();
      p.box = p.heights && r.width && r.bottom > -ROOM && r.top < innerHeight + ROOM ? r : null;
    }
    if (trail.length > 1 && !held) for (const p of piles) if (p.box) {
      for (let i = 1; i < trail.length; i++) plough(p, trail[i - 1], trail[i], (trail[i].t - trail[i - 1].t) / 1000);
    }
    if (pointer && !held) document.documentElement.style.cursor = ballAt(pointer.x, pointer.y, 4) ? 'grab' : '';
    trail = trail.slice(-1);
    for (const p of piles) {
      if (!p.box) continue;
      if (p.stale) slide(p);
      if (now - p.grown > 200) { grow(p, (now - p.grown) / 1000); p.grown = now; p.balls.forEach((b) => { b.pushed = false; }); }
      if (p.stale) draw(p);
    }
    fly(dt);
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);

  addEventListener('pointermove', (e) => {
    const at = { x: e.clientX, y: e.clientY, t: e.timeStamp };
    pointer = e.pointerType === 'mouse' ? at : null;
    trail.push(at);
    if (held) {
      const dt = max(0.008, (at.t - held.t) / 1000);
      held.vx += ((at.x - held.x) / dt - held.vx) * 0.4; held.vy += ((at.y - held.y) / dt - held.vy) * 0.4;
      Object.assign(held, at);
    }
  }, { passive: true });
  addEventListener('resize', () => { if (sky) scan(performance.now()); });
  // A finger that lifted, or a pointer that left, starts again somewhere else.
  const lost = () => { trail = []; pointer = null; };
  addEventListener('pointercancel', lost);
  document.documentElement.addEventListener('pointerleave', lost);
  addEventListener('pointerup', (e) => {
    if (e.pointerType !== 'mouse') lost();
    if (!held) return;
    const resting = e.timeStamp - held.t > 90; // held still before letting go
    bits.push({ ball: true, x: held.x, y: held.y, r: held.r, turn: held.turn, vx: resting ? 0 : clamp(held.vx, -1800, 1800), vy: resting ? 0 : clamp(held.vy, -1800, 1800) });
    held = null; trail = [];
    document.documentElement.style.cursor = '';
  });
  // Links, buttons and fields come first: a ball in front of one is not picked up.
  addEventListener('mousedown', (e) => {
    if (e.button || e.target.closest?.('a, button, input, textarea, select, label, summary, [contenteditable]')) return;
    const found = ballAt(e.clientX, e.clientY, 9); // more than shows the hand, so a hand never misses
    if (!found) return;
    e.preventDefault(); // no text is selected while it is carried
    found.p.balls.splice(found.p.balls.indexOf(found.q), 1);
    found.p.stale = true;
    held = { x: e.clientX, y: e.clientY, t: e.timeStamp, vx: 0, vy: 0, r: found.q.r, turn: found.q.turn };
    document.documentElement.style.cursor = 'grabbing';
  });
})();
