import { act, render, screen } from "@testing-library/react";
import type { JSX } from "react";
import { describe, expect, it, vi } from "vitest";

import { api } from "./api";
import { fakeServer } from "./fake-server";
import { clearPollCaches } from "./poll-cache";
import { pollCache, pollIdle, usePoll, type Kept } from "./ui";

const cache = pollCache<string>();
// A race of nothing never settles: a read that is still out.
const unanswered = (): Promise<string> => Promise.race<string>([]);
const answered = (): Promise<string> => Promise.resolve("Read before");

function Shown({ load, kept }: { load: () => Promise<string>; kept: Kept<string> }): JSX.Element {
  const { data } = usePoll(load, pollIdle, kept);
  return <p>{data ?? "Nothing"}</p>;
}

function Freshness({ load }: { load: () => Promise<string> }): JSX.Element {
  const { data, stale } = usePoll(load, pollIdle);
  return <p>{`${data ?? "Nothing"}${stale ? ", stale" : ""}`}</p>;
}

describe("a poll's freshness", () => {
  it("is not marked stale while the tab is hidden, and is late once shown and unanswered", async () => {
    vi.useFakeTimers();
    try {
      const firstOnly = vi.fn<() => Promise<string>>().mockResolvedValueOnce("Read").mockImplementation(unanswered);
      const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
      render(<Freshness load={firstOnly} />);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5 * pollIdle);
      });
      expect(screen.getByText("Read")).toBeInTheDocument();
      expect(firstOnly).toHaveBeenCalledOnce();

      hidden.mockReturnValue(false);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(pollIdle);
      });
      expect(screen.getByText("Read, stale")).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
      vi.restoreAllMocks();
    }
  });
});

describe("a view's last answer", () => {
  it("shows at once when the view opens again, while it is read again", async () => {
    const kept = { cache, key: "web" };
    const first = render(<Shown load={answered} kept={kept} />);
    await screen.findByText("Read before");
    first.unmount();

    render(<Shown load={unanswered} kept={kept} />);
    expect(screen.getByText("Read before")).toBeInTheDocument();
  });

  it("is not kept when it arrives after the caches are emptied", async () => {
    const kept = { cache, key: "late" };
    let answer: (v: string) => void = vi.fn<(v: string) => void>();
    // oxlint-disable-next-line promise/avoid-new -- settled after the caches are emptied
    const late = new Promise<string>((resolve) => {
      answer = resolve;
    });
    const first = render(<Shown load={() => late} kept={kept} />);
    first.unmount();
    clearPollCaches();
    await act(async () => {
      answer("Another session's");
      await late;
    });

    render(<Shown load={unanswered} kept={kept} />);
    expect(screen.getByText("Nothing")).toBeInTheDocument();
  });

  it("shows the seed before anything is kept", () => {
    render(<Shown load={unanswered} kept={{ cache, key: "db", seed: "From the list" }} />);
    expect(screen.getByText("From the list")).toBeInTheDocument();
  });

  it("is gone after signing out", async () => {
    fakeServer({ "DELETE /api/session": { status: 204 } });
    const kept = { cache, key: "web" };
    const first = render(<Shown load={answered} kept={kept} />);
    await screen.findByText("Read before");
    first.unmount();

    await api.signOut();
    render(<Shown load={unanswered} kept={kept} />);
    expect(screen.getByText("Nothing")).toBeInTheDocument();
  });
});
