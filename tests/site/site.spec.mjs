import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

const docs = fileURLToPath(new URL("../../docs/", import.meta.url));
const read = (name) => readFileSync(docs + name, "utf8");
const guides = readdirSync(docs).filter((name) => name.endsWith(".md"));
const pages = ["", "demo/", "demo/code/", "support/", "donate/", "doc.html", "doc.html?doc=clients.md", "doc.html?doc=cli.md"];
const languages = { "": "en", "ru/": "ru", "zh/": "zh-Hans" };
const translated = Object.keys(languages).filter(Boolean).flatMap((folder) => pages.filter((path) => path !== "doc.html?doc=clients.md").map((path) => folder + path));

// Every page must stay silent: no script errors, blocked resources or failed requests.
test.beforeEach(async ({ page }, info) => {
  const problems = [];
  info.problems = problems;
  page.on("console", (message) => ["error", "warning"].includes(message.type()) && problems.push(message.text()));
  page.on("pageerror", (error) => problems.push(error.message));
  page.on("response", (response) => response.status() >= 400 && problems.push(`${response.status()} ${response.url()}`));
  page.on("request", (request) => {
    const url = new URL(request.url());
    // WebKit draws the buttons of its video player from blob: pictures of the page itself.
    if (new URL(url.origin === "null" ? "data:" : url.origin).hostname !== "127.0.0.1" && url.protocol !== "data:") problems.push(`outside request: ${url}`);
  });
});
test.afterEach(({}, info) => expect(info.problems).toEqual([]));

// The dialogs of the desktop app are fixed in its frame. A click there cannot scroll the page
// around the frame, and an earlier click may have moved it.
const showDesk = (page) => page.locator("#desk-window").evaluate((element) => element.scrollIntoView({ block: "end", behavior: "instant" }));

// WebKit knows no permission to write: a click is enough there.
const allowClipboard = (context) => context.grantPermissions(context.browser().browserType().name() === "webkit" ? ["clipboard-read"] : ["clipboard-read", "clipboard-write"]);

async function open(page, path) {
  await page.goto(path);
  if (path.includes("doc.html")) await expect(page.locator("#doc-content h1")).toBeVisible();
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
  for (const width of [360, 768, 1024, 1440]) {
    for (const path of [...pages, ...translated]) {
      test(`${path || "home"} has no horizontal scroll at ${width}px`, async ({ page }) => {
        await page.setViewportSize({ width, height: 800 });
        await open(page, path);
        await scrollThrough(page);
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
        // Text must not leave its button or label either.
        const cut = await page.$$eval("button:not(.p-orb), .button, .pool-node, .phone-status, .vpn-switch span, .orb .both > *, .languages a, h1, h2, h3", (list) =>
          list.filter((element) => element.clientWidth && element.scrollWidth > element.clientWidth + 1).map((element) => element.textContent.trim()));
        expect(cut).toEqual([]);
        // Nothing in the picture of the first screen may lie on top of something else.
        const overlaps = await page.evaluate(() => {
          const boxes = [".phone", ".watcher", ".rack", ".sites li:nth-child(1)", ".sites li:nth-child(2)", ".sites li:nth-child(3)", ".way-cli .term", ".way-desk img", ".way-phone .way-picture"].map((name) => [name, document.querySelector(name)?.getBoundingClientRect()]).filter(([, box]) => box);
          return boxes.flatMap(([a, one], i) => boxes.slice(i + 1).filter(([, two]) => one.left < two.right && two.left < one.right && one.top < two.bottom && two.top < one.bottom).map(([b]) => `${a} and ${b}`));
        });
        expect(overlaps).toEqual([]);
      });
    }
  }
});

test.describe("accessibility", () => {
  for (const path of [...pages, ...translated]) {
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

  test("the protected state of the first screen passes axe", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page, "");
    await page.locator("#orb").click();
    await expect(page.locator("#vpn-on")).toBeChecked();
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
  test("shows the VPN by itself once and then obeys the visitor", async ({ page }) => {
    await open(page, "");
    const [off, on] = [page.locator("#vpn-off"), page.locator("#vpn-on")];
    const status = page.locator(".phone-status");
    await expect(off).toBeChecked();
    // There is time to read the first state.
    await page.waitForTimeout(1800);
    await expect(off).toBeChecked();
    await expect(on).toBeChecked({ timeout: 8000 });
    await expect(status.getByText("VPN is on")).toBeVisible();
    await page.locator("#route").getByRole("button", { name: "Disconnect" }).press("Enter");
    await expect(off).toBeChecked();
    await page.waitForTimeout(3500);
    await expect(off).toBeChecked();
    await expect(status.getByText("Not connected")).toBeVisible();
    // The switch above the picture does the same as the button.
    await page.locator(".vpn-switch label").last().click();
    await expect(page.locator("#route").getByRole("button", { name: "Disconnect" })).toBeVisible();
    await page.keyboard.press("ArrowLeft");
    await expect(page.locator("#route").getByRole("button", { name: "Connect", exact: true })).toBeVisible();
  });

  test("the whole picture fits on the first screen of a laptop", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    for (const folder of Object.keys(languages)) {
      await open(page, folder);
      expect(await page.locator(".sites").evaluate((list) => list.getBoundingClientRect().bottom), folder).toBeLessThan(900);
    }
  });

  test("a visitor who was faster is left alone", async ({ page }) => {
    await open(page, "");
    await page.locator(".vpn-switch label").last().click();
    await page.locator(".vpn-switch label").first().click();
    await page.waitForTimeout(3600);
    await expect(page.locator("#vpn-off")).toBeChecked();
  });

  for (const folder of Object.keys(languages)) {
    for (const width of [360, 1440]) {
      test(`${folder || "home"} does not move while it loads at ${width}px`, async ({ page }) => {
        // The fonts arrive late, as on a slow connection.
        await page.route("**/*.woff2", async (route) => {
          await new Promise((done) => { setTimeout(done, 700); });
          await route.continue();
        });
        await page.addInitScript(() => {
          window.shift = 0;
          if (PerformanceObserver.supportedEntryTypes.includes("layout-shift")) {
            new PerformanceObserver((list) => list.getEntries().forEach((entry) => { window.shift += entry.value; })).observe({ type: "layout-shift", buffered: true });
          }
        });
        await page.setViewportSize({ width, height: 900 });
        await page.goto(folder, { waitUntil: "commit" });
        await page.locator(".sites li").last().waitFor();
        const places = () => page.evaluate(() => [".phone", ".rack", ".watcher", ".sites", ".vpn-switch"].map((name) => {
          const { x, y, width: wide, height } = document.querySelector(name).getBoundingClientRect();
          return [name, x + scrollX, y + scrollY, wide, height].map((value) => (typeof value === "number" ? Math.round(value) : value)).join(" ");
        }));
        await page.waitForLoadState("load");
        const before = await places();
        // On a phone the picture starts lower; it waits until it is on screen.
        await page.locator(".vpn-switch").evaluate((element) => element.scrollIntoView({ behavior: "instant" }));
        await expect(page.locator("#vpn-on")).toBeChecked({ timeout: 8000 });
        await page.waitForTimeout(1300);
        // Only the connection changes: nothing has another place or size.
        expect(await places()).toEqual(before);
        expect(await page.evaluate(() => window.shift)).toBeLessThan(0.02);
      });
    }
  }

  test("keeps still when reduced motion is asked for", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page, "");
    await page.waitForTimeout(3200);
    await expect(page.locator("#vpn-off")).toBeChecked();
    await scrollThrough(page);
    await page.locator("#film").scrollIntoViewIfNeeded();
    await page.waitForTimeout(300);
    expect(await page.evaluate(() => ({
      running: document.getAnimations().filter((animation) => animation.playState === "running").length,
      film: document.querySelector("#film").paused,
      typing: document.querySelectorAll(".is-typing").length,
      dark: document.querySelectorAll(".cable-lamp:not(.is-lit)").length,
    }))).toEqual({ running: 0, film: true, typing: 0, dark: 0 });
  });

  test("shows everything without scripts", async ({ browser }) => {
    const context = await browser.newContext({ javaScriptEnabled: false });
    const page = await context.newPage();
    await page.goto("http://127.0.0.1:4179/xraykeeper/");
    await expect(page.locator(".site-nav")).toBeVisible();
    for (const stage of await page.locator(".stage").all()) await expect(stage).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    expect(await page.locator(".site-header").evaluate((header) => header.offsetHeight)).toBeLessThan(200);
    // The switch of the first screen is made of plain radio buttons.
    await page.locator(".vpn-switch label").last().click();
    await expect(page.locator(".rack").getByText("Xray, VLESS + REALITY")).toBeVisible();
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
    await expect(stages.nth(3).locator(".cmd")).toContainText("xraykeeper user link --server frankfurt");
  });

  test("the recording plays in view, pauses and jumps to a chapter", async ({ page }) => {
    await open(page, "");
    const film = page.locator("#film");
    await film.scrollIntoViewIfNeeded();
    await expect.poll(() => film.evaluate((video) => !video.paused && video.currentTime > 0)).toBe(true);
    await page.getByRole("button", { name: "Share the code" }).click();
    await expect.poll(() => film.evaluate((video) => video.currentTime)).toBeGreaterThan(14);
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
    await page.locator("#pool").getByRole("switch", { name: "frankfurt" }).click();
    await expect(status).toHaveText("frankfurt is off. New connections go to helsinki.");
    await page.locator("#pool").getByRole("switch", { name: "helsinki" }).click();
    await expect(status).toHaveText("Both are off, so this traffic stops. The entry server does not send it out by itself.");
    await page.locator("#pool").getByRole("switch", { name: "frankfurt" }).click();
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

  test("a server that is switched on arrives in the app", async ({ page }) => {
    await open(page, "");
    const share = page.locator(".share");
    const app = share.locator(".share-app li:visible");
    await expect(app).toHaveText(["frankfurt", "helsinki"]);
    await share.getByRole("switch", { name: "amsterdam" }).click();
    await expect(app).toHaveText(["frankfurt", "helsinki", "amsterdam"]);
    await expect(share.getByRole("status")).toHaveText("amsterdam is in the list now. The link is the same.");
    for (const name of ["frankfurt", "helsinki", "amsterdam"]) await share.getByRole("switch", { name }).press("Space");
    await expect(app).toHaveCount(0);
    await expect(share.getByRole("status")).toContainText("The list is empty.");
  });

  test("the facts on the page match the code", () => {
    const repository = fileURLToPath(new URL("../../", import.meta.url));
    const file = (name) => readFileSync(repository + name, "utf8");
    const home = read("index.html");
    // Versions go out of date, so the pages name none.
    const versions = [file("VERSION").trim(), /DefaultXrayVersion\s*= "([^"]+)"/.exec(file("internal/defaults/images.go"))[1], /^go (\S+)/m.exec(file("go.mod"))[1]];
    for (const name of ["index.html", "demo/index.html", "support/index.html", "donate/index.html", "doc.html", "assets/terminal.js", "assets/home.js", "assets/phone.js"]) {
      for (const version of versions) expect(read(name), name).not.toContain(version);
      expect(read(name), name).not.toMatch(/\bnot public yet|coming soon|\bnot in the app stores/i);
    }
    // The other profiles use these ports.
    const profiles = file("internal/model/transport_profile.go");
    for (const [, id, port] of home.matchAll(/<code>(vless-[\w-]+)<\/code> <span>(\d+)\/tcp/g)) expect(profiles).toMatch(new RegExp(`Port:\\s+${port},\\s+InboundTag:\\s+"${id.replace("-tcp-vision", "")}"`));
    expect(file("internal/subscription/http.go")).toContain('"Profile-Update-Interval", "6"');
    expect(file("internal/deploy/deploy.go")).toMatch(/SnapshotRetentionCount = 7\b/);
    expect(file("internal/deploy/bundle.go")).toContain("inter 5s fall 2 rise 1");
    const tests = readdirSync(repository, { recursive: true }).filter((name) => /^(?:cmd|internal|scripts)\/.*_test\.go$/.test(name)).map(file).join("\n").match(/^func Test/gm).length;
    expect(tests).toBeGreaterThan(700);
    // Every command in the text is a command of the program.
    const program = readdirSync(`${repository}internal/cli`).filter((name) => name.endsWith(".go") && !name.endsWith("_test.go")).map((name) => file(`internal/cli/${name}`)).join("\n");
    for (const [, command] of home.matchAll(/<code>(?:xraykeeper )?((?:server|user|observe) [a-z -]+|deploy|doctor)<\/code>/g)) {
      for (const word of command.split(" ")) expect(program, command).toMatch(new RegExp(`(?:Use:\\s+|command\\()"${word}\\b`));
    }
  });

  test("a table reads as blocks on a phone", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, "doc.html?doc=transports.md");
    const table = page.locator(".table").first();
    expect(await table.evaluate((frame) => [frame.scrollWidth - frame.clientWidth, getComputedStyle(frame.querySelector("td:nth-child(4)"), "::before").content])).toEqual([0, '"Use case"']);
  });

  test("a link to a section lands on it", async ({ page }) => {
    for (const [width, height] of [[390, 844], [1024, 768], [1440, 900]]) {
      await page.setViewportSize({ width, height });
      for (const id of ["architecture", "deploy", "automation", "quick-start", "docs"]) {
        await page.goto("support/");
        await page.goto(`#${id}`.replace("#", "./#"));
        await page.waitForTimeout(400);
        const top = await page.locator(`#${id}`).evaluate((section) => section.getBoundingClientRect().top);
        const end = await page.evaluate(() => scrollY + innerHeight >= document.documentElement.scrollHeight - 2);
        if (!end) expect(Math.abs(top - 88), `${id} at ${width}`).toBeLessThan(6);
        else expect(top, `${id} at ${width}`).toBeLessThan(height / 2);
      }
    }
  });

  test("the choice of access keeps the height of the section", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, "");
    const height = () => page.locator("#access").evaluate((section) => section.offsetHeight);
    const before = await height();
    for (const tab of await page.getByRole("tab").all()) {
      await tab.click();
      expect(await height()).toBe(before);
    }
  });

  test("the phone menu closes when somebody taps next to it or scrolls", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, "");
    const [button, menu] = [page.getByRole("button", { name: "Menu" }), page.locator(".site-nav")];
    await button.click();
    await page.mouse.click(200, 800);
    await expect(menu).toBeHidden();
    await button.click();
    await page.evaluate(() => scrollTo(0, 300));
    await expect(menu).toBeHidden();
  });

  test("commands copy exactly", async ({ page, context }) => {
    await allowClipboard(context);
    await open(page, "");
    const block = page.locator(".copy").first();
    await block.getByRole("button").click();
    await expect(block.getByRole("button")).toHaveText("Copied");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(await block.locator("code").textContent());
  });

  test("the line follows the reader and lights a lamp at every section", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, "");
    const lamps = page.locator(".cable-lamp");
    const titles = await page.locator("main section:not(.hero) h2").count();
    await expect(lamps).toHaveCount(titles);
    await page.locator("#faq").evaluate((section) => section.scrollIntoView({ behavior: "instant" }));
    await expect.poll(() => page.locator(".cable-lamp.is-lit").count()).toBe(titles - 2);
    await page.evaluate(() => scrollTo({ top: 0, behavior: "instant" }));
    await expect(page.locator(".cable-lamp.is-lit")).toHaveCount(0);
  });

  for (const [width, height] of [[1440, 900], [390, 844]]) {
    test(`no screen is empty while scrolling at ${width}px`, async ({ page }) => {
      await page.setViewportSize({ width, height });
      await open(page, "");
      const empty = await page.evaluate(async () => {
        const found = [];
        const content = [...document.querySelectorAll("main :is(h1, h2, h3, p, pre, img, video, svg, button, li, dd)")];
        for (let y = 0; y < document.body.scrollHeight - innerHeight; y += innerHeight / 2) {
          scrollTo({ top: y, behavior: "instant" });
          await new Promise(requestAnimationFrame);
          // The parts of the window that hold something, in ten bands.
          const bands = new Set();
          for (const element of content) {
            const box = element.getBoundingClientRect();
            if (!box.height || getComputedStyle(element).visibility === "hidden") continue;
            for (let band = Math.max(0, Math.floor((box.top / innerHeight) * 10)); band < Math.min(10, (box.bottom / innerHeight) * 10); band += 1) bands.add(band);
          }
          if (bands.size < 5) found.push(`${y}: ${bands.size} of 10`);
        }
        return found;
      });
      expect(empty).toEqual([]);
    });
  }

  test("the command line, Desk and XrayKeeper Tunnel lead to their demos", async ({ page }) => {
    await open(page, "");
    const ways = page.locator("#ways article");
    await expect(ways.getByRole("heading")).toHaveText(["Command line", "XrayKeeper Desk", "XrayKeeper Tunnel"]);
    for (const [index, id] of ["cli", "desk", "phones"].entries()) {
      await page.goto("");
      await ways.nth(index).getByRole("link", { name: /^Try/ }).click();
      await expect(page).toHaveURL(new RegExp(`/xraykeeper/demo/#${id}$`));
      await expect(page.locator(`#${id}`)).toBeInViewport();
    }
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
      // The third profile scrolls inside its row; the screen keeps its width.
      expect(await phone.evaluate((body) => [...body.querySelectorAll("*")].filter((part) => !part.closest(".p-chips") && part.getBoundingClientRect().right > body.getBoundingClientRect().right + 6).length)).toBe(0);

      // Help connects with the other profile, and the settings do not cancel connecting.
      await phone.getByRole("button", { name: "Something not working?" }).click();
      await phone.getByRole("button", { name: /^Try / }).click();
      await phone.getByRole("button", { name: "Settings" }).click();
      await expect(verdict).toHaveText("VPN is on", { timeout: 8000 });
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
    await run("xraykeeper user add --username sofia --expiry 2099-01-31", "user added on 2 servers: sofia");
    await run("./xraykeeper user quota-set --username=sofia --monthly-gb=50", "quota updated for user sofia on 2 servers");
    await run("xraykeeper user list --server frankfurt", /sofia@global +│ ok +│ 2099-01-31 │ 0\.00GB \/ 50\.00GB/);
    await run("xraykeeper user disable --username sofia", "user sofia disabled on 2 servers");
    await run("xraykeeper user link --server frankfurt --username sofia", "@fra.example.com:443");
    await expect(log.getByRole("img")).toBeVisible();
    await run("xraykeeper user list", 'Error: required flag(s) "server" not set');
    await run("xraykeeper doctor nowhere", /Error: server "nowhere" not found\s*Next: .*xraykeeper server list.*Code: SERVER_NOT_FOUND/s);
    await run("xraykeeper server profile enable frankfurt vless-xhttp-vlessenc", "enabled profile vless-xhttp-vlessenc on frankfurt");
    await run("xraykeeper server profile list frankfurt", /vless-xhttp-vlessenc +│ fallback +│ 13180 │ yes/);
    await run("xraykeeper server profile enable frankfurt nothing", 'Error: unsupported transport profile "nothing"');
    await run("rm -rf /", "This sample does not have that command.");
    await run("xraykeeper --dry-run user add --username lucas", "dry-run: local state and servers unchanged");
    await run("xraykeeper user expiry-set --username sofia --date 2027-02-30", "Write the date as YYYY-MM-DD");
    await run("xraykeeper server add --name amsterdam --host 203.0.113.30 --domain ams.example.com", "server added: amsterdam (id=3 role=vpn)");
    await run("xraykeeper doctor amsterdam", "Install the server first: xraykeeper server init amsterdam");
    await run("xraykeeper server init amsterdam", "country of amsterdam: NL");
    await run("xraykeeper user list --server amsterdam", /sofia@global +│ disabled/);
    await run("xraykeeper --dry-run user add --username lucas", "dry-run: would add user lucas (lucas@global) on amsterdam");
    await input.press("ArrowUp");
    await expect(input).toHaveValue("xraykeeper --dry-run user add --username lucas");
    await run("clear", "");
    await expect(log.locator(".t-row")).toHaveCount(0);
  });

  for (const folder of Object.keys(languages)) {
    test(`tables of the terminal are clean rectangles in ${languages[folder]}`, async ({ page }) => {
      await open(page, `${folder}demo/`);
      const input = page.locator("#t-input");
      for (const command of ["xraykeeper user list --server frankfurt", "xraykeeper user top --server frankfurt"]) {
        await input.fill(command);
        await input.press("Enter");
      }
      await expect(page.locator(".t-row", { hasText: "╯" })).toHaveCount(3);
      const tables = await page.locator(".t-row").evaluateAll((rows) => {
        const found = [];
        for (const row of rows.filter(({ textContent }) => /^[╭│├╰]/.test(textContent))) {
          if (row.textContent.startsWith("╭")) found.push([]);
          const range = document.createRange();
          range.selectNodeContents(row);
          const boxes = [...range.getClientRects()];
          const upright = [...row.querySelectorAll(".box")].filter((box) => !box.textContent.startsWith("─")).map((box) => box.getBoundingClientRect().left);
          found.at(-1).push({ width: Math.max(...boxes.map((box) => box.right)) - Math.min(...boxes.map((box) => box.left)), upright });
        }
        return found;
      });
      expect(tables).toHaveLength(3);
      for (const lines of tables) {
        expect(lines.length).toBeGreaterThan(4);
        const widths = lines.map(({ width }) => width);
        expect(Math.max(...widths) - Math.min(...widths)).toBeLessThan(0.5);
        // The columns stand exactly above each other.
        for (const { upright } of lines) {
          expect(upright).toHaveLength(lines[0].upright.length);
          upright.forEach((left, column) => expect(Math.abs(left - lines[0].upright[column])).toBeLessThan(0.5));
        }
      }
    });
  }

  test("every suggested command works", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await open(page, "demo/");
    const source = read("assets/terminal.js");
    const commands = new Set([...source.matchAll(/["`]((?:xraykeeper) [^"`]+)["`]/g)].map(([, text]) => text.replace(/\$\{date\((\d+)\)\}/, "2099-01-31")).filter((text) => !text.includes("${") && !text.includes("<")));
    expect(commands.size).toBeGreaterThan(12);
    const input = page.getByRole("textbox", { name: "Command" });
    // sofia must exist before the others can use her.
    for (const command of ["xraykeeper user add --username sofia", ...[...commands].filter((text) => text !== "xraykeeper user add --username sofia")]) {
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
    expect(names).toHaveLength(15);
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

    await page.getByRole("textbox", { name: "Command" }).fill("xraykeeper user add --username visitor-one");
    await page.getByRole("button", { name: "Run" }).click();
    await expect(page.getByRole("log")).toContainText("user added on 2 servers: visitor-one");
    await page.getByRole("textbox", { name: "Command" }).fill("xraykeeper user link --server helsinki --username visitor-one");
    await page.getByRole("button", { name: "Run" }).click();
    await expect(page.getByRole("log").getByRole("img", { name: "Demo QR code, no access" })).toHaveAttribute("src", /\/xraykeeper\/assets\/qr-demo\.svg$/);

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
    await showDesk(page);
    await dialog.getByRole("button", { name: "Review changes" }).click();
    await dialog.getByRole("button", { name: "Apply changes" }).click();
    await expect(dialog.getByRole("img").first()).toBeVisible({ timeout: 40000 });
    // The code is one fixed picture, never made from what somebody typed.
    expect(await dialog.getByRole("img").first().getAttribute("src")).toMatch(/\/assets\/qr-[\w-]+\.png$/);
    await expect(dialog.getByRole("textbox").last()).toHaveValue("https://agentram.github.io/xraykeeper/demo/code/");

    expect(sent).toEqual([]);
    expect(await context.cookies()).toEqual([]);
    const kept = await page.evaluate(async () => ({ local: Object.keys(localStorage), session: Object.keys(sessionStorage), databases: (await indexedDB.databases()).length }));
    expect(kept.local.filter((key) => !["xraykeeper-desk.theme", "xraykeeper-desk.language"].includes(key))).toEqual([]);
    expect({ ...kept, local: 0 }).toEqual({ local: 0, session: [], databases: 0 });
  });

  test("typed code stays text", async ({ page, context }) => {
    test.setTimeout(60000);
    const attack = '"><img src=x onerror=alert(1)><script>alert(2)</script>';
    let ran = 0;
    page.on("dialog", (dialog) => { ran += 1; dialog.dismiss(); });
    context.on("page", () => { ran += 1; });
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, "demo/");
    for (const command of [attack, `xraykeeper doctor ${attack}`, `xraykeeper user add --username ${attack}`, `xraykeeper server profile enable frankfurt ${attack}`, "constructor", "__proto__ x", "xraykeeper user link --server __proto__ --username constructor"]) {
      await page.getByRole("textbox", { name: "Command" }).fill(command);
      await page.getByRole("button", { name: "Run", exact: true }).click();
    }
    await expect(page.getByRole("log")).toContainText("<script>alert(2)</script>");
    expect(await page.locator("#terminal img, #terminal script").count()).toBe(0);

    await page.getByRole("button", { name: "Start the desktop app" }).click();
    const desk = page.frameLocator("#desk-window iframe");
    await desk.getByRole("button", { name: "Users", exact: true }).first().click({ timeout: 15000 });
    await desk.getByRole("button", { name: /Create and share/ }).click();
    await desk.getByRole("dialog").getByLabel("User", { exact: true }).fill(attack);
    await showDesk(page);
    await desk.getByRole("dialog").getByRole("button", { name: "Review changes" }).click();
    expect(await desk.locator('img[src="x"], body script').count()).toBe(0);

    for (const address of ["doc.html?doc=%3Cimg%20src%3Dx%20onerror%3Dalert(1)%3E", "doc.html?doc=../README.md", "doc.html?doc=https://example.com/a.md", "doc.html?doc=cli.md#%E0%A4%A", "demo/desk/?lang=%3Cscript%3E&theme=x"]) {
      await page.goto(address);
      if (address.includes("#")) await expect(page.locator("#doc-content h1")).toHaveText("Command guide");
      else if (address.startsWith("doc")) await expect(page.locator("#doc-content h1")).toHaveText("There is no such guide");
      expect(await page.locator('img[src="x"]').count()).toBe(0);
    }
    expect(ran).toBe(0);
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
    await expect(page).toHaveURL(/\/xraykeeper\/demo\/$/);
    await page.goBack();
    await page.getByRole("link", { name: "Set up your own server" }).click();
    await expect(page).toHaveURL(/\/xraykeeper\/#quick-start$/);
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
  const repositories = ["xraykeeper-desk", "xraykeeper-android", "xraykeeper-ios"];

  test("are named but not linked while the repositories are private", async ({ page }) => {
    await page.route("**/assets/site-config.js", (route) => route.fulfill({
      contentType: "text/javascript",
      body: read("assets/site-config.js").replace(/public: \{.*\}/, "public: { desk: false, android: false, ios: false }"),
    }));
    await open(page, "");
    // The downloads of the published apps and their guide are ordinary links.
    for (const name of repositories.slice(2)) await expect(page.locator(`a[href*="${name}"]`)).toHaveCount(0);
    for (const link of await page.locator("[data-app]").all()) await expect(link).toBeHidden();
  });

  test("XrayKeeper Desk and XrayKeeper Tunnel for Android are public and linked, the iPhone app is not", async ({ page }) => {
    await open(page, "");
    for (const name of repositories.slice(0, 2)) await expect(page.locator(`a[href="https://github.com/agentram/${name}"]`)).toBeVisible();
    for (const name of repositories.slice(2)) await expect(page.locator(`a[href*="${name}"]`)).toHaveCount(0);
  });
});

test.describe("downloads", () => {
  test("of the command line are the files that a release has", async ({ page }) => {
    const names = execFileSync("python3", ["-B", "-c", "import package_release as p; print(*map(p.archive_name, p.TARGETS))"],
      { encoding: "utf8", cwd: fileURLToPath(new URL("../../scripts", import.meta.url)) }).trim().split(" ");
    await open(page, "");
    const buttons = page.locator('[data-download="core"] a');
    await expect(buttons).toHaveCount(names.length);
    for (const [index, name] of names.entries()) {
      await expect(buttons.nth(index)).toHaveAttribute("href", `https://github.com/agentram/xraykeeper/releases/latest/download/${name}`);
    }
  });

  const withFiles = (app, list, config = read("assets/site-config.js")) => config.replace(new RegExp(`^ {4}${app}: \\[[\\s\\S]*?\\],$`, "m"), `    ${app}: ${list},`);
  const useConfig = (page, body) => page.route("**/assets/site-config.js", (route) => route.fulfill({ contentType: "text/javascript", body }));

  test("have no button before there is a file", async ({ page }) => {
    await useConfig(page, withFiles("desk", "[]", withFiles("android", "[]")));
    await open(page, "");
    await expect(page.locator("[data-download]")).toHaveCount(3);
    for (const app of ["desk", "android"]) for (const place of await page.locator(`[data-download="${app}"]`).all()) await expect(place).toBeHidden();
  });

  test("offer XrayKeeper Desk for every system in every language", async ({ page }) => {
    const latest = "https://github.com/agentram/xraykeeper-desk/releases/latest/download/";
    for (const [folder, label] of [["", "Download for {system}"], ["ru/", "Скачать для {system}"], ["zh/", "下载 {system} 版"]]) {
      await open(page, folder);
      const buttons = page.locator('[data-download="desk"] a');
      await expect(buttons).toHaveText(["macOS ARM", "macOS Intel", "Windows x86-64", "Linux x86-64"].map((system) => label.replace("{system}", system)));
      expect(await buttons.evaluateAll((links) => links.map((link) => link.href))).toEqual(
        ["macos-arm64.tar.gz", "macos-amd64.tar.gz", "windows-amd64.zip", "linux-amd64.tar.gz"].map((file) => `${latest}xraykeeper-desk-${file}`));
      await expect(page.locator('.get-app a[href$="/docs/install.md#download"]')).toBeVisible();
    }
  });

  test("offer XrayKeeper Tunnel for Android in every language", async ({ page }) => {
    for (const [folder, label] of [["", "Download for Android"], ["ru/", "Скачать для Android"], ["zh/", "下载 Android 版"]]) {
      await open(page, folder);
      await expect(page.locator('[data-download="android"]').getByRole("link", { name: label })).toHaveAttribute("href",
        "https://github.com/agentram/xraykeeper-android/releases/latest/download/xraykeeper-tunnel-android.apk");
    }
  });

  test("appear from one list", async ({ page }) => {
    const href = "https://github.com/agentram/xraykeeper/releases/download/9.9.9/example.dmg";
    await useConfig(page, withFiles("desk", `[{ system: "macOS", href: "${href}" }]`));
    await open(page, "");
    await expect(page.locator('[data-download="desk"]').getByRole("link", { name: "Download for macOS" })).toHaveAttribute("href", href);
    await open(page, "ru/");
    await expect(page.locator('[data-download="desk"]').getByRole("link", { name: "Скачать для macOS" })).toBeVisible();
  });
});

test.describe("languages", () => {
  test("no text is missing and no page is out of date", () => {
    // Fails with the list of texts and pages, and says how to fix it.
    execFileSync(process.execPath, [fileURLToPath(new URL("../../scripts/site/translate.mjs", import.meta.url)), "--check"], { encoding: "utf8", stdio: "pipe" });
  });

  test("every page names its language and the other two", async ({ page }) => {
    for (const path of pages.filter((name) => !name.includes("?"))) {
      for (const [folder, tag] of Object.entries(languages)) {
        await open(page, folder + path);
        const about = await page.evaluate(() => ({
          lang: document.documentElement.lang,
          alternates: [...document.querySelectorAll('link[rel="alternate"]')].map((link) => `${link.hreflang} ${link.href}`),
          links: [...document.querySelectorAll(".languages a")].map((link) => `${link.hreflang} ${new URL(link.href).pathname}`),
          current: document.querySelector(".languages [aria-current]").hreflang,
        }));
        expect(about).toEqual({
          lang: tag,
          alternates: [...Object.entries(languages).map(([other, code]) => `${code} https://agentram.github.io/xraykeeper/${other}${path}`), `x-default https://agentram.github.io/xraykeeper/${path}`],
          links: Object.entries(languages).map(([other, code]) => `${code} /xraykeeper/${other}${path}`),
          current: tag,
        });
      }
    }
  });

  test("the switch is visible on a phone and keeps the guide and the place", async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await open(page, "doc.html?doc=transports.md#enable-and-test");
    await page.getByRole("link", { name: "Рус – Русский" }).click();
    await expect(page).toHaveURL(/\/xraykeeper\/ru\/doc\.html\?doc=transports\.md#enable-and-test$/);
    await expect(page.locator("#enable-and-test")).toBeInViewport();
    await expect(page.locator(".doc-language")).toContainText("Руководства написаны на английском");
    await page.getByRole("link", { name: "中文 – 简体中文" }).click();
    await expect(page).toHaveURL(/\/xraykeeper\/zh\/doc\.html\?doc=transports\.md#enable-and-test$/);
    await page.locator(".doc-nav summary").click();
    await expect(page.locator("#doc-nav").getByRole("link", { name: "命令指南" })).toBeVisible();
    // Nobody is sent to another language without asking.
    await page.goto("");
    await expect(page).toHaveURL(/\/xraykeeper\/$/);
  });

  test("the demos speak the language of the page", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    for (const [folder, start, heading, on] of [["ru/", "Запустить приложение", "Доступ работает", "VPN включён"], ["zh/", "启动桌面应用", "访问正常", "VPN 已开启"]]) {
      await open(page, `${folder}demo/`);
      await page.getByRole("button", { name: start }).click();
      await expect(page.frameLocator("#desk-window iframe").getByRole("heading", { name: heading })).toBeVisible({ timeout: 15000 });
      await page.locator('[data-phone="ios"]').scrollIntoViewIfNeeded();
      await expect(page.locator('[data-phone="ios"] .p-status strong')).toHaveText(on, { timeout: 8000 });
    }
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
    await allowClipboard(context);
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
      // Every row of a table has as many cells as its head.
      const uneven = await page.$$eval("#doc-content table", (tables) => tables.flatMap((table) => [...table.rows].filter((row) => row.cells.length !== table.rows[0].cells.length).map((row) => row.textContent)));
      expect(uneven).toEqual([]);
      // What the site has stays on the site; the rest is marked as a link that leaves it.
      const leaving = await page.$$eval("#doc-content a, #doc-nav a", (links) => links.map((link) => link.href).filter((href) => /github\.com\/agentram\/xraykeeper\/(blob|tree)\/main\/docs\/|agentram\.github\.io/.test(href)));
      expect(leaving).toEqual([]);
    });
  }

  test("an old deep link lands on its heading", async ({ page }) => {
    await open(page, "doc.html?doc=transports.md#enable-and-test");
    await expect(page.locator("#enable-and-test")).toBeInViewport();
  });

  test("links stay on the site however they are written, and others are marked", async ({ page }) => {
    await page.route("**/testing.md", (route) => route.fulfill({ contentType: "text/markdown", body: [
      "# Links", "", "[a](https://github.com/agentram/xraykeeper/blob/main/docs/cli.md#user-lifecycle) [b](./monitoring.md#connection-diagnostics) [c](https://agentram.github.io/xraykeeper/support/) [d](../SECURITY.md) [e](#two--words)", "", "## Two & words", "",
      "```", "╭────┬───╮", "│ ID │ N │", "╰────┴───╯", "```",
    ].join("\n") }));
    await open(page, "ru/doc.html?doc=testing.md");
    const links = page.locator("#doc-content p a");
    expect(await links.evaluateAll((list) => list.map((link) => link.getAttribute("href")))).toEqual([
      "doc.html?doc=cli.md#user-lifecycle", "doc.html?doc=monitoring.md#connection-diagnostics", "support/", "https://github.com/agentram/xraykeeper/blob/main/SECURITY.md", "#two--words"]);
    expect(await links.evaluateAll((list) => list.map((link) => getComputedStyle(link, "::after").content !== "none"))).toEqual([false, false, false, true, false]);
    await expect(page.locator("#two--words")).toBeVisible();
    const widths = await page.locator("#doc-content pre").evaluate((block) => [...block.querySelectorAll(".box")].filter((box) => /[╮│╯]/.test(box.textContent)).map((box) => Math.round(box.getBoundingClientRect().right * 2) / 2));
    expect(Math.max(...widths)).toBe(widths[0]);
    expect(widths.at(-1)).toBe(widths[0]);
  });

  test("the menu and the first page come from the index of the guides", async ({ page }) => {
    await page.route("**/README.md", (route) => route.fulfill({ contentType: "text/markdown", body: [
      "# XrayKeeper documentation", "", "Start with the [quick start](../README.md#quick-start).", "", "## For operators", "", "**Run**", "",
      "- [Brand new guide](brand-new.md): text", "- [Host setup](../README.ansible.md): text", "- [Client guide](clients.md) ([Russian](clients-ru.md)): text", "",
      "## Related projects", "", "- [XrayKeeper Desk](https://github.com/agentram/xraykeeper-desk): desktop app",
    ].join("\n") }));
    await open(page, "doc.html");
    const menu = page.locator("#doc-nav");
    await expect(menu.getByRole("link", { name: "Brand new guide" })).toHaveAttribute("href", "doc.html?doc=brand-new.md");
    await expect(menu.getByRole("link", { name: "Host setup" })).toHaveAttribute("href", "https://github.com/agentram/xraykeeper/blob/main/README.ansible.md");
    await expect(menu.getByRole("link", { name: "Инструкция по подключению" })).toBeVisible();
    await expect(page.locator("#doc-content").getByRole("link", { name: "quick start" })).toHaveAttribute("href", "./#quick-start");
    if (/desk: false/.test(read("assets/site-config.js"))) await expect(page.locator('a[href*="xraykeeper-desk"]')).toHaveCount(0);
  });

  test("code in a guide copies exactly", async ({ page, context }) => {
    await allowClipboard(context);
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
  test.setTimeout(120000);
  const paths = Object.keys(languages).flatMap((folder) => ["", "demo/", "demo/code/", "support/", "donate/", "doc.html", ...guides.map((name) => `doc.html?doc=${name}`)].map((path) => folder + path));
  for (const path of paths) {
    await open(page, path);
    const url = new URL(path, baseURL);
    anchors.set(url.pathname + url.search, new Set(await page.$$eval("[id]", (list) => list.map(({ id }) => id))));
    for (const href of await page.$$eval("a[href]", (list) => list.map((link) => link.href))) found.push([path, href]);
  }
  const switches = new Set(Object.keys(languages).flatMap((folder) => pages.map((path) => new URL(folder + path, baseURL).href.replace(/\?.*$/, ""))));
  // These anchors of the previous site are linked from outside.
  for (const id of ["quick-start", "design", "architecture", "automation", "docs"]) {
    expect(anchors.get("/xraykeeper/")).toContain(id);
  }
  const broken = [];
  for (const [from, href] of found) {
    const url = new URL(href);
    if (url.origin !== new URL(baseURL).origin) {
      const file = /^\/agentram\/xraykeeper\/(?:blob|tree)\/main\/(.+)$/.exec(url.pathname);
      if (url.hostname === "github.com" && file && !existsSync(`${docs}../${decodeURIComponent(file[1])}`)) broken.push(`${from} -> ${href}`);
      continue;
    }
    // A visitor stays in the language of the page, except with the language switch.
    const folder = /^(?:ru|zh)\//.exec(from)?.[0] || "";
    if (existsSync(`${docs}${url.pathname.replace("/xraykeeper/", "").replace(/^(ru|zh)\//, "")}`) && !url.pathname.startsWith(`/xraykeeper/${folder}`) && !switches.has(href) && !/\/(?:assets|demo\/desk)\//.test(url.pathname)) broken.push(`${from} leaves its language: ${href}`);
    const guide = url.searchParams.get("doc");
    if (guide && !guides.includes(guide)) broken.push(`${from} -> ${href}`);
    const known = anchors.get(url.pathname + url.search);
    const missing = known
      ? url.hash && !known.has(decodeURIComponent(url.hash.slice(1)))
      : !existsSync(docs + url.pathname.replace(/^\/xraykeeper\//, ""));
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
    expect(meta.title).toContain("XrayKeeper");
    expect(meta.description.length).toBeGreaterThan(50);
    expect(meta.policy).not.toContain("unsafe");
    for (const url of [meta.image, ...meta.icons]) {
      expect(existsSync(docs + new URL(url).pathname.replace(/^\/xraykeeper\//, "")), url).toBe(true);
    }
  }
  const map = read("sitemap.xml");
  for (const path of ["", "doc.html", "demo/", "support/", "donate/"]) expect(map).toContain(`<loc>https://agentram.github.io/xraykeeper/${path}</loc>`);
  expect(baseURL).toContain("/xraykeeper/");
});
