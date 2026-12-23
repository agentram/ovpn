// Shared by every page: translated texts, the header menu, the companion apps, downloads.

// Texts of the scripts. Pages in other languages load assets/lang/<language>.js first.
window.t = (text, values = {}) => (window.OVPN_TEXT?.[text] ?? text).replace(/\{(\w+)\}/g, (_, name) => values[name]);

// Box-drawing characters come from another font with another width, so a table drawn with
// them falls apart. This keeps the characters for copying and draws their lines in cells
// that are exactly as wide as the text around them.
window.boxes = (text) => {
  const arms = { "─": "lr", "│": "ud", "╭": "rd", "╮": "ld", "╰": "ru", "╯": "lu", "┌": "rd", "┐": "ld", "└": "ru", "┘": "lu", "├": "udr", "┤": "udl", "┬": "lrd", "┴": "lru", "┼": "udlr" };
  const line = document.createDocumentFragment();
  for (const [part] of text.matchAll(/─+|[│╭╮╰╯┌┐└┘├┤┬┴┼]|[^─│╭╮╰╯┌┐└┘├┤┬┴┼]+/g)) {
    if (!arms[part[0]]) {
      line.append(part);
      continue;
    }
    const cell = document.createElement("i");
    cell.className = `box ${[...arms[part[0]]].map((arm) => `box-${arm}`).join(" ")}`;
    cell.style.width = `${part.length}ch`;
    cell.textContent = part;
    line.append(cell);
  }
  return line;
};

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

  // The language switch keeps the guide and the place on the page.
  document.querySelector(".languages")?.addEventListener("click", (event) => {
    const link = event.target.closest("a");
    if (link) link.href = link.href.replace(/[?#].*$/, "") + location.search + location.hash;
  });

  const site = window.OVPN_SITE;
  document.querySelectorAll("[data-download]").forEach((place) => {
    const files = site?.downloads?.[place.dataset.download] || [];
    place.replaceChildren(...files.map(({ system, href }) => {
      const link = document.createElement("a");
      link.className = "button";
      link.href = href;
      link.textContent = t("Download for {system}", { system });
      return link;
    }));
    place.hidden = !files.length;
  });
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
