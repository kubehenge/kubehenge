import { defineConfig } from "@playwright/test";

import { hostResolverRule, viewport } from "./flows/demo.ts";

export default defineConfig({
  testDir: "flows",
  testMatch: "*.flow.ts",
  workers: 1,
  fullyParallel: true,
  retries: 0,
  forbidOnly: true,
  reporter: [["list"], ["html", { open: "never", outputFolder: "../dist/ui-flows/report" }]],
  outputDir: "../dist/ui-flows/results",
  use: {
    viewport,
    colorScheme: "dark",
    reducedMotion: "reduce",
    locale: "en-GB",
    timezoneId: "UTC",
    launchOptions: { args: [hostResolverRule] },
    trace: "retain-on-failure",
  },
  expect: { timeout: 10_000 },
});
