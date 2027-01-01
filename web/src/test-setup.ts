// oxlint-disable-next-line import/no-namespace
import * as matchers from "@testing-library/jest-dom/matchers";
import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach, expect, vi } from "vitest";

import { restoreKept } from "./kept-state";
import { clearPollCaches } from "./poll-cache";

expect.extend(matchers);

configure({ asyncUtilTimeout: 10_000 });

globalThis.fetch = (input) =>
  Promise.reject(new Error(`no fake server answers ${input instanceof Request ? input.url : input.toString()}`));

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
  restoreKept();
});
