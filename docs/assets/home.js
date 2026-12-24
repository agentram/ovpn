// Landing page behaviour. Without this script the page shows its final states.
(() => {
  const assets = new URL(".", document.currentScript.src).href;
  const $ = (selector, root = document) => root.querySelector(selector);
  const $$ = (selector, root = document) => [...root.querySelectorAll(selector)];
  const still = window.matchMedia("(prefers-reduced-motion: reduce)");
  // The height without the address bar of a phone, which comes and goes while scrolling.
  const screenHeight = () => document.documentElement.clientHeight;
  const lastIndex = (list, test) => list.reduce((found, item, i) => (test(item) ? i : found), -1);

  // Animations run only while they can be seen.
  const seen = new IntersectionObserver((entries) => {
    entries.forEach((entry) => entry.target.classList.toggle("in-view", entry.isIntersecting));
  });
  [$("#route"), $("#pool")].forEach((element) => seen.observe(element));

  // ---- First screen: the switch holds the state, the button on the phone sets it, and the
  // styles do the rest. It changes by itself once, when there was time to read the first state.
  const [off, on] = [$("#vpn-off"), $("#vpn-on")];
  let touched = still.matches;
  $("#orb").addEventListener("click", () => { (on.checked ? off : on).checked = true; });
  ["pointerdown", "keydown", "change"].forEach((name) => {
    [$("#route"), $(".vpn-switch")].forEach((element) => element.addEventListener(name, () => { touched = true; }));
  });
  if (!touched) {
    const once = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) return;
      once.disconnect();
      setTimeout(() => { if (!touched) on.checked = true; }, 2600);
    }, { threshold: 0.45 });
    once.observe($("#route"));
  }

  // ---- Steps: the step in the middle of the screen picks the stage.
  const steps = $$(".step");
  const stages = $$(".stage");
  let active = -1;

  // Type the commands once, the first time a stage is shown. It takes the same time on
  // every screen, and a reader who moves on finds the text complete.
  const typing = new Map();
  function type(stage) {
    if (still.matches || stage.dataset.typed) return;
    stage.dataset.typed = "yes";
    const parts = $$(".cmd, .out", stage);
    const commands = new Map(parts.filter((part) => part.classList.contains("cmd")).map((part) => [part, part.textContent]));
    // When every command and every answer begins, in milliseconds.
    let total = 0;
    const plan = parts.map((part) => {
      const [at, takes] = [total, commands.has(part) ? Math.min(600, commands.get(part).length * 14) : 0];
      total += takes + (commands.has(part) ? 180 : 60);
      return { part, at, takes };
    });
    stage.classList.add("is-typing");
    for (const { part } of plan) {
      if (!commands.has(part)) {
        part.classList.add("wait");
        continue;
      }
      const rest = document.createElement("span");
      rest.className = "rest";
      rest.textContent = commands.get(part);
      part.replaceChildren(document.createTextNode(""), rest);
    }
    const finish = () => {
      cancelAnimationFrame(typing.get(stage)?.frame);
      typing.delete(stage);
      commands.forEach((text, part) => part.replaceChildren(text));
      parts.forEach((part) => part.classList.remove("wait"));
      stage.classList.remove("is-typing");
    };
    const job = { finish, frame: 0 };
    typing.set(stage, job);
    let begun;
    const tick = (now) => {
      begun ??= now;
      const time = now - begun;
      if (time >= total) return finish();
      for (const { part, at, takes } of plan) {
        if (!commands.has(part)) part.classList.toggle("wait", time < at);
        else {
          const text = commands.get(part);
          const shown = Math.round(text.length * Math.min(1, Math.max(0, (time - at) / takes)));
          part.firstChild.data = text.slice(0, shown);
          part.lastChild.textContent = text.slice(shown);
        }
      }
      job.frame = requestAnimationFrame(tick);
    };
    job.frame = requestAnimationFrame(tick);
  }

  function activate(index) {
    if (index === active) return;
    typing.get(stages[active])?.finish();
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
    const middle = screenHeight() * 0.55;
    const centres = steps.map((step) => {
      const box = step.getBoundingClientRect();
      return box.top + box.height / 2;
    });
    activate(Math.max(0, lastIndex(centres, (y) => y - screenHeight() * 0.22 < middle)));
    if (wide.matches && centres[0] < screenHeight() * 0.95) type(stages[active]);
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
  let paused = still.matches; // the viewer's choice, or no autoplay with reduced motion
  function source() {
    const name = narrow.matches ? "add-person-narrow" : "add-person";
    const [mp4, webm] = $$("source", film);
    if (mp4.src.endsWith(`/${name}.mp4`)) return;
    mp4.src = `${assets}desk/${name}.mp4`;
    webm.src = `${assets}desk/${name}.webm`;
    film.poster = `${assets}desk/${name}.webp`;
    film.width = narrow.matches ? 760 : 1440;
    film.height = narrow.matches ? 920 : 900;
    film.load();
  }
  const play = () => film.play().catch(() => {});
  function mark() {
    const now = film.currentTime + 0.05;
    const current = lastIndex(chapters, (button) => Number(button.dataset.at) <= now);
    chapters.forEach((button, i) => button.setAttribute("aria-current", String(i === current && film.currentTime > 0)));
  }
  source();
  narrow.addEventListener("change", source);
  film.loop = true;
  toggle.hidden = false;
  film.addEventListener("play", () => { toggle.textContent = t("Pause"); });
  film.addEventListener("pause", () => { toggle.textContent = t("Play"); });
  film.addEventListener("timeupdate", mark);
  toggle.addEventListener("click", () => {
    paused = !film.paused;
    if (paused) film.pause();
    else play();
  });
  chapters.forEach((button) => button.addEventListener("click", () => {
    paused = false;
    // On a phone the recording may be above the screen.
    if (film.getBoundingClientRect().top < 72) film.scrollIntoView({ block: "center" });
    const at = Number(button.dataset.at);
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
      const panel = document.getElementById(other.getAttribute("aria-controls"));
      panel.hidden = false;
      panel.classList.toggle("is-away", !selected);
    });
    if (focus) tab.focus();
  }
  choose(tabs[0]);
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
  // ---- Subscription: a server that is switched on arrives in the app, one that is off leaves.
  const share = $(".share");
  $$("button", share).forEach((button) => button.addEventListener("click", () => {
    const on = button.getAttribute("aria-checked") !== "true";
    button.setAttribute("aria-checked", String(on));
    const entry = $(`.share-app [data-server="${button.dataset.server}"]`, share);
    entry.hidden = !on;
    entry.classList.toggle("is-new", on);
    const count = $$('[aria-checked="true"]', share).length;
    $(".share-status", share).textContent =
      !count ? t("The list is empty. The link stays valid for the next server.")
      : on ? t("{name} is in the list now. The link is the same.", { name: button.dataset.server })
      : t("{name} left the list. The link is the same.", { name: button.dataset.server });
  }));

  const pool = $("#pool");
  $$(".pool-node[data-node]", pool).forEach((button) => button.addEventListener("click", () => {
    const on = button.getAttribute("aria-checked") !== "true";
    button.setAttribute("aria-checked", String(on));
    pool.dataset[button.dataset.node] = on ? "on" : "off";
    const { de, fi } = pool.dataset;
    $(".pool-status", pool).textContent =
      de === "on" && fi === "on" ? t("Both servers take connections.")
      : de === "on" ? t("{off} is off. New connections go to {on}.", { off: "helsinki", on: "frankfurt" })
      : fi === "on" ? t("{off} is off. New connections go to {on}.", { off: "frankfurt", on: "helsinki" })
      : t("Both are off, so this traffic stops. The entry server does not send it out by itself.");
  }));

  // ---- Copy buttons.
  $$(".copy").forEach((block) => {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = t("Copy");
    button.setAttribute("aria-label", `${t("Copy commands")}: ${block.closest("li").querySelector("h3").textContent}`);
    button.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText($("code", block).textContent);
        button.textContent = t("Copied");
      } catch {
        button.textContent = t("Select it");
        getSelection().selectAllChildren($("code", block));
      }
      setTimeout(() => { button.textContent = t("Copy"); }, 2000);
    });
    block.prepend(button);
  });
})();
