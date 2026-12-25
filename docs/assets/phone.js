// Interactive XrayKeeper Tunnel phones. Words and layout follow the real apps; servers are made up.
// Every <div data-phone="ios|android"> holds a picture, which stays when scripts are off.
(() => {
  const still = window.matchMedia("(prefers-reduced-motion: reduce)");
  const icons = {
    power: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3v8M7.4 6.6a7.5 7.5 0 1 0 9.2 0"/></svg>',
    gear: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="2.8"/><circle cx="12" cy="12" r="6.4"/><circle class="teeth" cx="12" cy="12" r="8.5"/></svg>',
    sliders: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h8M18 7h2M4 17h2M12 17h8"/><circle cx="15" cy="7" r="2.5"/><circle cx="9" cy="17" r="2.5"/></svg>',
    qr: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h2v2h-2zM18 18h2v2h-2zM18 14h2M14 20h2"/></svg>',
    mark: '<svg viewBox="0 0 100 116" class="solid" aria-hidden="true"><use href="#mark"/></svg>',
    bars: '<svg viewBox="0 0 62 16" class="solid" aria-hidden="true"><path d="M0 11h3v4H0zM5 8h3v7H5zM10 5h3v10h-3zM15 2h3v13h-3zM24 6a11 11 0 0 1 14 0l-7 9zM44 3h14v10H44zM59.5 6h2v4h-2z"/></svg>',
  };
  const flag = (code) => `<svg class="flag" aria-hidden="true"><use href="#flag-${code}"/></svg>`;

  const systems = {
    ios: {
      brand: `<span class="p-brand">${icons.mark}XRAYKEEPER TUNNEL</span>`,
      menu: icons.gear,
      profiles: [["de", "Frankfurt · TLS"], ["fi", "Helsinki · REALITY"]],
      extra: ["nl", "Amsterdam · REALITY"],
      off: [t("Not connected"), t("Tap the button to turn on the VPN")],
      connecting: [t("Connecting…"), t("Reaching the server")],
      checking: [t("Connecting…"), t("Checking the internet through the VPN")],
      on: [t("VPN is on"), t("Internet works · checked just now")],
      switching: (name) => [t("Switching to {name}…", { name }), t("The VPN stays on while it switches")],
      add: t("Add access"),
      close: t("Done"),
    },
    android: {
      brand: '<span class="p-brand">XrayKeeper Tunnel</span>',
      menu: icons.sliders,
      profiles: [["de", "Frankfurt · REALITY"], ["fi", "Helsinki · TLS"]],
      extra: ["nl", "Amsterdam · REALITY"],
      off: [t("VPN is off"), t("Tap the button to turn on the VPN.")],
      connecting: [t("Connecting…"), t("Reaching the server. This takes up to 25 seconds.")],
      checking: [t("Checking the internet…"), t("Reaching the server. This takes up to 25 seconds.")],
      on: [t("VPN is on"), t("Internet works through the VPN.")],
      switching: () => [t("Changing profile…"), t("XrayKeeper Tunnel will switch to this profile while the VPN stays on.")],
      add: t("Add subscription"),
      close: t("Back"),
    },
  };

  function build(root) {
    const kind = root.dataset.phone;
    const system = systems[kind];
    const profiles = [...system.profiles];
    let chosen = 0;
    let state = "off";
    let timer = 0;
    let scanning = 0;
    let touched = false;

    root.dataset.theme ||= "dark";
    root.setAttribute("role", "group");
    root.setAttribute("aria-label", kind === "ios" ? t("XrayKeeper Tunnel on an iPhone: try it") : t("XrayKeeper Tunnel on an Android phone: try it"));
    root.innerHTML = `
      <div class="p-body"><div class="p-screen">
        <div class="p-bar" aria-hidden="true"><span>9:41</span><i></i>${icons.bars}</div>
        <div class="p-view" data-view="main">
          <div class="p-top">${system.brand}<button type="button" class="p-menu" data-go="settings" aria-label="${t("Settings")}">${system.menu}</button></div>
          <button type="button" class="p-orb">${icons.power}<span></span></button>
          <div class="p-status" role="status"><strong></strong><span></span></div>
          <div class="p-route"><span class="p-stop"><b class="lamp"></b>${t("This phone")}</span><i></i><span class="p-stop p-target"></span></div>
          <p class="p-caption"><span>${t("Profile")}</span><span class="p-count"></span></p>
          <div class="p-chips" role="group" aria-label="${t("Profile")}"></div>
          <button type="button" class="p-link" data-go="help">${t("Something not working?")}</button>
        </div>
        <div class="p-view" data-view="settings" hidden>
          <div class="p-top"><strong class="p-title">${t("Settings")}</strong><button type="button" class="p-link" data-go="main">${system.close}</button></div>
          <p class="p-section">${t("Access")}</p>
          <button type="button" class="p-row" data-go="add">${system.add}</button>
          <p class="p-section">${t("Appearance")}</p>
          <div class="p-segments" role="group" aria-label="${t("Theme")}"><button type="button" data-set="light">${t("Light")}</button><button type="button" data-set="dark">${t("Dark")}</button></div>
        </div>
        <div class="p-view p-add" data-view="add" hidden>
          <div class="p-seal">${icons.qr}</div>
          <strong class="p-title">${t("Add your access")}</strong>
          <p>${t("Scan the QR code or paste the code you received from the person who gave you access.")}</p>
          <button type="button" class="p-main" data-scan>${t("Scan QR code")}</button>
          <button type="button" class="p-second" data-paste>${t("Paste code or link")}</button>
          <button type="button" class="p-link" data-go="settings">${t("Cancel")}</button>
        </div>
        <div class="p-view p-add" data-view="scan" hidden>
          <div class="p-camera">${icons.qr}<i></i></div>
          <p role="status">${t("Point the camera at the QR code")}</p>
          <button type="button" class="p-link" data-go="add">${t("Cancel")}</button>
        </div>
        <div class="p-view p-add" data-view="help" hidden>
          <strong class="p-title">${t("Help")}</strong>
          <p class="p-advice"></p>
          <button type="button" class="p-main" data-other></button>
          <button type="button" class="p-link" data-go="main">${system.close}</button>
        </div>
      </div></div>`;
    const $ = (selector) => root.querySelector(selector);
    const orb = $(".p-orb");

    function draw(words) {
      const [verdict, detail] = words || system[state];
      root.dataset.state = state;
      const label = state === "off" ? t("Connect") : state === "on" ? t("Disconnect") : t("Cancel");
      orb.setAttribute("aria-label", label);
      orb.lastElementChild.textContent = label;
      $(".p-status strong").textContent = verdict;
      $(".p-status span").textContent = detail;
      const [code, name] = profiles[chosen];
      $(".p-target").innerHTML = `<b class="lamp"></b>${flag(code)}${name}`;
      $(".p-count").textContent = state === "on" ? t("Switches without turning off") : t("{count} available", { count: profiles.length });
      $(".p-advice").textContent = state === "on" ? t("If a page fails to open, try another profile.") : t("Tap Connect to turn on the VPN.");
      $("[data-other]").textContent = t("Try {name}", { name: profiles[(chosen + 1) % profiles.length][1] });
      root.querySelectorAll(".p-chips button").forEach((chip, i) => chip.setAttribute("aria-pressed", String(i === chosen)));
      root.querySelectorAll("[data-set]").forEach((button) => button.setAttribute("aria-pressed", String(button.dataset.set === root.dataset.theme)));
    }
    function chips() {
      $(".p-chips").innerHTML = profiles.map(([code, name]) => `<button type="button">${flag(code)}${name}</button>`).join("");
    }
    function set(next, words) {
      state = next;
      draw(words);
    }
    const after = (action, wait) => (still.matches ? action() : setTimeout(action, wait));
    const later = (action, wait) => {
      clearTimeout(timer);
      timer = after(action, wait);
    };
    function connect() {
      set("connecting");
      later(() => {
        set("checking");
        later(() => set("on"), 900);
      }, 1100);
    }
    function pick(index) {
      if (index === chosen) return;
      chosen = index;
      if (state === "off") return draw();
      if (state !== "on") return connect();
      set("switching", system.switching(profiles[index][1]));
      later(() => set("on"), 1200);
    }
    // Looking at another screen does not disturb the connection.
    function go(name, focus) {
      clearTimeout(scanning);
      root.querySelectorAll(".p-view").forEach((view) => { view.hidden = view.dataset.view !== name; });
      if (focus) $(`[data-view="${name}"] button`).focus({ preventScroll: true });
    }
    function received(focus) {
      if (!profiles.includes(system.extra)) profiles.push(system.extra);
      chips();
      draw();
      go("main", focus);
      const last = $(".p-chips").lastElementChild;
      last.classList.add("is-new");
      last.parentElement.scrollLeft = last.offsetLeft;
      $(".p-status span").textContent = t("Profiles updated");
    }

    root.addEventListener("click", (event) => {
      const button = event.target.closest("button");
      if (!button) return;
      touched = true;
      const byKey = event.detail === 0;
      if (button === orb) {
        clearTimeout(timer);
        if (state === "off") connect();
        else set("off");
      } else if (button.dataset.go) go(button.dataset.go, byKey);
      else if (button.dataset.set) {
        root.dataset.theme = button.dataset.set;
        draw();
      } else if ("other" in button.dataset) {
        go("main", byKey);
        const wasOff = state === "off";
        pick((chosen + 1) % profiles.length);
        if (wasOff) connect();
      } else if ("paste" in button.dataset) received(byKey);
      else if ("scan" in button.dataset) {
        go("scan", byKey);
        $('[data-view="scan"] p').textContent = t("Point the camera at the QR code");
        scanning = after(() => {
          $('[data-view="scan"] p').textContent = t("Code recognized");
          scanning = after(() => received(byKey), 700);
        }, 1700);
      } else if (button.parentElement.matches(".p-chips")) pick([...button.parentElement.children].indexOf(button));
    });

    chips();
    draw();
    if (still.matches) set("on");
    else {
      // Connect once by itself when the phone is first seen, unless somebody was faster.
      new IntersectionObserver(([entry], observer) => {
        if (!entry.isIntersecting) return;
        observer.disconnect();
        setTimeout(() => !touched && connect(), kind === "ios" ? 700 : 1500);
      }, { threshold: 0.6 }).observe(root);
    }
    new IntersectionObserver(([entry]) => root.classList.toggle("in-view", entry.isIntersecting)).observe(root);
  }

  document.querySelectorAll("[data-phone]").forEach(build);

  // On narrow screens one phone shows at a time, large enough to tap.
  document.querySelectorAll(".phones").forEach((group) => {
    const phones = [...group.querySelectorAll("[data-phone]")];
    const picker = document.createElement("div");
    picker.className = "phone-picker";
    picker.setAttribute("role", "group");
    picker.setAttribute("aria-label", t("Phone"));
    picker.innerHTML = '<button type="button">iPhone</button><button type="button">Android</button>';
    const show = (index) => {
      group.dataset.show = phones[index].dataset.phone;
      [...picker.children].forEach((button, i) => button.setAttribute("aria-pressed", String(i === index)));
    };
    picker.addEventListener("click", (event) => {
      const index = [...picker.children].indexOf(event.target);
      if (index >= 0) show(index);
    });
    group.before(picker);
    show(0);
  });
})();
