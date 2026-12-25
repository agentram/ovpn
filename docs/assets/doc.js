// Documentation viewer: renders the Markdown guides that live next to this site.
// Links keep the form doc.html?doc=<file>.md#<heading>.
(() => {
  // The guides are next to the English page; the other languages share them.
  const guides = new URL("..", document.currentScript.src);
  const repository = "https://github.com/agentram/xraykeeper/blob/main/";
  const index = "README.md";
  // The menu is read from docs/README.md, so it lists whatever main lists. This copy
  // of the menu is used only when that file cannot be loaded.
  const backup = [
    ["Set up", [["first-server.md", "Your first server"], ["cli.md", "Command guide"], ["transports.md", "Transport profiles"]]],
    ["Share access", [["clients.md", "Client guide"], ["clients-ru.md", "Инструкция по подключению"], ["subscriptions.md", "Subscriptions"]]],
    ["Run", [["troubleshooting.md", "Troubleshooting"], ["upgrades.md", "Upgrades, backup and recovery"], ["monitoring.md", "Monitoring"], ["ha.md", "High availability"], ["probes.md", "Traffic probes"], ["observation.md", "Automatic observation"], ["security.md", "Security model"]]],
    ["For developers", [["github-workflow.md", "GitHub workflow"], ["testing.md", "Testing"], ["ci.md", "CI and releases"]]],
  ];
  const russian = new Set(["clients-ru.md"]);
  const known = (name) => /^[\w-]+(\.[\w-]+)*\.md$/.test(name);
  const site = window.XRAYKEEPER_SITE;
  const hiddenLinks = Object.entries(site?.links || {}).filter(([app]) => !site.public?.[app]).map(([, link]) => link);
  let groups = backup;

  const content = document.getElementById("doc-content");
  const source = document.getElementById("doc-source");
  const changes = document.getElementById("doc-changes");
  const current = new URLSearchParams(location.search).get("doc") || index;

  const escapeHtml = (value) => String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;")
    .replaceAll("`", "&#96;");

  // Paths are relative to docs/. What this site has opens here, however the link is written;
  // other files of the repository open on GitHub.
  function routeHref(raw) {
    const href = raw.trim().replace(repository, "/");
    const here = "https://agentram.github.io/xraykeeper/";
    if (href.startsWith(here)) return href.slice(here.length) || "./";
    if (/^(https?:|mailto:|#)/i.test(href)) return href;
    if (/^[a-z][a-z0-9+.-]*:/i.test(href)) return "#";
    const { pathname, hash } = new URL(href, "http://repository/docs/");
    const name = pathname.replace(/^\/docs\//, "");
    if (pathname === "/README.md" && /^#(quick-start|\d-)/.test(hash)) return "./#quick-start";
    if (pathname.startsWith("/docs/") && known(name)) return `doc.html?doc=${encodeURIComponent(name)}${hash}`;
    return repository + pathname.slice(1) + hash;
  }

  const emphasis = (html) => html
    .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>")
    .replace(/\*([^*]+)\*/g, "<em>$1</em>");

  // Code spans are set aside first, so that they also work inside link text.
  function inline(text) {
    const codes = [];
    const marked = text.replace(/`([^`]+)`/g, (_, code) => `\u0000${codes.push(code) - 1}\u0000`);
    let result = "";
    let last = 0;
    for (const match of marked.matchAll(/(!?)\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)|<(https:\/\/[^\s>]+)>/g)) {
      const [, picture, label = match[4], target = match[4]] = match;
      const text = emphasis(escapeHtml(label));
      result += emphasis(escapeHtml(marked.slice(last, match.index)));
      // Pictures only from docs/; a repository that is not public yet is named, not linked.
      if (picture) result += /^[\w-]+(\/[\w.-]+)+$/.test(target) ? `<img src="${escapeHtml(new URL(target, guides).pathname)}" alt="${escapeHtml(label)}" loading="lazy">` : text;
      else if (hiddenLinks.some((link) => target.startsWith(link))) result += text;
      else result += `<a href="${escapeHtml(routeHref(target))}">${text}</a>`;
      last = match.index + match[0].length;
    }
    result += emphasis(escapeHtml(marked.slice(last)));
    return result.replace(/\u0000(\d+)\u0000/g, (_, i) => `<code>${escapeHtml(codes[i])}</code>`);
  }

  const plain = (text) => text
    .replace(/`([^`]+)`/g, "$1")
    .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
    .replace(/[*_~#]/g, "")
    .replace(/<[^>]+>/g, "")
    .trim();

  // The same anchors as on GitHub, so one link works in both places.
  const slugify = (text) => plain(text)
    .toLowerCase()
    .replace(/[^\p{Letter}\p{Mark}\p{Number}\s_-]/gu, "")
    .replace(/\s/g, "-") || "section";
  // Older links have single hyphens only.
  function find(hash) {
    let wanted = hash.slice(1);
    try { wanted = decodeURIComponent(wanted); } catch { /* a broken address: take it as it is */ }
    const short = (id) => id.replace(/-+/g, "-").replace(/^-|-$/g, "");
    return document.getElementById(wanted) || [...content.querySelectorAll("[id]")].find(({ id }) => short(id) === short(wanted));
  }

  const cells = (line) => line.trim().replaceAll("\\|", "\u0001").replace(/^\|/, "").replace(/\|$/, "").split("|").map((cell) => cell.trim().replaceAll("\u0001", "|"));
  const delimiter = /^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)+\|?\s*$/;

  function render(markdown) {
    const lines = markdown.replace(/\r\n/g, "\n").split("\n");
    const used = new Map();
    const headings = [];
    let anchor = "";

    function id(base) {
      const count = used.get(base) || 0;
      used.set(base, count + 1);
      return count ? `${base}-${count}` : base;
    }

    const indent = (line) => line.match(/^ */)[0].length;
    const item = (line) => line.match(/^(\s*)([-*]|\d+\.)\s+(.*)$/);

    // One block of lines; list items call it again for what is indented under them.
    function blocks(rows) {
      const html = [];
      let tables = 0;
      let text = [];
      const flush = () => {
        if (text.length) html.push(`<p>${inline(text.join(" "))}</p>`);
        text = [];
      };
      for (let i = 0; i < rows.length; i += 1) {
        const line = rows[i];
        const bare = line.trim();
        const fence = bare.match(/^```([\w-]*)/);
        if (fence) {
          flush();
          const depth = indent(line);
          const code = [];
          for (i += 1; i < rows.length && !rows[i].trim().startsWith("```"); i += 1) {
            code.push(rows[i].slice(Math.min(depth, indent(rows[i]))));
          }
          html.push(`<pre tabindex="0"><code>${escapeHtml(code.join("\n"))}</code></pre>`);
          continue;
        }
        const named = bare.match(/^<a\s+id=["']([^"']+)["']\s*><\/a>$/i);
        if (named) {
          flush();
          anchor = named[1];
          continue;
        }
        if (!bare) {
          flush();
          continue;
        }
        if (/^---+$/.test(bare)) {
          flush();
          html.push("<hr>");
          continue;
        }
        if (line.includes("|") && delimiter.test(rows[i + 1] || "")) {
          flush();
          const head = cells(line);
          const body = [];
          for (i += 2; i < rows.length && rows[i].includes("|"); i += 1) body.push(cells(rows[i]));
          i -= 1;
          tables += 1;
          const label = `${t("Table")} ${tables}: ${head.map(plain).filter(Boolean).join(", ")}`;
          html.push(`<div class="table" tabindex="0" role="region" aria-label="${escapeHtml(label)}"><table><thead><tr>${head.map((cell) => `<th>${inline(cell)}</th>`).join("")}</tr></thead><tbody>${body.map((row) => `<tr>${row.map((cell, i) => `<td data-label="${escapeHtml(plain(head[i] || ""))}">${inline(cell)}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`);
          continue;
        }
        const heading = line.match(/^(#{1,6})\s+(.+)$/);
        if (heading) {
          flush();
          const level = heading[1].length;
          const name = id(anchor || slugify(heading[2]));
          anchor = "";
          headings.push({ level, name, title: plain(heading[2]) });
          html.push(`<h${level} id="${escapeHtml(name)}">${inline(heading[2])}</h${level}>`);
          continue;
        }
        if (/^>/.test(bare)) {
          flush();
          const quote = [];
          for (; i < rows.length && /^\s*>/.test(rows[i]); i += 1) quote.push(rows[i].replace(/^\s*>\s?/, ""));
          i -= 1;
          const kind = quote[0]?.match(/^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]$/);
          if (kind) quote[0] = `**${kind[1][0]}${kind[1].slice(1).toLowerCase()}**`;
          html.push(`<blockquote>${blocks(quote)}</blockquote>`);
          continue;
        }
        const first = item(line);
        if (first) {
          flush();
          const depth = first[1].length;
          const ordered = /\d/.test(first[2]);
          const items = [];
          for (; i < rows.length; i += 1) {
            const next = item(rows[i]);
            if (next && next[1].length <= depth) {
              if (/\d/.test(next[2]) !== ordered) break;
              items.push([next[3]]);
            } else if (rows[i].trim() === "") {
              const after = rows.slice(i + 1).find((row) => row.trim());
              const more = after && item(after);
              const same = more && more[1].length === depth && /\d/.test(more[2]) === ordered;
              if (!after || !(indent(after) > depth || same)) break;
              items[items.length - 1].push("");
            } else if (indent(rows[i]) > depth || !/^(#|```|>|<a )/.test(rows[i])) {
              items[items.length - 1].push(rows[i]);
            } else break;
          }
          i -= 1;
          const start = ordered && first[2] !== "1." ? ` start="${parseInt(first[2], 10)}"` : "";
          const tag = ordered ? "ol" : "ul";
          html.push(`<${tag}${start}>${items.map((rowsOfItem) => {
            const inner = blocks(rowsOfItem);
            return `<li>${inner.replace(/^<p>([\s\S]*?)<\/p>/, "$1")}</li>`;
          }).join("")}</${tag}>`);
          continue;
        }
        text.push(bare);
      }
      flush();
      return html.join("\n");
    }

    return { html: blocks(lines), headings };
  }

  // Reads the index: headings and bold lines name the groups, the first link of a row is a guide.
  function readIndex(markdown) {
    const found = [];
    let group = null;
    for (const line of markdown.split("\n")) {
      const name = line.match(/^## (.+)$/)?.[1] || line.match(/^\*\*(.+)\*\*$/)?.[1];
      if (name) found.push(group = [plain(name), []]);
      else if (group && /^\s*[-*] /.test(line)) {
        for (const [, title, target] of line.split(": ")[0].matchAll(/\[([^\]]+)\]\(([^)]+)\)/g)) {
          if (!/^https?:/.test(target)) group[1].push([target, russian.has(target) ? "Инструкция по подключению" : title]);
        }
      }
    }
    return found.filter(([, guides]) => guides.length);
  }

  function navigation(headings = []) {
    const sections = headings.filter(({ level }) => level === 2);
    const home = `<ul><li><a href="doc.html"${current === index ? ' aria-current="page"' : ""}>${t("All guides")}</a></li></ul>`;
    document.getElementById("doc-nav").innerHTML = home + groups.map(([name, guides]) => `<h2>${escapeHtml(window.XRAYKEEPER_TEXT?.[`menu: ${name}`] ?? name)}</h2><ul>${
      guides.map(([file, title]) => {
        const here = file === current;
        const lang = russian.has(file) ? ' lang="ru"' : "";
        const inside = here && sections.length > 1
          ? `<ul>${sections.map((part) => `<li><a href="#${escapeHtml(part.name)}">${escapeHtml(part.title)}</a></li>`).join("")}</ul>`
          : "";
        return `<li${lang}><a href="${escapeHtml(routeHref(file))}"${here ? ' aria-current="page"' : ""}>${escapeHtml(t(title))}</a>${inside}</li>`;
      }).join("")
    }</ul>`).join("");
  }

  function copyButtons() {
    content.querySelectorAll("pre").forEach((block) => {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = t("Copy");
      button.addEventListener("click", async () => {
        try {
          await navigator.clipboard.writeText(block.textContent);
          button.textContent = t("Copied");
        } catch {
          button.textContent = t("Select it");
          getSelection().selectAllChildren(block);
        }
        setTimeout(() => { button.textContent = t("Copy"); }, 2000);
      });
      const box = document.createElement("div");
      box.className = "code";
      block.replaceWith(box);
      box.append(button, block);
    });
  }

  function fail(message) {
    content.innerHTML = `<h1>${message}</h1><p><a href="https://github.com/agentram/xraykeeper/tree/main/docs">${t("Read the guides on GitHub")}</a></p>`;
  }

  const get = async (name) => {
    const response = await fetch(new URL(name, guides), { cache: "no-cache" });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    return response.text();
  };

  async function load() {
    if (matchMedia("(max-width: 940px)").matches) document.querySelector(".doc-nav details").open = false;
    navigation();
    if (!known(current)) return fail(t("There is no such guide"));
    source.href = `${repository}docs/${current}`;
    changes.href = `https://github.com/agentram/xraykeeper/commits/main/docs/${current}`;
    const list = get(index).catch(() => "");
    list.then((markdown) => {
      const found = readIndex(markdown);
      if (found.length) groups = found;
    });
    try {
      // Without the index file, the menu itself is the index.
      const markdown = current === index
        ? (await list) || `# Documentation\n\n${backup.map(([name, guides]) => `## ${name}\n\n${guides.map(([file, title]) => `- [${title}](${file})`).join("\n")}`).join("\n\n")}`
        : await get(current);
      const { html, headings } = render(markdown);
      content.innerHTML = html;
      content.lang = russian.has(current) ? "ru" : "en";
      document.title = current === index ? t("XrayKeeper documentation") : `${headings[0]?.title || current} – XrayKeeper`;
      content.querySelectorAll("pre code").forEach((code) => {
        if (/[─│]/.test(code.textContent)) code.replaceChildren(boxes(code.textContent));
      });
      copyButtons();
      if (current === index && !(await list)) source.href = "https://github.com/agentram/xraykeeper/tree/main/docs";
      if (location.hash) find(location.hash)?.scrollIntoView();
      await list;
      navigation(headings);
    } catch {
      fail(t("The guide did not load"));
    }
  }
  load();
})();
