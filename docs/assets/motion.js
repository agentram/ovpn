// The line that starts at the phone of the first screen and runs down the page as a cable,
// with a lamp at every section. It lights up as far as the reader has come. Everything here
// is decoration; with reduced motion the line is simply there, lit and still.
(() => {
  const still = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  const $ = (selector) => document.querySelector(selector);
  const clamp = (value, low = 0, high = 1) => Math.min(high, Math.max(low, value));
  const smooth = (value) => value * value * (3 - 2 * value);
  document.documentElement.classList.add("moves");

  const main = $("main");
  const steps = $(".steps");
  const phone = $(".phone");
  const facts = $(".facts");
  const cable = document.createElement("div");
  cable.className = "cable";
  cable.setAttribute("aria-hidden", "true");
  cable.innerHTML = '<svg class="cable-dark"><path/></svg><div class="cable-lit"><svg><path/><path class="lights"/></svg></div>';
  main.prepend(cable);
  const lit = cable.querySelector(".cable-lit");
  if (!still) cable.classList.add("in-view");
  const headings = [...main.querySelectorAll("section:not(.hero) h2")].map((title) => {
    const lamp = document.createElement("b");
    lamp.className = "cable-lamp";
    cable.append(lamp);
    return { title, lamp, y: 0 };
  });

  // The line changes sides in soft bends: [from, to, x before, x after].
  const line = { start: 0, end: 0, x: 0, turns: [] };
  const xAt = (y) => line.turns.reduce((x, [from, to, a, b]) => (y <= from ? x : a + (b - a) * smooth(clamp((y - from) / (to - from)))), line.x);
  const place = (element) => {
    const [box, from] = [element.getBoundingClientRect(), main.getBoundingClientRect()];
    return { left: box.left - from.left, top: box.top - from.top, width: box.width, height: box.height };
  };

  function measure() {
    const wide = document.documentElement.clientWidth > 940;
    const [handset, list] = [place(phone), place(steps)];
    const side = wide ? Math.max(12, Math.min(list.left - 34, list.left / 2 + 4)) : 9;
    line.x = handset.left + handset.width / 2;
    line.start = handset.top + handset.height + 4;
    line.turns = [[line.start + 4, place(facts).top - 6, line.x, side]];
    if (wide) {
      const rail = list.left + 28;
      line.turns.push([list.top + 10, list.top + 160, side, rail], [list.top + list.height - 160, list.top + list.height - 10, rail, side]);
    }
    for (const item of headings) {
      const box = place(item.title);
      item.y = box.top + Math.min(40, box.height / 2);
      item.lamp.style.transform = `translate(${xAt(item.y)}px, ${item.y}px)`;
    }
    line.end = headings[headings.length - 1].y;
    let path = `M${line.x} ${line.start}`;
    let y = line.start;
    for (const [from, to] of line.turns) {
      path += `V${from}`;
      for (y = from; y < to; y += 6) path += `L${xAt(y).toFixed(1)} ${y.toFixed(1)}`;
      path += `L${xAt(to).toFixed(1)} ${to}`;
    }
    path += `V${line.end}`;
    const width = Math.ceil(wide ? Math.max(line.x, list.left + 60) : line.x + 12);
    lit.style.width = `${width}px`;
    lit.style.height = `${main.offsetHeight}px`;
    cable.querySelectorAll("svg").forEach((svg) => {
      svg.setAttribute("width", width);
      svg.setAttribute("height", main.offsetHeight);
      svg.querySelectorAll("path").forEach((element) => element.setAttribute("d", path));
    });
  }

  // The light follows the scroll position softly instead of jumping with the wheel.
  let shown = 0;
  let frame = 0;
  let last = 0;
  const target = () => (still ? line.end : clamp(window.scrollY - main.offsetTop + document.documentElement.clientHeight * 0.62, line.start, line.end));
  function draw() {
    lit.style.clipPath = `inset(0 0 ${Math.max(0, main.offsetHeight - shown)}px 0)`;
    for (const { lamp, y } of headings) lamp.classList.toggle("is-lit", y <= shown + 1);
  }
  // By time, not by frame: the same speed on a screen with 120 Hz.
  function step(now) {
    const left = target() - shown;
    const near = Math.abs(left) < 0.5;
    shown += near ? left : left * (1 - Math.exp(-Math.min(50, now - (last || now - 16)) / 110));
    last = near ? 0 : now;
    draw();
    frame = near ? 0 : requestAnimationFrame(step);
  }
  const follow = () => { frame ||= requestAnimationFrame(step); };
  function again() {
    measure();
    if (!shown || still) {
      shown = target();
      draw();
    }
    follow();
  }
  window.addEventListener("scroll", follow, { passive: true });
  new ResizeObserver(again).observe(main);
  document.fonts?.ready.then(again);

  // Lamps in lists light up once, one after another.
  const once = new IntersectionObserver((entries) => entries.forEach((entry) => {
    if (!entry.isIntersecting) return;
    entry.target.classList.add("is-lit");
    once.unobserve(entry.target);
  }), { rootMargin: "0px 0px -22% 0px" });
  document.querySelectorAll(".duties > div, .phases > li").forEach((element) => once.observe(element));
})();
