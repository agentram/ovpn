// Landing page behaviour. Without this script the page shows its final states.
(() => {
  const $ = (selector, root = document) => root.querySelector(selector);
  const $$ = (selector, root = document) => [...root.querySelectorAll(selector)];
  const still = window.matchMedia("(prefers-reduced-motion: reduce)");

  // Animations run only while they can be seen.
  const seen = new IntersectionObserver((entries) => {
    entries.forEach((entry) => entry.target.classList.toggle("in-view", entry.isIntersecting));
  });
  [$("#route"), $("#pool")].forEach((element) => seen.observe(element));

  // ---- Hero: one button changes what everybody on the way can see.
  const route = $("#route");
  const orb = $("#orb");
  const words = {
    off: ["Connect", "Not connected", "Tap to turn on the VPN"],
    busy: ["Cancel", "Connecting…", "Reaching the server"],
    on: ["Disconnect", "VPN is on", "Internet works"],
  };
  let pending = 0;
  function show(state) {
    clearTimeout(pending);
    route.dataset.state = state;
    const [label, verdict, detail] = words[state];
    $("#orb-label").textContent = label;
    $("#phone-verdict").textContent = verdict;
    $("#phone-detail").textContent = detail;
  }
  function connect() {
    if (still.matches) return show("on");
    show("busy");
    pending = setTimeout(show, 1100, "on");
  }
  let touched = false;
  orb.addEventListener("click", () => {
    touched = true;
    if (route.dataset.state === "off") connect();
    else show("off");
  });
  // During the flight through the server the VPN is on; afterwards it is as it was left.
  let left = "";
  route.addEventListener("flight", ({ detail: flying }) => {
    touched = true;
    if (flying) {
      left = route.dataset.state;
      show("on");
    } else if (left === "off") show("off");
  });
  if (!still.matches) {
    // Tell the story once: start open, then connect when the scene is on screen.
    show("off");
    const once = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) return;
      once.disconnect();
      setTimeout(() => !touched && connect(), 2600);
    }, { threshold: 0.45 });
    once.observe(route);
  }

  // ---- Steps: the step in the middle of the screen picks the stage.
  const steps = $$(".step");
  const stages = $$(".stage");
  const rail = $(".rail");
  let active = -1;

  // Type the commands once, the first time a stage is shown. The text stays in the page.
  function type(stage) {
    if (still.matches || stage.dataset.typed) return;
    stage.dataset.typed = "yes";
    const parts = $$(".cmd, .out", stage);
    stage.classList.add("is-typing");
    parts.forEach((part) => part.classList.contains("out") && part.classList.add("wait"));
    const commands = new Map(parts.filter((part) => part.classList.contains("cmd")).map((part) => {
      const text = part.textContent;
      const rest = document.createElement("span");
      rest.className = "rest";
      rest.textContent = text;
      part.replaceChildren(document.createTextNode(""), rest);
      return [part, text];
    }));
    const done = () => {
      commands.forEach((text, part) => part.replaceChildren(text));
      stage.classList.remove("is-typing");
      parts.forEach((part) => part.classList.remove("wait"));
    };
    let index = 0;
    const next = () => {
      const part = parts[index++];
      if (!part) return done();
      if (!commands.has(part)) {
        part.classList.remove("wait");
        return setTimeout(next, 90);
      }
      const text = commands.get(part);
      let at = 0;
      const tick = () => {
        at = Math.min(text.length, at + 3);
        part.firstChild.data = text.slice(0, at);
        part.lastChild.textContent = text.slice(at);
        if (at < text.length) requestAnimationFrame(tick);
        else setTimeout(next, 420);
      };
      tick();
    };
    next();
  }

  function activate(index) {
    if (index === active) return;
    active = index;
    steps.forEach((step, i) => {
      step.classList.toggle("is-active", i === index);
      step.classList.toggle("is-done", i <= index);
    });
    stages.forEach((stage, i) => stage.classList.toggle("is-active", i === index));
  }

  const wide = window.matchMedia("(min-width: 941px)");
  let queued = false;
  function follow() {
    queued = false;
    const middle = window.innerHeight * 0.55;
    const centres = steps.map((step) => {
      const box = step.getBoundingClientRect();
      return box.top + box.height / 2;
    });
    activate(Math.max(0, centres.findLastIndex((y) => y - window.innerHeight * 0.22 < middle)));
    const span = centres.at(-1) - centres[0];
    rail.style.setProperty("--done", Math.min(1, Math.max(0, (middle - centres[0]) / span)).toFixed(4));
    if (wide.matches && centres[0] < window.innerHeight * 0.95) type(stages[active]);
  }
  const queue = () => {
    if (!queued) {
      queued = true;
      requestAnimationFrame(follow);
    }
  };
  window.addEventListener("scroll", queue, { passive: true });
  window.addEventListener("resize", queue);
  follow();
  const inline = new IntersectionObserver((entries) => {
    entries.forEach((entry) => {
      if (entry.isIntersecting && !wide.matches) type(entry.target);
    });
  }, { threshold: 0.35 });
  stages.forEach((stage) => inline.observe(stage));

  // ---- Desk recording: narrow screens get the panel only, large enough to read.
  const film = $("#film");
  const toggle = $(".film-toggle");
  const chapters = $$(".chapters button");
  const narrow = window.matchMedia("(max-width: 620px)");
  const cut = 1.8; // seconds removed from the start of the narrow recording
  let paused = still.matches; // the viewer's choice, or no autoplay with reduced motion
  let offset = 0;
  function source() {
    const name = narrow.matches ? "add-person-narrow" : "add-person";
    offset = narrow.matches ? cut : 0;
    const [mp4, webm] = $$("source", film);
    if (mp4.src.endsWith(`/${name}.mp4`)) return;
    mp4.src = `assets/desk/${name}.mp4`;
    webm.src = `assets/desk/${name}.webm`;
    film.poster = `assets/desk/${name}.webp`;
    film.width = narrow.matches ? 760 : 1440;
    film.height = narrow.matches ? 920 : 900;
    film.load();
  }
  const play = () => film.play().catch(() => {});
  function mark() {
    const now = film.currentTime + offset + 0.05;
    const current = chapters.findLastIndex((button) => Number(button.dataset.at) <= now);
    chapters.forEach((button, i) => button.setAttribute("aria-current", String(i === current && film.currentTime > 0)));
  }
  source();
  narrow.addEventListener("change", source);
  film.loop = true;
  toggle.hidden = false;
  film.addEventListener("play", () => { toggle.textContent = "Pause"; });
  film.addEventListener("pause", () => { toggle.textContent = "Play"; });
  film.addEventListener("timeupdate", mark);
  toggle.addEventListener("click", () => {
    paused = !film.paused;
    if (paused) film.pause();
    else play();
  });
  chapters.forEach((button) => button.addEventListener("click", () => {
    paused = false;
    const at = Math.max(0, Number(button.dataset.at) - offset);
    const go = () => {
      film.currentTime = at;
      play();
    };
    if (film.readyState) go();
    else {
      film.addEventListener("loadedmetadata", go, { once: true });
      film.load();
    }
  }));
  new IntersectionObserver(([entry]) => {
    if (entry.isIntersecting && !paused) play();
    else if (!entry.isIntersecting) film.pause();
  }, { threshold: 0.4 }).observe(film);

  // ---- Ways to share: tabs with arrow keys.
  const tabs = $$('[role="tab"]');
  function choose(tab, focus) {
    tabs.forEach((other) => {
      const selected = other === tab;
      other.setAttribute("aria-selected", String(selected));
      other.tabIndex = selected ? 0 : -1;
      document.getElementById(other.getAttribute("aria-controls")).hidden = !selected;
    });
    if (focus) tab.focus();
  }
  tabs.forEach((tab, i) => {
    tab.addEventListener("click", () => choose(tab));
    tab.addEventListener("keydown", (event) => {
      const move = { ArrowDown: i + 1, ArrowRight: i + 1, ArrowUp: i - 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[event.key];
      if (move === undefined) return;
      event.preventDefault();
      choose(tabs[(move + tabs.length) % tabs.length], true);
    });
  });

  // ---- Pool: switch servers off and see where new connections go.
  const pool = $("#pool");
  $$(".pool-node[data-node]", pool).forEach((button) => button.addEventListener("click", () => {
    const on = button.getAttribute("aria-checked") !== "true";
    button.setAttribute("aria-checked", String(on));
    pool.dataset[button.dataset.node] = on ? "on" : "off";
    const { de, fi } = pool.dataset;
    $(".pool-status", pool).textContent =
      de === "on" && fi === "on" ? "Both servers take connections."
      : de === "on" ? "helsinki is off. New connections go to frankfurt."
      : fi === "on" ? "frankfurt is off. New connections go to helsinki."
      : "Both are off, so this traffic stops. It never leaves unprotected.";
  }));

  // ---- Copy buttons.
  $$(".copy").forEach((block) => {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = "Copy";
    button.setAttribute("aria-label", `Copy commands: ${block.closest("li").querySelector("h3").textContent}`);
    button.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText($("code", block).textContent);
        button.textContent = "Copied";
      } catch {
        button.textContent = "Select it";
        getSelection().selectAllChildren($("code", block));
      }
      setTimeout(() => { button.textContent = "Copy"; }, 2000);
    });
    block.prepend(button);
  });
})();
