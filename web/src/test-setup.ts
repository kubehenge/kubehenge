// expect.extend takes the matchers as one object, and the module exports them by name only.
// oxlint-disable-next-line import/no-namespace
import * as matchers from "@testing-library/jest-dom/matchers";
import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach, expect, vi } from "vitest";

import { clearPollCaches } from "./poll-cache";

expect.extend(matchers);

// A page's first render waits on its fake server's answers. With every file at once on a loaded
// machine it took longer than the 1 s Testing Library waits by default. Checks that something stays
// away give their own short timeout.
configure({ asyncUtilTimeout: 10_000 });

// A page's chain of requests can go on after its test ends, once restoreAllMocks has taken the
// fake server away. happy-dom would then send the next one to the network.
globalThis.fetch = (input) =>
  Promise.reject(new Error(`no fake server answers ${input instanceof Request ? input.url : input.toString()}`));

// happy-dom's window is 1024 wide, which would make every open runs panel a sheet over the page.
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
