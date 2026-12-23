import { createHash } from "node:crypto";
import { existsSync, readFileSync, readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

const docs = fileURLToPath(new URL("../../docs/", import.meta.url));
const read = (name) => readFileSync(docs + name, "utf8");
const guides = readdirSync(docs).filter((name) => name.endsWith(".md"));
const pages = ["", "donate/", "doc.html?doc=clients.md", "doc.html?doc=cli.md"];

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
        const cut = await page.$$eval("button, .button, .pool-node, .phone-status, .phone-profile, h1, h2, h3", (list) =>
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
      typing: document.querySelectorAll(".is-typing").length,
    }))).toEqual({ running: 0, film: true, typing: 0 });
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

  test("stays light", async ({ page }) => {
    const sizes = [];
    page.on("response", async (response) => sizes.push(response.body().then((body) => body.length, () => 0)));
    await page.goto("", { waitUntil: "networkidle" });
    const total = (await Promise.all(sizes)).reduce((sum, size) => sum + size, 0);
    expect(total).toBeLessThan(350 * 1024);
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

  test("an unknown guide says so", async ({ page }) => {
    await page.goto("doc.html?doc=../../secret");
    await expect(page.locator("#doc-content h1")).toHaveText("There is no such guide");
  });
});

test("every local link and anchor exists", async ({ page, baseURL }) => {
  const anchors = new Map();
  const found = [];
  const paths = ["", "donate/", ...guides.map((name) => `doc.html?doc=${name}`)];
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
    const known = anchors.get(url.pathname + url.search);
    const missing = known
      ? url.hash && !known.has(decodeURIComponent(url.hash.slice(1)))
      : !existsSync(docs + url.pathname.replace(/^\/ovpn\//, ""));
    if (missing) broken.push(`${from} -> ${href}`);
  }
  expect([...new Set(broken)]).toEqual([]);
});

test("examples use only reserved addresses and names", () => {
  for (const name of ["index.html", "assets/home.js", "assets/qr-demo.svg"]) {
    for (const [address] of read(name).matchAll(/\b\d{1,3}(?:\.\d{1,3}){3}\b/g)) {
      expect(address).toMatch(/^(192\.0\.2|198\.51\.100|203\.0\.113)\./);
    }
  }
});

test("every page describes itself", async ({ page, baseURL }) => {
  for (const path of ["", "donate/", "doc.html?doc=cli.md"]) {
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
  for (const path of ["", "doc.html", "donate/"]) expect(map).toContain(`<loc>https://agentram.github.io/ovpn/${path}</loc>`);
  expect(baseURL).toContain("/ovpn/");
});
