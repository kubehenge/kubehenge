import { useCallback, useRef, useState, type JSX } from "react";

import { useLeaveGuard } from "./router";
import { Dialog } from "./ui";

/** Discard is what a page that holds entries asks before it is left. */
export interface Discard {
  /** ask runs go at once while nothing is held, else after the user has agreed to discard. */
  ask: (go: () => void) => void;
  leaving: (() => void) | undefined;
  stay: () => void;
  finish: () => void;
}

// useEditedPrompt asks while value differs from what the page opened with, and held is set.
export function useEditedPrompt(value: unknown, held: boolean): Discard {
  // oxlint-disable-next-line react/hook-use-state -- read once as the page opens, and never set
  const [entered] = useState(() => JSON.stringify(value));
  return useDiscardPrompt(held && JSON.stringify(value) !== entered);
}

// useDiscardPrompt asks before the page is left while held is set: leaving holds the way on, until
// the user stays or takes it. finish is called once the entries are saved, which leaves nothing to discard.
export function useDiscardPrompt(held: boolean): Discard {
  const [leaving, setLeaving] = useState<() => void>();
  const finished = useRef(false);
  const ask = useCallback((go: () => void): void => {
    if (finished.current) {
      go();
    } else {
      setLeaving(() => go);
    }
  }, []);
  useLeaveGuard(held, ask);
  return {
    ask: (go) => (held ? ask(go) : go()),
    leaving,
    stay: () => setLeaving(undefined),
    finish: () => {
      finished.current = true;
    },
  };
}

export function DiscardDialog({ discard, title }: { discard: Discard; title: string }): JSX.Element | null {
  const go = discard.leaving;
  if (go === undefined) {
    return null;
  }
  return (
    <Dialog
      title={title}
      onClose={() => discard.stay()}
      onSubmit={() => go()}
      actions={
        <>
          <button type="button" onClick={() => discard.stay()}>
            Keep editing
          </button>
          <button type="submit" className="danger">
            Discard
          </button>
        </>
      }
    >
      <p>Everything entered so far is lost.</p>
    </Dialog>
  );
}
