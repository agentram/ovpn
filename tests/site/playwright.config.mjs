import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  reporter: process.env.CI ? [["list"], ["github"]] : "list",
  use: { baseURL: "http://127.0.0.1:4179/xraykeeper/" },
  projects: [
    { name: "chromium", use: { browserName: "chromium" } },
    // The engine of Safari on Mac and iPhone.
    { name: "webkit", use: { browserName: "webkit" } },
  ],
  webServer: {
    command: "node serve.mjs",
    env: { PORT: "4179" },
    url: "http://127.0.0.1:4179/xraykeeper/",
    reuseExistingServer: false,
  },
});
