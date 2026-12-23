// Documentation viewer: renders the Markdown guides that live next to this site.
// Links keep the form doc.html?doc=<file>.md#<heading>.
(() => {
  const repository = "https://github.com/agentram/ovpn/blob/main/";
  const groups = [
    ["For the people you share with", {
      "clients.md": "Client guide",
      "clients-ru.md": "Инструкция по подключению",
    }],
    ["For running servers", {
      "cli.md": "Commands",
      "subscriptions.md": "Subscriptions",
      "transports.md": "Connection methods",
      "ha.md": "High availability",
      "monitoring.md": "Monitoring",
      "probes.md": "Traffic probes",
      "observation.md": "Automatic checks",
      "upgrades.md": "Upgrades and recovery",
      "security.md": "Security model",
    }],
    ["For contributors", {
      "testing.md": "Testing",
      "ci.md": "Build and release",
      "github-workflow.md": "GitHub workflow",
    }],
  ];
  const russian = new Set(["clients-ru.md"]);
  const titles = Object.assign({}, ...groups.map(([, guides]) => guides));
  const known = (name) => Object.hasOwn(titles, name);

  const content = document.getElementById("doc-content");
  const source = document.getElementById("doc-source");
  const current = new URLSearchParams(location.search).get("doc") || "monitoring.md";

  const escapeHtml = (value) => String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;")
    .replaceAll("`", "&#96;");

  function routeHref(raw) {
    const href = raw.trim();
    if (/^(https?:|mailto:|#)/i.test(href)) return href;
    const [, path, hash] = href.match(/^([^#]*)(#.*)?$/);
    const clean = path.replace(/^(\.{0,2}\/)+/, "");
    const name = clean.replace(/^docs\//, "");
    if (known(name)) return `doc.html?doc=${encodeURIComponent(name)}${hash || ""}`;
    // Anything with another scheme is dropped; other paths are files of the repository.
    if (/^[a-z][a-z0-9+.-]*:/i.test(clean)) return "#";
    return repository + clean.split("/").map(encodeURIComponent).join("/") + (hash || "");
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
    for (const match of marked.matchAll(/\[([^\]]+)\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g)) {
      result += emphasis(escapeHtml(marked.slice(last, match.index)));
      result += `<a href="${escapeHtml(routeHref(match[2]))}">${emphasis(escapeHtml(match[1]))}</a>`;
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

  const slugify = (text) => plain(text)
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[^\p{Letter}\p{Number}]+/gu, "-")
    .replace(/^-+|-+$/g, "") || "section";

  const cells = (line) => line.trim().replace(/^\|/, "").replace(/\|$/, "").split("|").map((cell) => cell.trim());
  const delimiter = /^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)+\|?\s*$/;

  function render(markdown) {
    const lines = markdown.replace(/\r\n/g, "\n").split("\n");
    const used = new Map();
    const headings = [];
    let anchor = "";

    function id(base) {
      const count = used.get(base) || 0;
      used.set(base, count + 1);
      return count ? `${base}-${count + 1}` : base;
    }

    const indent = (line) => line.match(/^ */)[0].length;
    const item = (line) => line.match(/^(\s*)([-*]|\d+\.)\s+(.*)$/);

    // One block of lines; list items call it again for what is indented under them.
    function blocks(rows) {
      const html = [];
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
          html.push(`<div class="table" tabindex="0" role="region" aria-label="Table"><table><thead><tr>${head.map((cell) => `<th>${inline(cell)}</th>`).join("")}</tr></thead><tbody>${body.map((row) => `<tr>${row.map((cell) => `<td>${inline(cell)}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`);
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
              items.at(-1).push("");
            } else if (indent(rows[i]) > depth || !/^(#|```|>|<a )/.test(rows[i])) {
              items.at(-1).push(rows[i]);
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

  function navigation(headings = []) {
    const sections = headings.filter(({ level }) => level === 2);
    document.getElementById("doc-nav").innerHTML = groups.map(([name, guides]) => `<h2>${name}</h2><ul>${
      Object.entries(guides).map(([file, title]) => {
        const here = file === current;
        const lang = russian.has(file) ? ' lang="ru"' : "";
        const inside = here && sections.length > 1
          ? `<ul>${sections.map((part) => `<li><a href="#${escapeHtml(part.name)}">${escapeHtml(part.title)}</a></li>`).join("")}</ul>`
          : "";
        return `<li${lang}><a href="doc.html?doc=${file}"${here ? ' aria-current="page"' : ""}>${title}</a>${inside}</li>`;
      }).join("")
    }</ul>`).join("");
  }

  function fail(message) {
    content.innerHTML = `<h1>${message}</h1><p>Pick a guide from the list, or <a href="https://github.com/agentram/ovpn/tree/main/docs">read them on GitHub</a>.</p>`;
  }

  async function load() {
    if (matchMedia("(max-width: 940px)").matches) document.querySelector(".doc-nav details").open = false;
    navigation();
    if (!known(current)) return fail("There is no such guide");
    source.href = `${repository}docs/${current}`;
    try {
      const response = await fetch(current, { cache: "no-cache" });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const { html, headings } = render(await response.text());
      content.innerHTML = html;
      content.lang = russian.has(current) ? "ru" : "en";
      document.title = `${headings[0]?.title || titles[current]} – OVPN`;
      navigation(headings);
      if (location.hash) document.getElementById(decodeURIComponent(location.hash.slice(1)))?.scrollIntoView();
    } catch {
      fail("The guide did not load");
    }
  }
  load();
})();
