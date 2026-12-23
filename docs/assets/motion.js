// Motion that follows the scroll position. Everything here is decoration: without it, and
// with reduced motion, the page is complete and still.
//
// 1. Lights: a field of small lights around the server. They turn green when the VPN is on.
// 2. Dive: scrolling on from the first screen flies through the ring of the server.
// 3. Cable: from there one lit cable runs down the page, with a lamp at every section.
// 4. Packets: traffic in the pool, which takes another way when a server is switched off.
(() => {
  if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
  const $ = (selector) => document.querySelector(selector);
  const clamp = (value, low = 0, high = 1) => Math.min(high, Math.max(low, value));
  const smooth = (value) => value * value * (3 - 2 * value);
  const page = document.documentElement;
  page.classList.add("moves");

  function canvasOn(parent, name) {
    const canvas = document.createElement("canvas");
    canvas.className = name;
    canvas.setAttribute("aria-hidden", "true");
    parent.prepend(canvas);
    const pen = canvas.getContext("2d");
    return {
      canvas, pen, width: 0, height: 0,
      fit() {
        const ratio = Math.min(1.5, window.devicePixelRatio || 1);
        this.width = canvas.clientWidth;
        this.height = canvas.clientHeight;
        canvas.width = this.width * ratio;
        canvas.height = this.height * ratio;
        pen.setTransform(ratio, 0, 0, ratio, 0, 0);
      },
    };
  }
  // Draws while the element can be seen, and never otherwise.
  function whileSeen(element, draw) {
    let frame = 0;
    let before = 0;
    const loop = (now) => {
      draw(now, Math.min(50, now - before));
      before = now;
      frame = requestAnimationFrame(loop);
    };
    new IntersectionObserver(([entry]) => {
      cancelAnimationFrame(frame);
      frame = 0;
      if (entry.isIntersecting) {
        before = performance.now();
        frame = requestAnimationFrame(loop);
      }
    }).observe(element);
  }

  // ---- 1 and 2. The first screen.
  const hero = $(".hero");
  const stage = $(".hero-stage");
  const route = $("#route");
  const ring = $(".server");
  const flight = $(".hero-flight");
  const sky = canvasOn(stage, "sky");
  const view = { top: 0, runway: 0, stick: 0, x: 0, y: 0, deep: 1 };
  let dive = 0;

  const lights = Array.from({ length: window.innerWidth < 700 ? 120 : 260 }, (_, i) => {
    const angle = i * 2.39996;
    const far = 0.16 + 0.84 * Math.sqrt(((i * 7919) % 1000) / 1000);
    return { x: Math.cos(angle) * far, y: Math.sin(angle) * far, z: ((i * 5381) % 997) / 997, size: 0.7 + ((i * 31) % 10) / 9, green: i % 3 === 0 };
  });
  let wave = -1;
  let glow = 0;
  let travelled = 0;
  new MutationObserver(() => { if (route.dataset.state === "on") wave = 0; }).observe(route, { attributeFilter: ["data-state"] });

  function drawSky(now, passed) {
    const { pen, width, height } = sky;
    const on = route.dataset.state === "on";
    glow += ((on ? 1 : 0) - glow) * 0.05;
    if (wave >= 0) wave += passed / 1100;
    if (wave > 1.4) wave = -1;
    travelled += passed * (0.000012 + glow * 0.00003);
    const centreX = view.x + (width / 2 - view.x) * smooth(clamp(dive * 1.6));
    const centreY = view.y + (view.stick + window.innerHeight / 2 - view.y) * smooth(clamp(dive * 1.6));
    const reach = Math.hypot(width, height) * 0.62;
    pen.clearRect(0, 0, width, height);
    for (const light of lights) {
      const depth = 1 - ((light.z + travelled + dive * 1.5) % 1);
      const scale = 0.32 / (depth + 0.12);
      const x = centreX + light.x * reach * scale;
      const y = centreY + light.y * reach * scale;
      if (x < -4 || y < -4 || x > width + 4 || y > height + 4) continue;
      const distance = Math.hypot(x - centreX, y - centreY) / reach;
      const lit = wave >= 0 ? clamp(1 - Math.abs(distance - wave) * 7) : 0;
      const alpha = (clamp((1 - depth) * 1.7) * (0.42 + 0.5 * dive) + lit * 0.7) * (1 - 0.86 * smooth(clamp((dive - 0.72) * 5)));
      const size = light.size * (0.75 + scale * 0.85) * (1 + lit);
      pen.globalAlpha = clamp(alpha);
      pen.strokeStyle = pen.fillStyle = lit > 0.1 || (light.green && glow > 0.5) ? "#2fd98b" : "#9db4ff";
      if (dive > 0.12) {
        // At speed a light becomes a line that points away from the ring.
        const tail = 1 - 0.17 * clamp(dive * 1.4);
        pen.lineWidth = size * 1.5;
        pen.beginPath();
        pen.moveTo(centreX + (x - centreX) * tail, centreY + (y - centreY) * tail);
        pen.lineTo(x, y);
        pen.stroke();
      } else {
        pen.beginPath();
        pen.arc(x, y, size, 0, 7);
        pen.fill();
        if (size > 1.7 || lit > 0.2) {
          pen.globalAlpha = clamp(alpha) * 0.16;
          pen.beginPath();
          pen.arc(x, y, size * 4, 0, 7);
          pen.fill();
        }
      }
    }
    pen.globalAlpha = 1;
  }

  function fly(scroll) {
    const next = clamp((scroll - view.top) / view.runway);
    if (next === dive) return;
    // The way leads through the server, so the VPN is on for as long as the flight lasts.
    if ((dive === 0) !== (next === 0)) route.dispatchEvent(new CustomEvent("flight", { detail: next > 0 }));
    dive = next;
    const move = smooth(clamp(dive * 1.6));
    const x = (sky.width / 2 - view.x) * move;
    const y = (view.stick + window.innerHeight / 2 - view.y) * move;
    flight.style.transform = dive ? `translate(${x}px, ${y}px) scale(${Math.exp(Math.log(view.deep) * dive)})` : "";
    stage.style.setProperty("--near", clamp(1 - dive * 4.5).toFixed(3));
    stage.style.setProperty("--ring", clamp((1 - dive) * 6).toFixed(3));
    stage.classList.toggle("is-flying", dive > 0.05);
  }
  // Somebody who comes back with the keyboard must see what has the focus.
  stage.addEventListener("focusin", () => { if (dive > 0.05) window.scrollTo({ top: view.top, behavior: "instant" }); });

  // ---- 3. The cable.
  const main = $("main");
  const how = $("#how");
  const steps = $(".steps");
  const cable = document.createElement("div");
  cable.className = "cable";
  cable.setAttribute("aria-hidden", "true");
  cable.innerHTML = '<svg class="cable-dark"><path/><path/></svg><div class="cable-lit"><svg><path/><path/><path/></svg></div><i class="cable-head"></i>';
  main.append(cable);
  const lit = cable.querySelector(".cable-lit");
  const head = cable.querySelector(".cable-head");
  const headings = [...main.querySelectorAll("section h2")].map((title) => {
    const lamp = document.createElement("b");
    lamp.className = "cable-lamp";
    cable.append(lamp);
    return { title, lamp, y: 0 };
  });
  const line = { start: 0, end: 0, side: 0, rail: 0, turns: [] };
  const xAt = (y) => line.turns.reduce((x, [from, to, a, b]) => (y <= from ? x : a + (b - a) * smooth(clamp((y - from) / (to - from)))), line.side);

  // ---- Elements that move a little with the scroll.
  const film = $(".film-frame");
  const field = $(".access");
  const drift = [[$(".shot-wide"), 26], [$(".shot-side"), -34], [$('.access [data-phone="ios"]'), 30], [$('.access [data-phone="android"]'), -30]]
    .filter(([element]) => element).map(([element, by]) => ({ element, by, y: 0, height: 0 }));
  const place = { film: 0, field: 0 };
  const topOf = (element) => {
    let y = 0;
    for (let node = element; node; node = node.offsetParent) y += node.offsetTop;
    return y;
  };

  function measure() {
    const tall = window.innerHeight;
    const wide = window.innerWidth > 940;
    // First screen: stay until its bottom edge is reached, then fly for most of a screen.
    const height = stage.offsetHeight;
    view.stick = Math.max(0, height - tall);
    view.runway = tall * 1.1;
    view.top = topOf(hero) + view.stick;
    hero.style.height = `${height + view.runway}px`;
    stage.style.top = `${-view.stick}px`;
    // Offsets ignore transforms, so the place is right in the middle of any movement.
    const [across, down] = wide ? [72 / 114, 0.5] : [0.5, 44 / 114];
    view.x = ring.offsetWidth * across;
    view.y = ring.offsetHeight * down;
    for (let node = ring; node && node !== stage; node = node.offsetParent) {
      view.x += node.offsetLeft;
      view.y += node.offsetTop;
    }
    view.deep = (Math.hypot(window.innerWidth, tall) * 0.62) / (ring.offsetHeight * (wide ? 0.26 : 0.23));
    flight.style.transformOrigin = `${view.x - flight.offsetLeft}px ${view.y - flight.offsetTop}px`;
    sky.fit();

    const from = topOf(main);
    const left = steps.getBoundingClientRect().left;
    line.side = wide ? Math.max(13, Math.min(left - 34, left / 2 + 4)) : 9;
    line.rail = wide ? left + 28 : line.side;
    line.start = topOf(how) - from + tall * 0.12;
    line.end = main.offsetHeight - 40;
    const first = topOf(steps) - from + Math.min(tall * 0.3, 280);
    const last = topOf(steps) - from + steps.offsetHeight - Math.min(tall * 0.3, 280);
    line.turns = wide ? [[first - 190, first - 20, line.side, line.rail], [last + 20, last + 190, line.rail, line.side]] : [];
    const width = Math.ceil(line.rail + 30);
    lit.style.height = `${main.offsetHeight}px`;
    let path = `M${line.side} ${line.start}`;
    for (const [a, b] of line.turns) for (let y = a; y <= b; y += 10) path += `L${xAt(y).toFixed(1)} ${y}`;
    path += `V${line.end}`;
    cable.querySelectorAll("svg").forEach((svg) => {
      svg.setAttribute("width", width);
      svg.setAttribute("height", main.offsetHeight);
      svg.querySelectorAll("path").forEach((element) => element.setAttribute("d", path));
    });
    for (const item of headings) {
      item.y = topOf(item.title) - from + Math.min(40, item.title.offsetHeight / 2);
      item.lamp.style.transform = `translate(${xAt(item.y)}px, ${item.y}px)`;
    }
    place.from = from;
    place.film = topOf(film);
    place.field = topOf(field);
    for (const item of drift) {
      item.y = topOf(item.element);
      item.height = item.element.offsetHeight;
    }
  }

  function follow() {
    const scroll = window.scrollY;
    const tall = window.innerHeight;
    fly(scroll);
    const y = Math.min(line.end, scroll - place.from + tall * 0.62);
    lit.style.clipPath = `inset(0 0 ${Math.max(0, main.offsetHeight - y)}px 0)`;
    head.style.transform = `translate(${xAt(y)}px, ${y}px)`;
    cable.classList.toggle("is-running", y > line.start);
    for (const { lamp, y: at } of headings) lamp.classList.toggle("is-lit", y >= at);
    // The recording lies back and stands up as it comes closer.
    const near = clamp((scroll + tall - place.film) / (tall * 0.75));
    film.style.transform = near < 1 ? `perspective(1400px) rotateX(${(1 - smooth(near)) * 26}deg) scale(${0.88 + 0.12 * near})` : "";
    const open = clamp((scroll + tall - place.field) / (tall * 0.6));
    field.style.clipPath = open < 1 ? `inset(0 ${(1 - smooth(open)) * 9}% round ${(1 - open) * 72}px)` : "";
    if (window.innerWidth > 940) {
      for (const { element, by, y: at, height } of drift) {
        const middle = clamp((at + height / 2 - scroll - tall / 2) / tall, -1, 1);
        element.style.transform = `translateY(${(middle * by).toFixed(1)}px)`;
      }
    }
  }
  let queued = false;
  const queue = () => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => {
      queued = false;
      follow();
    });
  };
  const again = () => {
    measure();
    follow();
  };
  window.addEventListener("scroll", queue, { passive: true });
  new ResizeObserver(again).observe(main);
  window.addEventListener("resize", again);
  document.fonts?.ready.then(again);
  whileSeen(hero, drawSky);

  // ---- 4. The pool.
  const pool = $("#pool");
  const wires = canvasOn(pool, "packets");
  const fit = () => wires.fit();
  new ResizeObserver(fit).observe(pool);
  const packets = [];
  let since = 0;
  let turn = 0;
  const bend = (t, a, b, c, d) => (1 - t) ** 3 * a + 3 * (1 - t) ** 2 * t * b + 3 * (1 - t) * t * t * c + t ** 3 * d;
  // The same curves as the drawing under it, in percent of the pool.
  function spot({ way, t }) {
    if (t < 0.4) return [(t / 0.4) * 34, 50];
    const part = (t - 0.4) / 0.6;
    return [bend(part, 34, 52, 48, 66), bend(part, 50, 50, way === "de" ? 22 : 78, way === "de" ? 22 : 78)];
  }
  whileSeen(pool, (now, passed) => {
    const { pen, width, height } = wires;
    const open = ["de", "fi"].filter((name) => pool.dataset[name] === "on");
    since += passed;
    if (since > 260) {
      since = 0;
      packets.push({ way: open[(turn += 1) % open.length], t: 0, back: false });
    }
    pen.clearRect(0, 0, width, height);
    for (let i = packets.length - 1; i >= 0; i -= 1) {
      const packet = packets[i];
      packet.t += (passed / 2100) * (packet.back ? -1 : 1);
      // What has not left the entry yet can still be sent to the other server.
      if (packet.t < 0.4 && !packet.back) packet.way = open.includes(packet.way) ? packet.way : open[0];
      if (!packet.back && packet.t >= 0.36 && !packet.way) packet.t = 0.36;
      if (packet.way && !open.includes(packet.way) && packet.t > 0.4) packet.lost = (packet.lost || 0) + passed;
      if (packet.t >= 1) packet.back = true;
      if (packet.t < 0 || packet.lost > 260 || (!packet.way && packets.length > 9)) {
        packets.splice(i, 1);
        continue;
      }
      const [x, y] = spot(packet);
      pen.fillStyle = packet.lost || !packet.way ? "#ffb020" : "#2fd98b";
      for (const [size, alpha] of [[9, 0.16], [4, 1]]) {
        pen.globalAlpha = alpha * (packet.lost ? 1 - packet.lost / 260 : 1);
        pen.beginPath();
        pen.arc((x / 100) * width, (y / 100) * height, size, 0, 7);
        pen.fill();
      }
    }
    pen.globalAlpha = 1;
  });

  // Lamps in lists light up once, one after another.
  const once = new IntersectionObserver((entries) => entries.forEach((entry) => {
    if (!entry.isIntersecting) return;
    entry.target.classList.add("is-lit");
    once.unobserve(entry.target);
  }), { rootMargin: "0px 0px -22% 0px" });
  document.querySelectorAll(".duties > div, .place").forEach((element) => once.observe(element));
})();
