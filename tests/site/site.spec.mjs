import { createHash } from "node:crypto";
import { existsSync, readFileSync, readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

const docs = fileURLToPath(new URL("../../docs/", import.meta.url));
const read = (name) => readFileSync(docs + name, "utf8");
const guides = readdirSync(docs).filter((name) => name.endsWith(".md"));
const pages = ["", "demo/", "demo/code/", "support/", "donate/", "doc.html", "doc.html?doc=clients.md", "doc.html?doc=cli.md"];

// Every page must stay silent: no script errors, blocked resources or failed requests.
test.beforeEach(async ({ page }, info) => {
  const problems = [];
  info.problems = problems;
  page.on("console", (message) => ["error", "warning"].includes(message.type()) && problems.push(message.text()));
  page.on("pageerror", (error) => problems.push(error.message));
  page.on("response", (response) => response.status() >= 400 && problems.push(`${response.status()} ${response.url()}`));
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!["127.0.0.1"].includes(url.hostname) && url.protocol !== "data:") problems.push(`outside request: ${url}`);
  });
});
test.afterEach(({}, info) => expect(info.problems).toEqual([]));

async function open(page, path) {
  await page.goto(path);
  if (path.startsWith("doc.html")) await expect(page.locator("#doc-content h1")).toBeVisible();
}

async function scrollThrough(page) {
  await page.evaluate(async () => {
    for (let y = 0; y < document.body.scrollHeight; y += innerHeight / 2) {
      scrollTo({ top: y, behavior: "instant" });
      await new Promise(requestAnimationFrame);
    }
  });
}

test.describe("layout", () => {
  for (const width of [360, 768, 1440]) {
    for (const path of pages) {
      test(`${path || "home"} has no horizontal scroll at ${width}px`, async ({ page }) => {
        await page.setViewportSize({ width, height: 800 });
        await open(page, path);
        await scrollThrough(page);
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
        // Text must not leave its button or label either.
        const cut = await page.$$eval("button:not(.p-orb), .button, .pool-node, .phone-status, .phone-profile, h1, h2, h3", (list) =>
          list.filter((element) => element.clientWidth && element.scrollWidth > element.clientWidth + 1).map((element) => element.textContent.trim()));
        expect(cut).toEqual([]);
        const tight = await page.$$eval(".sites li", (list) => list.filter((item) => item.scrollHeight > item.clientHeight + 1).length);
        expect(tight).toBe(0);
      });
    }
  }
});

test.describe("accessibility", () => {
  for (const path of pages) {
    for (const width of [390, 1440]) {
      test(`${path || "home"} passes axe at ${width}px`, async ({ page }) => {
        await page.emulateMedia({ reducedMotion: "reduce" });
        await page.setViewportSize({ width, height: 900 });
        await open(page, path);
        const { violations } = await new AxeBuilder({ page }).analyze();
        expect(violations.map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target).join(" | ")}`)).toEqual([]);
      });
    }
  }

  test("the unprotected state of the first screen passes axe", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page, "");
    await page.locator("#orb").click();
    await expect(page.locator("#phone-verdict")).toHaveText("Not connected");
    const { violations } = await new AxeBuilder({ page }).include(".hero").analyze();
    expect(violations.map(({ id }) => id)).toEqual([]);
  });

  test("the first Tab offers to skip to the content", async ({ page }) => {
    await open(page, "");
    await page.keyboard.press("Tab");
    await expect(page.locator(".skip")).toBeFocused();
    await expect(page.locator(".skip")).toBeInViewport();
    await page.keyboard.press("Enter");
    await expect(page.locator("#main")).toBeFocused();
  });
});

test.describe("home page", () => {
  test("connects by itself once and then obeys the button", async ({ page }) => {
    await open(page, "");
    const route = page.locator("#route");
    await expect(route).toHaveAttribute("data-state", "off");
    await expect(route).toHaveAttribute("data-state", "on", { timeout: 8000 });
    await page.locator("#orb").focus();
    await page.keyboard.press("Enter");
    await expect(page.locator("#phone-verdict")).toHaveText("Not connected");
    await page.waitForTimeout(3500);
    await expect(route).toHaveAttribute("data-state", "off");
    await page.keyboard.press("Enter");
    await expect(page.locator("#phone-verdict")).toHaveText("VPN is on");
  });

  test("keeps still when reduced motion is asked for", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page, "");
    await expect(page.locator("#route")).toHaveAttribute("data-state", "on");
    await scrollThrough(page);
    await page.locator("#film").scrollIntoViewIfNeeded();
    await page.waitForTimeout(300);
    expect(await page.evaluate(() => ({
      running: document.getAnimations().filter((animation) => animation.playState === "running").length,
      film: document.querySelector("#film").paused,
      moves: document.documentElement.classList.contains("moves"),
      typing: document.querySelectorAll(".is-typing").length,
    }))).toEqual({ running: 0, film: true, moves: false, typing: 0 });
  });

  test("shows everything without scripts", async ({ browser }) => {
    const context = await browser.newContext({ javaScriptEnabled: false });
    const page = await context.newPage();
    await page.goto("http://127.0.0.1:4179/ovpn/");
    await expect(page.locator(".site-nav")).toBeVisible();
    for (const stage of await page.locator(".stage").all()) await expect(stage).toBeVisible();
    await context.close();
  });

  test("the step on screen picks the terminal", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, "");
    const stages = page.locator(".stage");
    for (const index of [0, 1, 2, 3]) {
      await page.locator(".step").nth(index).evaluate((step) => step.scrollIntoView({ block: "center", behavior: "instant" }));
      await expect(stages.nth(index)).toBeVisible();
      await expect(page.locator(".stage.is-active")).toHaveCount(1);
    }
    await expect(page.locator(".stage.is-typing")).toHaveCount(0, { timeout: 8000 });
    await expect(stages.nth(3).locator(".cmd")).toContainText("ovpn user link --server frankfurt");
  });

  test("the recording plays in view, pauses and jumps to a chapter", async ({ page }) => {
    await open(page, "");
    const film = page.locator("#film");
    await film.scrollIntoViewIfNeeded();
    await expect.poll(() => film.evaluate((video) => !video.paused && video.currentTime > 0)).toBe(true);
    await page.getByRole("button", { name: "Share the code" }).click();
    await expect.poll(() => film.evaluate((video) => video.currentTime)).toBeGreaterThan(15);
    await expect(page.getByRole("button", { name: "Share the code" })).toHaveAttribute("aria-current", "true");
    await page.getByRole("button", { name: "Pause", exact: true }).click();
    expect(await film.evaluate((video) => video.paused)).toBe(true);
  });

  test("ways to share work with arrow keys", async ({ page }) => {
    await open(page, "");
    await page.locator("#way-qr").focus();
    for (const name of ["Link", "Subscription", "Setup code", "QR code"]) {
      await page.keyboard.press("ArrowDown");
      await expect(page.getByRole("tab", { name })).toBeFocused();
      await expect(page.getByRole("tabpanel")).toHaveCount(1);
      await expect(page.getByRole("tabpanel", { name })).toBeVisible();
    }
  });

  test("the pool explains every combination", async ({ page }) => {
    await open(page, "");
    const status = page.locator(".pool-status");
    await page.getByRole("switch", { name: "frankfurt" }).click();
    await expect(status).toHaveText("frankfurt is off. New connections go to helsinki.");
    await page.getByRole("switch", { name: "helsinki" }).click();
    await expect(status).toHaveText("Both are off, so this traffic stops. It never leaves unprotected.");
    await page.getByRole("switch", { name: "frankfurt" }).click();
    await expect(status).toHaveText("helsinki is off. New connections go to frankfurt.");
  });

  test("the phone menu opens, closes with Escape and returns focus", async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await open(page, "");
    const button = page.getByRole("button", { name: "Menu" });
    await expect(page.locator(".site-nav")).toBeHidden();
    await button.click();
    await expect(page.locator(".site-nav")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.locator(".site-nav")).toBeHidden();
    await expect(button).toBeFocused();
  });

  test("commands copy exactly", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await open(page, "");
    const block = page.locator(".copy").first();
    await block.getByRole("button").click();
    await expect(block.getByRole("button")).toHaveText("Copied");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(await block.locator("code").textContent());
  });

  test("scrolling flies through the server and lights the lamps", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, "");
    const route = page.locator("#route");
    await expect(route).toHaveAttribute("data-state", "off");
    const to = (top) => page.evaluate((y) => scrollTo({ top: y, behavior: "instant" }), top);
    await to(520);
    await expect(route).toHaveAttribute("data-state", "on");
    // The ring grows around the middle of the window.
    await expect.poll(() => page.locator(".ring-side").evaluate((ring) => {
      const box = ring.getBoundingClientRect();
      return box.height > 500 && Math.abs(box.top + box.height / 2 - innerHeight / 2) < 40;
    })).toBe(true);
    // The keyboard brings the first screen back.
    await page.locator("#orb").focus();
    await expect.poll(() => page.evaluate(() => scrollY)).toBeLessThan(200);
    await expect(route).toHaveAttribute("data-state", "off");
    await page.locator("#faq").evaluate((section) => section.scrollIntoView({ behavior: "instant" }));
    await expect.poll(() => page.locator(".cable-lamp.is-lit").count()).toBeGreaterThan(6);
    await to(0);
    await expect(page.locator(".cable-lamp.is-lit")).toHaveCount(0);
  });

  test("stays light", async ({ page }) => {
    const sizes = [];
    page.on("response", async (response) => sizes.push(response.body().then((body) => body.length, () => 0)));
    await page.goto("", { waitUntil: "networkidle" });
    const total = (await Promise.all(sizes)).reduce((sum, size) => sum + size, 0);
    expect(total).toBeLessThan(350 * 1024);
  });
});

test.describe("demo", () => {
  test("phones connect, switch, change theme and take a new access", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, "demo/");
    for (const [kind, off, first, second] of [["ios", "Not connected", "Frankfurt · TLS", "Helsinki · REALITY"], ["android", "VPN is off", "Frankfurt · REALITY", "Helsinki · TLS"]]) {
      const phone = page.locator(`[data-phone="${kind}"]`);
      const verdict = phone.locator(".p-status strong");
      await phone.scrollIntoViewIfNeeded();
      await expect(verdict).toHaveText("VPN is on", { timeout: 8000 });
      await expect(phone.locator(".p-target")).toHaveText(first);
      await phone.getByRole("button", { name: second }).click();
      await expect(phone).toHaveAttribute("data-state", "switching");
      await expect(verdict).toHaveText("VPN is on");
      await expect(phone.locator(".p-target")).toHaveText(second);
      await phone.getByRole("button", { name: "Disconnect" }).click();
      await expect(verdict).toHaveText(off);

      await phone.getByRole("button", { name: "Settings" }).press("Enter");
      await phone.getByRole("button", { name: "Light" }).click();
      await expect(phone).toHaveAttribute("data-theme", "light");
      await phone.getByRole("button", { name: /^Add / }).click();
      await phone.getByRole("button", { name: "Scan QR code" }).click();
      await expect(phone.getByText("Code recognized")).toBeVisible({ timeout: 4000 });
      await expect(phone.getByRole("button", { name: "Amsterdam · REALITY" })).toBeVisible({ timeout: 4000 });
      await expect(verdict).toHaveText(off);
    }
    const { violations } = await new AxeBuilder({ page }).include(".demo-phones").analyze();
    expect(violations.map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target).join(" | ")}`)).toEqual([]);
  });

  test("a narrow screen shows one phone at a time", async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await open(page, "demo/");
    await expect(page.locator('[data-phone="ios"]')).toBeVisible();
    await expect(page.locator('[data-phone="android"]')).toBeHidden();
    await page.getByRole("button", { name: "Android", exact: true }).click();
    await expect(page.locator('[data-phone="ios"]')).toBeHidden();
    await expect(page.locator('[data-phone="android"]')).toBeVisible();
    // The desktop app is offered as a recording and a link, not as a tiny window.
    await expect(page.locator("#desk-window")).toBeHidden();
    await expect(page.locator(".desk-small video")).toBeVisible();
    await expect(page.locator('.desk-small a[href^="desk/"]')).toBeVisible();
  });

  test("the terminal answers, remembers and explains mistakes", async ({ page }) => {
    await open(page, "demo/");
    const input = page.getByRole("textbox", { name: "Command" });
    const log = page.getByRole("log");
    const run = async (command, answer) => {
      await input.fill(command);
      await input.press("Enter");
      await expect(log).toContainText(answer);
    };
    await run("ovpn user add --username sofia --expiry 2099-01-31", "user added on 2 servers: sofia");
    await run("./ovpn user quota-set --username=sofia --monthly-gb=50", "quota updated for user sofia on 2 servers");
    await run("ovpn user list --server frankfurt", /sofia@global +│ ok +│ 2099-01-31 │ 0\.00GB \/ 50\.00GB/);
    await run("ovpn user disable --username sofia", "user sofia disabled on 2 servers");
    await run("ovpn user link --server frankfurt --username sofia", "@fra.example.com:443");
    await expect(log.getByRole("img")).toBeVisible();
    await run("ovpn user list", 'Error: required flag(s) "server" not set');
    await run("ovpn doctor nowhere", "Error: not found");
    await run("rm -rf /", "This sample does not have that command.");
    await run("ovpn --dry-run user add --username lucas", "dry-run: local state and servers unchanged");
    await input.press("ArrowUp");
    await expect(input).toHaveValue("ovpn --dry-run user add --username lucas");
    await run("clear", "");
    await expect(log.locator(".t-row")).toHaveCount(0);
    // Every table is a clean rectangle.
    await run("ovpn user top --server frankfurt", "daniel");
    await expect(log).toContainText("╯");
    const widths = await log.locator(".t-row").evaluateAll((rows) => new Set(rows.map((row) => row.textContent).filter((text) => /^[╭│├╰]/.test(text)).map((text) => text.length)).size);
    expect(widths).toBe(1);
  });

  test("every suggested command works", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page, "demo/");
    const source = read("assets/terminal.js");
    const commands = new Set([...source.matchAll(/["`]((?:ovpn) [^"`]+)["`]/g)].map(([, text]) => text.replace(/\$\{date\((\d+)\)\}/, "2099-01-31")).filter((text) => !text.includes("${")));
    expect(commands.size).toBeGreaterThan(12);
    const input = page.getByRole("textbox", { name: "Command" });
    // sofia must exist before the others can use her.
    for (const command of ["ovpn user add --username sofia", ...[...commands].filter((text) => text !== "ovpn user add --username sofia")]) {
      await input.fill(command);
      await input.press("Enter");
    }
    await expect(page.locator(".t-error")).toHaveCount(0);
    // The greeting and the remark next to the demo code.
    await expect(page.locator(".t-note")).toHaveCount(2);
  });

  test("the terminal uses only commands and flags of the program", () => {
    const folder = fileURLToPath(new URL("../../internal/cli/", import.meta.url));
    const program = readdirSync(folder).filter((name) => name.endsWith(".go") && !name.endsWith("_test.go")).map((name) => readFileSync(folder + name, "utf8")).join("\n");
    const source = read("assets/terminal.js");
    const table = source.slice(source.indexOf("const commands = {"), source.indexOf("function toggle("));
    const names = [...table.matchAll(/^ {4}"([a-z -]+)": \{/gm)].map(([, name]) => name);
    expect(names).toHaveLength(11);
    for (const word of new Set(names.flatMap((name) => name.split(" ")))) {
      // enable and disable are built by one function that receives the name.
      expect(program, word).toMatch(new RegExp(`Use: *"${word}[" ]|\\("${word}"`));
    }
    const flags = new Set([...table.matchAll(/flags: \[([^\]]+)\]/g)].flatMap(([, list]) => list.match(/[\w-]+/g)));
    for (const flag of [...flags, "dry-run"]) expect(program, flag).toMatch(new RegExp(`Var(P)?\\([^\\n]*"${flag}"`));
  });

  test("the desktop app starts on request and takes a click", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    const loaded = [];
    page.on("request", (request) => request.url().includes("/demo/desk/") && loaded.push(request.url()));
    await open(page, "demo/");
    expect(loaded).toEqual([]);
    await page.getByRole("button", { name: "Start the desktop app" }).click();
    const desk = page.frameLocator("#desk-window iframe");
    await expect(desk.getByRole("heading", { name: "Access works" })).toBeVisible({ timeout: 15000 });
    await desk.getByRole("button", { name: "Extend" }).click();
    await expect(desk.getByRole("dialog")).toBeVisible();
  });

  test("the desktop app shrinks to fit a smaller window", async ({ page }) => {
    await page.setViewportSize({ width: 1000, height: 800 });
    await open(page, "demo/");
    await page.getByRole("button", { name: "Start the desktop app" }).click();
    await expect(page.locator("#desk-window")).toHaveClass(/is-live/, { timeout: 15000 });
    const sizes = await page.evaluate(() => {
      const [frame, body] = ["iframe", ".window-body"].map((name) => document.querySelector(`#desk-window ${name}`));
      return { inside: frame.contentWindow.innerWidth, gap: Math.abs(frame.getBoundingClientRect().width - body.getBoundingClientRect().width) };
    });
    expect(sizes.inside).toBeGreaterThanOrEqual(1099);
    expect(sizes.gap).toBeLessThan(2);
  });

  test("what a visitor does in a sandbox stays in the page", async ({ page, context }) => {
    test.setTimeout(90000);
    await page.setViewportSize({ width: 1440, height: 900 });
    // The outside requests themselves are caught for every test above.
    const sent = [];
    page.on("request", (request) => (request.method() !== "GET" || /visitor/.test(decodeURIComponent(request.url()))) && sent.push(`${request.method()} ${request.url()}`));
    page.on("websocket", (socket) => sent.push(socket.url()));
    await open(page, "demo/");

    await page.getByRole("textbox", { name: "Command" }).fill("ovpn user add --username visitor-one");
    await page.getByRole("button", { name: "Run" }).click();
    await expect(page.getByRole("log")).toContainText("user added on 2 servers: visitor-one");
    await page.getByRole("textbox", { name: "Command" }).fill("ovpn user link --server helsinki --username visitor-one");
    await page.getByRole("button", { name: "Run" }).click();
    await expect(page.getByRole("log").getByRole("img", { name: "Demo QR code, no access" })).toHaveAttribute("src", "../assets/qr-demo.svg");

    for (const kind of ["ios", "android"]) {
      const phone = page.locator(`[data-phone="${kind}"]`);
      await phone.getByRole("button", { name: "Settings" }).click();
      await phone.getByRole("button", { name: /^Add / }).click();
      await phone.getByRole("button", { name: "Paste code or link" }).click();
      await phone.getByRole("button", { name: "Amsterdam · REALITY" }).click();
    }

    await page.getByRole("button", { name: "Start the desktop app" }).click();
    const desk = page.frameLocator("#desk-window iframe");
    await expect(desk.getByRole("heading", { name: "Access works" })).toBeVisible({ timeout: 15000 });
    for (const view of ["Servers", "Activity", "Users"]) await desk.getByRole("button", { name: view, exact: true }).first().click();
    await desk.getByRole("button", { name: /Create and share/ }).click();
    const dialog = desk.getByRole("dialog");
    await dialog.getByLabel("User", { exact: true }).fill("visitor-two");
    await dialog.getByRole("button", { name: "Review changes" }).click();
    await dialog.getByRole("button", { name: "Apply changes" }).click();
    await expect(dialog.getByRole("img").first()).toBeVisible({ timeout: 40000 });
    // The code is one fixed picture, never made from what somebody typed.
    expect(await dialog.getByRole("img").first().getAttribute("src")).toMatch(/\/assets\/qr-[\w-]+\.png$/);
    await expect(dialog.getByRole("textbox").last()).toHaveValue("https://agentram.github.io/ovpn/demo/code/");

    expect(sent).toEqual([]);
    expect(await context.cookies()).toEqual([]);
    const kept = await page.evaluate(async () => ({ local: Object.keys(localStorage), session: Object.keys(sessionStorage), databases: (await indexedDB.databases()).length }));
    expect(kept.local.filter((key) => !["ovpn-desk.theme", "ovpn-desk.language"].includes(key))).toEqual([]);
    expect({ ...kept, local: 0 }).toEqual({ local: 0, session: [], databases: 0 });
  });

  test("sandbox pages may not connect anywhere", () => {
    for (const name of ["index.html", "demo/index.html", "demo/code/index.html", "demo/desk/index.html"]) {
      const policy = /Content-Security-Policy" content="([^"]+)"/.exec(read(name))[1];
      for (const rule of ["default-src 'none'", "script-src 'self'", "connect-src 'none'", "form-action 'none'"]) {
        if (rule.startsWith("script") && name === "demo/code/index.html") expect(policy).not.toContain("script-src");
        else expect(policy, name).toContain(rule);
      }
    }
  });

  test("the demo code leads to a page that says so", async ({ page }) => {
    // The code was decoded once by hand; the hash keeps it from changing unnoticed.
    expect(createHash("sha256").update(read("assets/qr-demo.svg")).digest("hex")).toBe("22ae1829581f2ae2448d970997753d94e034b7716fa6753eaacdf46aa1de16f9");
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, "demo/code/");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("You scanned a\u00a0demo\u00a0code");
    await expect(page.locator('meta[name="robots"]')).toHaveAttribute("content", "noindex");
    expect(read("sitemap.xml")).not.toContain("demo/code");
    await page.getByRole("link", { name: "Back to the demo" }).click();
    await expect(page).toHaveURL(/\/ovpn\/demo\/$/);
    await page.goBack();
    await page.getByRole("link", { name: "Set up your own server" }).click();
    await expect(page).toHaveURL(/\/ovpn\/#quick-start$/);
  });

  test("the desktop app comes with the licenses of its libraries", async ({ page }) => {
    await open(page, "demo/");
    const link = page.getByRole("link", { name: "Licenses of the libraries in this demo" });
    await expect(link).toHaveAttribute("href", "desk/licenses.md");
    const text = read("demo/desk/licenses.md");
    expect(text).toContain("## react-dom");
    expect(text).toContain("Permission is hereby granted, free of charge");
  });

  test("the desktop app carries nothing from the computer that built it", () => {
    const files = readdirSync(`${docs}demo/desk`, { recursive: true, withFileTypes: true }).filter((file) => file.isFile() && !file.name.endsWith(".png"));
    expect(files.length).toBeGreaterThan(4);
    const text = files.map((file) => readFileSync(`${file.parentPath}/${file.name}`, "utf8")).join("\n");
    expect(text).not.toMatch(/\/Users\/\w|\/home\/\w|C:\\\\Users/);
    // The program fills in the account name of the current user as the default SSH user.
    for (const [, value] of text.matchAll(/"name":"ssh-user"[^}]*?"default":"([^"]*)"/g)) expect(["", "root"]).toContain(value);
  });
});

test.describe("companion apps", () => {
  const repositories = ["ovpn-desktop-manager", "ovpn-android-client", "ovpn-ios-client"];

  test("are named but not linked while the repositories are private", async ({ page }) => {
    test.skip(!/appsPublic: false/.test(read("assets/site-config.js")), "the apps are public");
    await open(page, "");
    for (const name of repositories) await expect(page.locator(`a[href*="${name}"]`)).toHaveCount(0);
    for (const note of await page.locator('[data-apps="soon"]').all()) await expect(note).toBeVisible();
    for (const link of await page.locator("[data-app]").all()) await expect(link).toBeHidden();
  });

  test("get their links from one switch", async ({ page }) => {
    await page.route("**/assets/site-config.js", (route) => route.fulfill({
      contentType: "text/javascript",
      body: read("assets/site-config.js").replace("appsPublic: false", "appsPublic: true"),
    }));
    await open(page, "");
    for (const name of repositories) await expect(page.locator(`a[href="https://github.com/agentram/${name}"]`)).toBeVisible();
    for (const note of await page.locator('[data-apps="soon"]').all()) await expect(note).toBeHidden();
    await expect(page.locator(".site-footer")).toContainText("OVPN Core, OVPN Desk and O Tunnel are licensed");
  });
});

test.describe("donations", () => {
  // Change these values only together with a deliberate change of the wallets.
  const wallets = {
    btc: ["bc1q3qmz2lhefkrtyvh2rhz20gm94u8cy595avzwrg", "btc-qr.png", "f0f9ed49395a74bb2160f1f4435ff8dac26f9ee15bb6f2de2d25fb5e9c022b47"],
    eth: ["0xd327c5bC86c49116398bb7E063564fc91F872650", "eth-erc20-qr.png", "765a85e93ffcf3b8daddd048fe2ec85c32a0a6e825d1f9ce994a90cc3271efa8"],
    sol: ["cxnECrtTpgBk4XL2Jy9DKBPu4kscrMTNPt1Nyr15sWQ", "sol-qr.png", "70df9363c90fece4199b7cfd60b3fc797f1b1327ead682d558bb1a26c418d485"],
    ton: ["UQAuILzH7xJDYZlMpO0XFvr1-FvmEH-c5VFRwqiZGME_JnsK", "ton-qr.png", "9cce36d168622241a6340f0751c9ac99397ab6608f66e7484fb372757d4526fe"],
    "usdt-erc20": ["0xd327c5bC86c49116398bb7E063564fc91F872650", "usdt-erc20-qr.png", "765a85e93ffcf3b8daddd048fe2ec85c32a0a6e825d1f9ce994a90cc3271efa8"],
    "usdt-trc20": ["TXFGaN9tNkHsUjbLXv4AJCoZ9z3DdcF4J2", "usdt-trc20-qr.png", "25c5ef9e57533d3d6e726859a0d626a301341746045a5fd3b1e38aa78d4557e7"],
  };

  test("addresses and QR codes are the known ones", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await open(page, "donate/");
    await expect(page.locator(".coins > li")).toHaveCount(Object.keys(wallets).length);
    for (const [id, [address, image, hash]] of Object.entries(wallets)) {
      const row = page.locator(`#${id}`);
      await expect(row.locator("code")).toHaveText(address);
      await expect(row.locator("img")).toHaveAttribute("src", `assets/${image}`);
      expect(createHash("sha256").update(readFileSync(`${docs}donate/assets/${image}`)).digest("hex")).toBe(hash);
      await row.getByRole("button").click();
      await expect(row.getByRole("button")).toHaveText("Copied");
      expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(address);
    }
  });
});

test.describe("guides", () => {
  for (const name of guides) {
    test(`${name} renders and is listed`, async ({ page }) => {
      await open(page, `doc.html?doc=${name}`);
      await expect(page.locator(`#doc-nav a[aria-current="page"]`)).toHaveCount(1);
      const text = await page.locator("#doc-content").evaluate((article) => {
        const copy = article.cloneNode(true);
        copy.querySelectorAll("code").forEach((code) => code.remove());
        return copy.textContent;
      });
      expect(text).not.toMatch(/```|\*\*|\]\(|^#{1,6} /m);
    });
  }

  test("an old deep link lands on its heading", async ({ page }) => {
    await open(page, "doc.html?doc=transports.md#enable-and-test");
    await expect(page.locator("#enable-and-test")).toBeInViewport();
  });

  test("the menu and the first page come from the index of the guides", async ({ page }) => {
    await page.route("**/README.md", (route) => route.fulfill({ contentType: "text/markdown", body: [
      "# OVPN documentation", "", "Start with the [quick start](../README.md#quick-start).", "", "## For operators", "", "**Run**", "",
      "- [Brand new guide](brand-new.md): text", "- [Host setup](../README.ansible.md): text", "- [Client guide](clients.md) ([Russian](clients-ru.md)): text", "",
      "## Related projects", "", "- [OVPN Desk](https://github.com/agentram/ovpn-desktop-manager): desktop app",
    ].join("\n") }));
    await open(page, "doc.html");
    const menu = page.locator("#doc-nav");
    await expect(menu.getByRole("link", { name: "Brand new guide" })).toHaveAttribute("href", "doc.html?doc=brand-new.md");
    await expect(menu.getByRole("link", { name: "Host setup" })).toHaveAttribute("href", "https://github.com/agentram/ovpn/blob/main/README.ansible.md");
    await expect(menu.getByRole("link", { name: "Инструкция по подключению" })).toBeVisible();
    await expect(page.locator("#doc-content").getByRole("link", { name: "quick start" })).toHaveAttribute("href", "https://github.com/agentram/ovpn/blob/main/README.md#quick-start");
    if (/appsPublic: false/.test(read("assets/site-config.js"))) await expect(page.locator('a[href*="ovpn-desktop-manager"]')).toHaveCount(0);
  });

  test("code in a guide copies exactly", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await open(page, "doc.html?doc=cli.md");
    const block = page.locator("#doc-content .code").first();
    await block.getByRole("button").click();
    await expect(block.getByRole("button")).toHaveText("Copied");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(await block.locator("code").textContent());
  });

  test("an unknown guide says so", async ({ page }) => {
    await page.goto("doc.html?doc=../../secret");
    await expect(page.locator("#doc-content h1")).toHaveText("There is no such guide");
  });
});

test("every local link and anchor exists", async ({ page, baseURL }) => {
  const anchors = new Map();
  const found = [];
  const paths = ["", "demo/", "demo/code/", "support/", "donate/", "doc.html", ...guides.map((name) => `doc.html?doc=${name}`)];
  for (const path of paths) {
    await open(page, path);
    const url = new URL(path, baseURL);
    anchors.set(url.pathname + url.search, new Set(await page.$$eval("[id]", (list) => list.map(({ id }) => id))));
    for (const href of await page.$$eval("a[href]", (list) => list.map((link) => link.href))) found.push([path, href]);
  }
  // These anchors of the previous site are linked from outside.
  for (const id of ["quick-start", "design", "architecture", "automation", "docs"]) {
    expect(anchors.get("/ovpn/")).toContain(id);
  }
  const broken = [];
  for (const [from, href] of found) {
    const url = new URL(href);
    if (url.origin !== new URL(baseURL).origin) {
      const file = /^\/agentram\/ovpn\/(?:blob|tree)\/main\/(.+)$/.exec(url.pathname);
      if (url.hostname === "github.com" && file && !existsSync(`${docs}../${decodeURIComponent(file[1])}`)) broken.push(`${from} -> ${href}`);
      continue;
    }
    const guide = url.searchParams.get("doc");
    if (guide && !guides.includes(guide)) broken.push(`${from} -> ${href}`);
    const known = anchors.get(url.pathname + url.search);
    const missing = known
      ? url.hash && !known.has(decodeURIComponent(url.hash.slice(1)))
      : !existsSync(docs + url.pathname.replace(/^\/ovpn\//, ""));
    if (missing) broken.push(`${from} -> ${href}`);
  }
  expect([...new Set(broken)]).toEqual([]);
});

test("examples use only reserved addresses and names", () => {
  for (const name of ["index.html", "demo/index.html", "support/index.html", "assets/home.js", "assets/phone.js", "assets/terminal.js", "assets/qr-demo.svg"]) {
    for (const [address] of read(name).matchAll(/\b\d{1,3}(?:\.\d{1,3}){3}\b/g)) {
      expect(address).toMatch(/^203\.0\.113\./);
    }
  }
});

test("every page describes itself", async ({ page, baseURL }) => {
  for (const path of ["", "demo/", "support/", "donate/", "doc.html?doc=cli.md"]) {
    await open(page, path);
    const meta = await page.evaluate(() => ({
      title: document.title,
      description: document.querySelector('meta[name="description"]').content,
      image: document.querySelector('meta[property="og:image"]').content,
      policy: document.querySelector('meta[http-equiv="Content-Security-Policy"]').content,
      icons: [...document.querySelectorAll('link[rel*="icon"]')].map((link) => link.href),
    }));
    expect(meta.title).toContain("OVPN");
    expect(meta.description.length).toBeGreaterThan(50);
    expect(meta.policy).not.toContain("unsafe");
    for (const url of [meta.image, ...meta.icons]) {
      expect(existsSync(docs + new URL(url).pathname.replace(/^\/ovpn\//, "")), url).toBe(true);
    }
  }
  const map = read("sitemap.xml");
  for (const path of ["", "doc.html", "demo/", "support/", "donate/"]) expect(map).toContain(`<loc>https://agentram.github.io/ovpn/${path}</loc>`);
  expect(baseURL).toContain("/ovpn/");
});
