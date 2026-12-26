import { useEffect, type JSX } from "react";

import { placeReason } from "./blocked";
import { stageLabel } from "./staging-context";

/** The reason every change, download and boot log shows off for in the demo. */
export const demoReason = "Not in the demo";

// What the demo cannot do: every submit, every file download, and what carries data-write, such as a
// download that a button starts.
const writes = 'button[type="submit"], a[download], [data-write]';

// A submit that only drops what is held in the browser, such as discarding the plan, marks itself data-local.

const marker = "data-demo-off";

/**
 * markDemoOff turns each button that would change something or download something off, with the
 * reason beside a submit. The server's demo guard still refuses them. It is safe to run again.
 */
export function markDemoOff(root: ParentNode): void {
  // Adding a change to the plan writes nothing, so its button stays on. Applying the plan is off.
  const writing = [...root.querySelectorAll<HTMLElement>(`:is(${writes}):not([${marker}], [data-local])`)].filter(
    (el) => el.textContent.trim() !== stageLabel && el.closest("[data-demo-on]") === null,
  );
  for (const el of writing) {
    el.setAttribute(marker, "");
    el.setAttribute("aria-disabled", "true");
    el.dataset["reason"] = demoReason;
    el.title = demoReason;
    // A submit says why beside itself, and a menu says it once, under its first item that is off.
    const menu = el.closest(".row-menu, .actions");
    const submit = el instanceof HTMLButtonElement && el.type === "submit";
    if (submit || (menu !== null && menu.querySelector("[data-demo-note]") === null)) {
      const note = document.createElement("span");
      note.className = "action-reason";
      note.dataset["demoNote"] = "";
      note.textContent = demoReason;
      // In a row menu the note sits with its entry, not under entries it does not speak of.
      if (submit || menu?.matches(".row-menu") === true) {
        el.after(note);
      } else {
        menu?.append(note);
      }
    }
  }
  // A note whose button went off for another reason, or away, goes too.
  for (const note of root.querySelectorAll<HTMLElement>("[data-demo-note]")) {
    const before = note.previousElementSibling;
    const host = note.parentElement;
    const kept =
      host?.matches(".row-menu, .actions") === true
        ? host.querySelector(`[${marker}]`) !== null
        : before instanceof HTMLElement && before.hasAttribute(marker) && before.dataset["reason"] === demoReason;
    if (!kept) {
      note.remove();
    }
  }
}

// A click or Enter on a button that is off for the demo does nothing.
function refuse(e: Event): void {
  if (e.target instanceof Element && e.target.closest(`[${marker}][data-reason="${demoReason}"]`) !== null) {
    e.preventDefault();
    e.stopPropagation();
  }
}

// The reason's tip is placed from the button, as a gate button's is.
function place(e: Event): void {
  const off = e.target instanceof Element ? e.target.closest<HTMLElement>(`[${marker}]`) : null;
  if (off !== null) {
    placeReason({ currentTarget: off });
  }
}

/** useDemoOff keeps the demo's writes and downloads off up front, wherever the interface draws them. */
function useDemoOff(demo: boolean): void {
  useEffect(() => {
    const watch = new MutationObserver(() => {
      markDemoOff(document.body);
    });
    if (demo) {
      markDemoOff(document.body);
      watch.observe(document.body, { childList: true, subtree: true });
      document.addEventListener("click", refuse, true);
      document.addEventListener("mouseover", place);
      document.addEventListener("focusin", place);
    }
    return () => {
      document.removeEventListener("mouseover", place);
      document.removeEventListener("focusin", place);
      watch.disconnect();
      document.removeEventListener("click", refuse, true);
    };
  }, [demo]);
}

/** DemoNotice turns the demo's writes off and tells a visitor, before they start, what the demo does not do. */
export function DemoNotice({ demo }: { demo: boolean }): JSX.Element | null {
  useDemoOff(demo);
  return demo ? (
    <div className="demo-strip" role="note">
      <span className="demo-mark">Demo</span> Sample data. Outside assistants, changes, downloads and boot logs are off.
    </div>
  ) : null;
}
