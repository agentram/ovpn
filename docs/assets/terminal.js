// A sample terminal. It runs nothing: it answers a few commands of xraykeeper with
// recorded text and tables in the format of the real program. All data is made up.
(() => {
  const root = document.getElementById("terminal");
  if (!root) return;
  const picture = new URL("qr-demo.svg", document.currentScript.src).href;
  const still = window.matchMedia("(prefers-reduced-motion: reduce)");
  const day = 86400000;
  const date = (days) => new Date(Date.now() + days * day).toISOString().slice(0, 10);
  const GB = (value) => `${value.toFixed(2)}GB`;

  // ---- Made-up workspace. Reloading the page brings it back.
  const servers = [
    { id: 1, name: "frankfurt", country: "DE", host: "203.0.113.10", domain: "fra.example.com", ready: true },
    { id: 2, name: "helsinki", country: "FI", host: "203.0.113.20", domain: "hel.example.com", ready: true },
  ];
  const users = [
    { name: "emma", uuid: "c041496d-8e1f-4dcb-a057-052e449003fd", expiry: date(189), quota: 300, used: { frankfurt: [1.62, 16.78], helsinki: [0.31, 4.05] }, enabled: true },
    { name: "daniel", uuid: "6f1c2a90-52d7-4b1e-9c34-7be0a1d2f358", expiry: date(2), quota: 300, used: { frankfurt: [3.9, 37.3], helsinki: [0, 0] }, enabled: true },
    { name: "alex", uuid: "b27d90e4-1a6c-4f08-8d53-90c4e7f1a2b6", expiry: "", quota: 100, used: { frankfurt: [6.05, 81.4], helsinki: [1.1, 9.72] }, enabled: true },
  ];

  const profiles = [
    ["vless-reality-tcp-vision", "default", 443],
    ["vless-tcp-tls-selfsni-web", "camouflage", 443],
    ["vless-xhttp-vlessenc", "fallback", 13180],
    ["vless-xhttp-plain", "fallback", 13179],
  ];

  // ---- Tables in the style of the program.
  function table(head, rows, right = []) {
    const all = [head.map((cell) => cell.toUpperCase()), ...rows.map((row) => row.map(String))];
    const widths = head.map((_, i) => Math.max(...all.map((row) => row[i].length)));
    const rule = (a, b, c) => a + widths.map((width) => "─".repeat(width + 2)).join(b) + c;
    const line = (row) => `│ ${row.map((cell, i) => (right.includes(i) ? cell.padStart(widths[i]) : cell.padEnd(widths[i]))).join(" │ ")} │`;
    return [rule("╭", "┬", "╮"), line(all[0]), rule("├", "┼", "┤"), ...all.slice(1).map(line), rule("╰", "┴", "╯")];
  }

  const fail = (message, step, code) => { throw Object.assign(new Error(message), { more: step ? [`Next: ${step}`, `Code: ${code}`] : [] }); };
  const server = (name) => servers.find((item) => item.name === name) || fail(`server "${name}" not found`, "See the names: `xraykeeper server list`.", "SERVER_NOT_FOUND");
  const user = (name) => users.find((item) => item.name === name) || fail(`user "${name}" not found`, "See the names: `xraykeeper user list --server <server>`.", "USER_NOT_FOUND");
  // A server answers only after init, as in the program.
  const live = (name) => (server(name).ready ? server(name) : note(t("Install the server first: {command}", { command: `xraykeeper server init ${name}` })));
  const total = (person, name) => (person.used[name] || [0, 0]).reduce((sum, value) => sum + value);
  const percent = (person, name) => (total(person, name) / person.quota) * 100;
  function state(person, name) {
    const left = person.expiry ? (Date.parse(person.expiry) + day - Date.now()) / day : Infinity;
    if (total(person, name) >= person.quota) return "blocked";
    if (left <= 0) return "expired";
    if (person.enabled && left <= 3) return "expiring";
    return person.enabled ? "ok" : "disabled";
  }
  const ranks = ["blocked", "expired", "expiring", "disabled", "ok"];
  const ready = () => servers.filter((item) => item.ready);
  const onAll = () => `on ${ready().length} servers`;
  // Only days that exist: 2027-02-30 is none.
  const isDate = (value) => {
    const time = Date.parse(`${value}T00:00:00Z`);
    const real = /^\d{4}-\d{2}-\d{2}$/.test(value) && !Number.isNaN(time) && new Date(time).toISOString().startsWith(value);
    return real ? value : note(t("Write the date as YYYY-MM-DD, for example 2027-06-30."));
  };
  function note(text) {
    const error = new Error(text);
    error.sample = true;
    throw error;
  }

  // ---- Commands: the words, the flags they take, which are required, and the answer.
  const commands = {
    "server list": {
      run: () => table(["ID", "Name", "Role", "Country", "Host", "Domain", "Xray", "State"],
        servers.map((s) => [s.id, s.name, "vpn", s.country || "-", s.host, s.domain, "current", "enabled"]), [0]),
    },
    "server add": {
      flags: ["name", "host", "domain", "ssh-user", "ssh-port", "ssh-identity"], need: ["name", "host", "domain"],
      run: ({ name, host, domain }) => {
        if (!/^[a-z0-9][a-z0-9-]{0,19}$/i.test(name)) note(t("Use a short name made of letters and digits."));
        if (servers.some((item) => item.name === name)) note(t("There is already a server {name}. Pick another name.", { name }));
        if (![host, domain].every((value) => /^[a-z0-9][a-z0-9.-]{0,39}$/i.test(value))) note(t("Give an address such as {example}.", { example: "203.0.113.30" }));
        servers.push({ id: servers.length + 1, name, host, domain, ready: false });
        return [`server added: ${name} (id=${servers.length} role=vpn)`];
      },
    },
    "server init": {
      arg: "server",
      run: (_, name) => {
        const item = server(name);
        item.ready = true;
        item.country ||= "NL";
        return [`country of ${name}: ${item.country}`, "deploy complete"];
      },
    },
    "deploy": {
      arg: "server", dry: true,
      run: (_, name, dry) => {
        live(name);
        return [dry ? "dry-run complete; no deploy revision recorded" : "deploy complete"];
      },
    },
    "server profile list": {
      arg: "server",
      run: (_, name) => table(["Profile", "Status", "Port", "Enabled", "Primary"],
        profiles.map(([id, status, port], i) => [id, status, port, !i || server(name).extra?.includes(id) ? "yes" : "-", i ? "-" : "yes"]), [2]),
    },
    "server profile enable": {
      arg: "server",
      run: (_, name, dry, id) => {
        const item = live(name);
        if (!id) note(t("Add a profile name: {command}", { command: `xraykeeper server profile enable ${name} vless-xhttp-vlessenc` }));
        if (!profiles.some(([known]) => known === id)) fail(`unsupported transport profile "${id}"`);
        if (id === "vless-tcp-tls-selfsni-web") note(t("TLS takes the place of REALITY on port 443, which this sample does not show. Try vless-xhttp-vlessenc."));
        item.extra = [...new Set([...(item.extra || []), id])];
        return [`enabled profile ${id} on ${name}`, "redeploy the server before using generated links for newly enabled profiles"];
      },
    },
    "doctor": {
      arg: "server",
      run: (_, name) => [
        `Server: ${live(name).name}`,
        `Timestamp: ${new Date().toISOString().slice(0, 19)}Z`,
        "Overall: PASS",
        "",
        "[PASS] Local config sanity: local server record looks valid",
        "[PASS] SSH connectivity: SSH auth and remote command execution are working",
        "[PASS] Sudo and permissions: sudo and docker permissions are sufficient",
        "[PASS] Docker and Compose availability: docker engine and compose plugin are available",
        "[PASS] Deploy root and files: required xraykeeper files are present",
        "[PASS] Xray config validation: xray config test passed",
        "[PASS] Xray API and xraykeeper-agent health: xraykeeper-agent is reachable and API checks passed",
      ],
    },
    "user list": {
      flags: ["server"], need: ["server"],
      run: ({ server: name }) => {
        live(name);
        const rows = users.map((person) => ({ person, state: state(person, name), share: percent(person, name) }))
          .sort((a, b) => ranks.indexOf(a.state) - ranks.indexOf(b.state) || b.share - a.share);
        return table(["#", "User", "Email", "State", "Expiry", "30d Usage/Quota", "Quota %", "UUID"], rows.map((row, i) => [
          i + 1, row.person.name, `${row.person.name}@global`, row.state, row.person.expiry || "none",
          `${GB(total(row.person, name))} / ${GB(row.person.quota)}`, `${row.share.toFixed(1)}%`, row.person.uuid.slice(0, 8)]), [0]);
      },
    },
    "user add": {
      flags: ["username", "expiry"], need: ["username"], dry: true,
      run: ({ username, expiry }, _, dry) => {
        if (!/^[a-z0-9][a-z0-9._-]{0,23}$/i.test(username)) note(t("Use a short name made of letters and digits."));
        if (users.some((item) => item.name === username)) note(t("{name} already has access. Pick another name.", { name: username }));
        if (expiry) isDate(expiry);
        if (dry) {
          return [...ready().map((s) => `dry-run: would add user ${username} (${username}@global) on ${s.name}: enabled=true expiry=${expiry || "none"} quota=default`),
            "dry-run: local state and servers unchanged"];
        }
        users.push({ name: username, uuid: crypto.randomUUID(), expiry: expiry || "", quota: 300, used: {}, enabled: true });
        return [`user added ${onAll()}: ${username}`];
      },
    },
    "user link": {
      flags: ["server", "username"], need: ["server", "username"],
      run: ({ server: name, username }) => {
        const { domain } = live(name);
        return [`vless://${user(username).uuid}@${domain}:443?…`, { qr: true }, { note: t("The link is made up, and the code is the same for everybody: it only opens a page of this site.") }];
      },
    },
    "user quota-set": {
      flags: ["username", "monthly-gb"], need: ["username"],
      run: ({ username, "monthly-gb": gb = "0" }) => {
        if (!/^\d{1,5}$/.test(gb)) note(t("Give the limit as a whole number of GB."));
        user(username).quota = Number(gb) || 300;
        return [`quota updated for user ${username} ${onAll()}`];
      },
    },
    "user expiry-set": {
      flags: ["username", "date"], need: ["username", "date"],
      run: ({ username, date: value }) => {
        user(username).expiry = isDate(value);
        return [`expiry updated for user ${username} ${onAll()}`];
      },
    },
    "user disable": { flags: ["username"], need: ["username"], run: ({ username }) => toggle(username, false) },
    "user enable": { flags: ["username"], need: ["username"], run: ({ username }) => toggle(username, true) },
    "user top": {
      flags: ["server"], need: ["server"],
      run: ({ server: name }) => {
        live(name);
        return table(["Rank", "User", "Email", "Total", "Uplink", "Downlink", "Quota %", "Blocked"],
          users.filter((person) => total(person, name)).sort((a, b) => total(b, name) - total(a, name)).map((person, i) => [
            i + 1, person.name, `${person.name}@global`, GB(total(person, name)), GB(person.used[name]?.[0] || 0), GB(person.used[name]?.[1] || 0),
            `${percent(person, name).toFixed(1)}%`, state(person, name) === "blocked" ? "yes" : "no"]), [0]);
      },
    },
  };
  function toggle(username, enabled) {
    if (!users.some((item) => item.name === username)) fail(`user ${username} does not exist`, "See who has access where: `xraykeeper user list --server <server>`.", "USER_ASSIGNMENT_CONFLICT");
    user(username).enabled = enabled;
    return [`user ${username} ${enabled ? "enabled" : "disabled"} ${onAll()}`];
  }

  // What to offer after each command, so that nobody needs to know the next word.
  const next = {
    "server list": ["xraykeeper doctor frankfurt", "xraykeeper user list --server frankfurt", "xraykeeper server add --name amsterdam --host 203.0.113.30 --domain ams.example.com"],
    "server add": ["xraykeeper server init amsterdam", "xraykeeper server list"],
    "server init": ["xraykeeper doctor amsterdam", "xraykeeper --dry-run deploy amsterdam", "xraykeeper user list --server amsterdam"],
    "deploy": ["xraykeeper doctor frankfurt", "xraykeeper server list", "xraykeeper user add --username sofia"],
    "server profile list": ["xraykeeper server profile enable frankfurt vless-xhttp-vlessenc", "xraykeeper doctor frankfurt"],
    "server profile enable": ["xraykeeper deploy frankfurt", "xraykeeper server profile list frankfurt"],
    "doctor": ["xraykeeper user list --server frankfurt", "xraykeeper server profile list frankfurt", "xraykeeper user top --server frankfurt"],
    "user list": ["xraykeeper user add --username sofia", `xraykeeper user expiry-set --username daniel --date ${date(90)}`, "xraykeeper user quota-set --username alex --monthly-gb 200"],
    "user add": ["xraykeeper user link --server frankfurt --username sofia", "xraykeeper user list --server frankfurt", "xraykeeper user disable --username sofia"],
    "user link": ["xraykeeper user list --server frankfurt", "xraykeeper user disable --username emma", "xraykeeper doctor helsinki"],
    "user disable": ["xraykeeper user list --server frankfurt", "xraykeeper user enable --username emma", "xraykeeper server list"],
  };
  const fallback = ["xraykeeper user list --server frankfurt", "xraykeeper user top --server frankfurt", "xraykeeper --dry-run user add --username lucas"];

  // A suggestion must work now: its server and user exist, and what it adds does not.
  function works(text) {
    const [, name] = text.match(/^xraykeeper (?:--dry-run )?(?:doctor|deploy|server init) (\S+)/) || [];
    const flag = (word) => text.match(new RegExp(`--${word} (\\S+)`))?.[1];
    const [has, needsServer, needsUser] = [(list, value) => list.some((item) => item.name === value), name || flag("server"), flag("username")];
    if (text.includes("server add")) return !has(servers, flag("name"));
    if (text.includes("server init")) return has(servers, name) && !server(name).ready;
    if (needsServer && !(has(servers, needsServer) && server(needsServer).ready)) return false;
    return !needsUser || has(users, needsUser) !== text.includes("user add");
  }

  function answer(line) {
    const words = line.trim().split(/\s+/);
    if (/^(\.\/)?xraykeeper$/.test(words[0])) words.shift();
    const flags = {};
    const plain = [];
    for (let i = 0; i < words.length; i += 1) {
      const [, name, value] = words[i].match(/^--([\w-]+)(?:=(.*))?$/) || [];
      if (!name) plain.push(words[i]);
      else if (name === "dry-run" || name === "help") flags[name] = "true";
      else flags[name] = value ?? words[(i += 1)] ?? "";
    }
    const name = [3, 2].map((count) => plain.slice(0, count).join(" ")).find((words) => Object.hasOwn(commands, words)) || plain[0];
    const command = Object.hasOwn(commands, name || "") && commands[name];
    if (flags.help || !name || name === "help") {
      return { name: "", lines: [{ note: t("This sample knows these commands:") }, ...Object.entries(commands).map(([key, { arg, flags: list = [] }]) =>
        `  xraykeeper ${key}${arg ? ` <${arg}>` : ""}${list.map((flag) => ` --${flag} …`).join("")}`)] };
    }
    if (!command) note(t("This sample does not have that command. Type help to see what it knows."));
    const dry = flags["dry-run"] && delete flags["dry-run"];
    const unknown = Object.keys(flags).find((flag) => !(command.flags || []).includes(flag));
    if (unknown) note(t("This sample does not have {flag} here. Type help to see what it knows.", { flag: `--${unknown}` }));
    const missing = (command.need || []).filter((flag) => !flags[flag]);
    if (missing.length) fail(`required flag(s) ${missing.map((flag) => `"${flag}"`).join(", ")} not set`);
    const arg = plain[name.split(" ").length];
    if (command.arg && !arg) note(t("Add a server name: {command}", { command: `xraykeeper ${name} frankfurt` }));
    if (dry && !command.dry) note(t("In this sample, --dry-run works with user add and deploy."));
    return { name, lines: command.run(flags, arg, dry, plain[name.split(" ").length + 1]) };
  }

  // ---- The screen.
  root.innerHTML = `
    <div class="t-log" role="log" aria-label="${t("Sample terminal")}" tabindex="0"></div>
    <div class="t-line"><label for="t-input">$</label><input id="t-input" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" enterkeyhint="go" aria-label="${t("Command")}"><button type="button">${t("Run")}</button></div>`;
  const log = root.querySelector(".t-log");
  const input = root.querySelector("input");
  const chips = document.getElementById("terminal-next");
  const history = [];
  let at = 0;
  // Commands wait for each other; the text comes at once when another one is waiting.
  let waiting = 0;
  let last = Promise.resolve();

  const pause = (ms) => (still.matches || waiting > 1 ? null : new Promise((done) => { setTimeout(done, ms); }));
  function print(text, kind = "") {
    const row = document.createElement("div");
    row.className = `t-row ${kind}`;
    if (text.qr) {
      const image = new Image(180, 198);
      image.src = picture;
      image.alt = t("Demo QR code, no access");
      row.append(image);
    } else if (typeof text === "string" && text.startsWith("[PASS]")) {
      const word = document.createElement("b");
      word.textContent = "[PASS]";
      row.append(word, text.slice(6));
    } else row.append(text.note ?? boxes(text || " "));
    if (text.note) row.classList.add("t-note");
    log.append(row);
    log.scrollTop = log.scrollHeight;
  }
  function offer(list) {
    chips.replaceChildren(...list.map((text) => {
      const button = document.createElement("button");
      button.type = "button";
      // A flag stays in one piece when a long command wraps.
      text.split(" ").forEach((word, i) => {
        const part = document.createElement("span");
        part.textContent = word;
        button.append(i ? " " : "", part);
      });
      return button;
    }));
  }
  function run(line) {
    if (!line.trim()) return last;
    if (history[history.length - 1] !== line) history.push(line);
    at = history.length;
    input.value = "";
    waiting += 1;
    last = last.then(() => execute(line)).finally(() => { waiting -= 1; });
    return last;
  }
  async function execute(line) {
    if (line.trim() === "clear") log.replaceChildren();
    else {
      print(line, "t-cmd");
      try {
        const { name, lines } = answer(line);
        await pause(220);
        for (const text of lines) {
          print(text);
          await pause(name === "doctor" ? 110 : 22);
        }
        offer((next[name] || fallback).filter((text) => text !== line && works(text)));
      } catch (error) {
        print(error.sample ? { note: error.message } : `Error: ${error.message}`, error.sample ? "" : "t-error");
        for (const text of error.more || []) print(text);
      }
    }
  }
  root.querySelector("button").addEventListener("click", () => run(input.value));
  input.addEventListener("keydown", (event) => {
    if (event.key === "Enter") run(input.value);
    else if (event.key === "ArrowUp" || event.key === "ArrowDown") {
      event.preventDefault();
      at = Math.max(0, Math.min(history.length, at + (event.key === "ArrowUp" ? -1 : 1)));
      input.value = history[at] || "";
    }
  });
  chips.addEventListener("click", async (event) => {
    const button = event.target.closest("button");
    if (!button || waiting) return;
    const text = button.textContent;
    if (!still.matches) {
      waiting += 1;
      for (let i = 0; i <= text.length; i += 3) {
        input.value = text.slice(0, i);
        await pause(14);
      }
      waiting -= 1;
    }
    await run(text);
    if (!chips.contains(document.activeElement) && event.detail === 0) chips.querySelector("button")?.focus({ preventScroll: true });
  });
  print({ note: t("Pick a command below or type one. Type help for the list.") });
  print("xraykeeper server list", "t-cmd");
  answer("xraykeeper server list").lines.forEach((text) => print(text));
  offer(next["server list"]);
})();
