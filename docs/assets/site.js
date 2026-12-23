// Header menu and the companion-app switch, shared by every page.
(() => {
  document.documentElement.classList.add("js");

  const button = document.querySelector(".menu-button");
  const nav = document.querySelector(".site-nav");
  if (button && nav) {
    const set = (open) => {
      nav.classList.toggle("is-open", open);
      button.setAttribute("aria-expanded", String(open));
    };
    button.addEventListener("click", () => set(!nav.classList.contains("is-open")));
    nav.addEventListener("click", (event) => event.target.closest("a") && set(false));
    document.addEventListener("keydown", (event) => {
      if (event.key === "Escape" && nav.classList.contains("is-open")) {
        set(false);
        button.focus();
      }
    });
  }

  const header = document.querySelector(".site-header");
  if (header) {
    const stuck = () => header.classList.toggle("is-stuck", window.scrollY > 8);
    window.addEventListener("scroll", stuck, { passive: true });
    stuck();
  }

  const site = window.OVPN_SITE;
  if (site?.appsPublic) {
    document.querySelectorAll("[data-app]").forEach((link) => {
      const href = site.links[link.dataset.app];
      if (href) link.href = href;
    });
    document.querySelectorAll("[data-apps]").forEach((element) => {
      element.hidden = element.dataset.apps !== "public";
    });
  }
})();
