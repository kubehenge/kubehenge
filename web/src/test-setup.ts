// expect.extend takes the matchers as one object, and the module exports them by name only.
// oxlint-disable-next-line import/no-namespace
import * as matchers from "@testing-library/jest-dom/matchers";
import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach, expect, vi } from "vitest";

import { clearPollCaches } from "./poll-cache";

expect.extend(matchers);

// A page's first render on a loaded machine outlasts Testing Library's default 1 s wait.
// Checks that something stays away give their own short timeout.
configure({ asyncUtilTimeout: 10_000 });

// A page's request chain can outlive its test; without this, happy-dom sends it to the network.
globalThis.fetch = (input) =>
  Promise.reject(new Error(`no fake server answers ${input instanceof Request ? input.url : input.toString()}`));

// happy-dom's window is 1024 wide, which turns every open runs panel into a sheet.
beforeEach(() => {
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
  localStorage.clear();
  sessionStorage.clear();
  clearPollCaches();
});
